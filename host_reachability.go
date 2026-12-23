package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// Обрив інтернету або короткий збій сайту не є помилкою сторінки: обхід чекає,
// доки сайт знову відповість, і перевіряє сторінку ще раз.
const (
	maxHostOutage          = 30 * time.Minute
	maxOutageProbeDelay    = 10 * time.Second
	outageProbeTimeout     = 10 * time.Second
	maxNetworkPageRestarts = 3
)

var (
	errHostUnreachable = errors.New("host stays unreachable")
	// var лише для тестів.
	outageProbeDelay = 2 * time.Second
	outageLimit      = maxHostOutage
)

type hostOutage struct {
	// turn має місце для одного: перевіряє один worker, решта чекають на висновок.
	turn chan struct{}
	// endedAt — коли сайт відповів після останнього обриву.
	endedAt time.Time
	lost    bool
}

type hostReachability struct {
	transport http.RoundTripper
	// onOutage повідомляє інтерфейс про початок і кінець очікування.
	onOutage func(host string, active bool)
	// onRecovered повертає темп: обрив зв'язку не свідчить про слабкий сервер.
	onRecovered func(target *url.URL)

	mu        sync.Mutex
	responded map[string]bool
	outages   map[string]*hostOutage
}

type hostReachabilityKey struct{}

func withHostReachability(ctx context.Context, r *hostReachability) context.Context {
	return context.WithValue(ctx, hostReachabilityKey{}, r)
}

func hostReachabilityFrom(ctx context.Context) *hostReachability {
	r, _ := ctx.Value(hostReachabilityKey{}).(*hostReachability)
	return r
}

type hostOutageObserverKey struct{}

func withHostOutageObserver(ctx context.Context, observe func(host string, active bool)) context.Context {
	return context.WithValue(ctx, hostOutageObserverKey{}, observe)
}

func newHostReachability(ctx context.Context, transport http.RoundTripper) *hostReachability {
	r := &hostReachability{transport: transport, responded: map[string]bool{}, outages: map[string]*hostOutage{}}
	r.onOutage, _ = ctx.Value(hostOutageObserverKey{}).(func(string, bool))
	return r
}

func (r *hostReachability) markResponded(target *url.URL) {
	if r == nil || target == nil {
		return
	}
	r.mu.Lock()
	r.responded[target.Host] = true
	r.mu.Unlock()
}

// isConnectionFailure відрізняє обрив з'єднання від помилки самої сторінки.
func isConnectionFailure(err error) bool {
	if err == nil || errors.Is(err, errPolitenessInterrupted) || errors.Is(err, errHostThrottled) {
		return false
	}
	var dnsError *net.DNSError
	var opError *net.OpError
	return isRetryableNetworkError(err) || errors.As(err, &dnsError) || errors.As(err, &opError) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF)
}

// restartPage вирішує, чи перевірити сторінку ще раз після обриву з'єднання.
// failedSince — коли почалася невдала спроба. Host, який у цьому аудиті ще не
// відповідав, не чекаємо: це помилка адреси, а не обрив.
func (r *hostReachability) restartPage(ctx context.Context, rawURL string, failedSince time.Time, err error) (bool, error) {
	target, parseErr := url.Parse(rawURL)
	if r == nil || parseErr != nil || !isConnectionFailure(err) {
		return false, nil
	}
	r.mu.Lock()
	known := r.responded[target.Host]
	outage := r.outages[target.Host]
	if outage == nil {
		outage = &hostOutage{turn: make(chan struct{}, 1)}
		r.outages[target.Host] = outage
	}
	r.mu.Unlock()
	if !known {
		return false, nil
	}

	select {
	case outage.turn <- struct{}{}:
		defer func() { <-outage.turn }()
	case <-ctx.Done():
		return false, errPolitenessInterrupted
	}
	if outage.lost {
		return false, errHostUnreachable
	}
	if outage.endedAt.After(failedSince) {
		return true, nil
	}
	started := time.Now()
	delay := outageProbeDelay
	for waiting := false; ; {
		if r.probe(ctx, target) {
			if waiting {
				outage.endedAt = time.Now()
				if r.onRecovered != nil {
					r.onRecovered(target)
				}
				r.report(target.Host, false)
				return true, nil
			}
			// Сайт доступний: повільну сторінку не повторюємо, обірвану — так.
			return !errors.Is(err, context.DeadlineExceeded), nil
		}
		if ctx.Err() != nil {
			if waiting {
				r.report(target.Host, false)
			}
			return false, errPolitenessInterrupted
		}
		if !waiting {
			waiting = true
			r.report(target.Host, true)
		}
		if time.Since(started) >= outageLimit {
			outage.lost = true
			r.report(target.Host, false)
			return false, errHostUnreachable
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		delay = min(delay*2, maxOutageProbeDelay)
	}
}

func (r *hostReachability) report(host string, active bool) {
	if r.onOutage != nil {
		r.onOutage(host, active)
	}
}

// probe достатньо будь-якої HTTP-відповіді: вона доводить, що зв'язок є.
func (r *hostReachability) probe(ctx context.Context, target *url.URL) bool {
	ctx, cancel := context.WithTimeout(ctx, outageProbeTimeout)
	defer cancel()
	address := url.URL{Scheme: target.Scheme, Host: target.Host, Path: "/robots.txt"}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, address.String(), nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", UserAgentStr)
	resp, err := r.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}
