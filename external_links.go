package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	serverLookupTimeout = 5 * time.Second
	publicDNSTimeout    = 5 * time.Second
	publicDNSBodyLimit  = 64 << 10
)

// publicDNSEndpoints підтверджують, що домену справді не існує: DNS провайдера
// або Docker інколи не знаходить і робочі сайти. var лише для тестів.
var publicDNSEndpoints = []string{"https://1.1.1.1/dns-query", "https://8.8.8.8/resolve"}

// externalHost — черга одного чужого сайту.
type externalHost struct {
	name   string
	tasks  []resourceTask
	active int
	queued bool
	// placed — уже відомо, чи працює сайт на тому самому сервері, що й аудит.
	placed bool
	held   bool
}

// externalQueue роздає посилання по черзі між сайтами, щоб один повільний сайт
// не займав усіх workers. Сусіди по серверу чекають кінця обходу: інакше вони
// забирали б потужність у сторінок, які саме перевіряються.
type externalQueue struct {
	mu       sync.Mutex
	changed  *sync.Cond
	hosts    map[string]*externalHost
	order    []*externalHost
	held     []*externalHost
	paths    map[string]int
	similar  []resourceTask
	released bool
	closed   bool
}

func newExternalQueue() *externalQueue {
	q := &externalQueue{hosts: map[string]*externalHost{}, paths: map[string]int{}}
	q.changed = sync.NewCond(&q.mu)
	return q
}

func (q *externalQueue) wake() {
	q.mu.Lock()
	q.changed.Broadcast()
	q.mu.Unlock()
}

// add приймає нові посилання. Однотипні, наприклад «поділитися» з різними
// параметрами, перевіряє лише вибірка: решта ведуть на ту саму сторінку.
func (q *externalQueue) add(tasks []resourceTask) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, task := range tasks {
		u, err := url.Parse(task.url)
		if err != nil {
			continue
		}
		if u.RawQuery != "" {
			path := u.Host + u.Path
			if q.paths[path]++; q.paths[path] > maxSimilarExternalLinks {
				q.similar = append(q.similar, task)
				continue
			}
		}
		host := q.hosts[u.Host]
		if host == nil {
			host = &externalHost{name: u.Hostname()}
			q.hosts[u.Host] = host
		}
		host.tasks = append(host.tasks, task)
		q.enqueueLocked(host)
	}
	q.changed.Broadcast()
}

func (q *externalQueue) enqueueLocked(host *externalHost) {
	if !host.queued && !host.held && len(host.tasks) > 0 {
		host.queued = true
		q.order = append(q.order, host)
	}
}

// next повертає host == nil для однотипного посилання, яке не треба запитувати.
func (q *externalQueue) next(ctx context.Context) (resourceTask, *externalHost, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for ctx.Err() == nil {
		if len(q.similar) > 0 {
			task := q.similar[0]
			q.similar = q.similar[1:]
			return task, nil, true
		}
		for range q.order {
			host := q.order[0]
			q.order = q.order[1:]
			limit := externalResourcePerHost
			if !host.placed && !q.released {
				limit = 1
			}
			if host.active >= limit {
				q.order = append(q.order, host)
				continue
			}
			task := host.tasks[0]
			host.tasks = host.tasks[1:]
			host.active++
			host.queued = false
			q.enqueueLocked(host)
			return task, host, true
		}
		if q.closed && len(q.order) == 0 && len(q.held) == 0 {
			break
		}
		q.changed.Wait()
	}
	return resourceTask{}, nil, false
}

func (q *externalQueue) needsPlacement(host *externalHost) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !host.placed && !q.released
}

// place запам'ятовує, де працює сайт, і повертає false, якщо він має зачекати.
func (q *externalQueue) place(host *externalHost, task resourceTask, sharesServer bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.changed.Broadcast()
	host.placed = true
	if !sharesServer || q.released {
		return true
	}
	host.tasks = append([]resourceTask{task}, host.tasks...)
	host.active--
	host.held, host.queued = true, false
	q.order = slices.DeleteFunc(q.order, func(h *externalHost) bool { return h == host })
	q.held = append(q.held, host)
	return false
}

func (q *externalQueue) done(host *externalHost) {
	q.mu.Lock()
	host.active--
	q.changed.Broadcast()
	q.mu.Unlock()
}

// release відпускає сусідів по серверу, коли обхід сторінок завершено.
func (q *externalQueue) release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.released = true
	for _, host := range q.held {
		host.held = false
		q.enqueueLocked(host)
	}
	q.held = nil
	q.changed.Broadcast()
}

func (q *externalQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.changed.Broadcast()
	q.mu.Unlock()
}

// sharesServer порівнює IP чужого сайту та сайту аудиту. Коли власну адресу не
// вдалося дізнатися, безпечніше зачекати кінця обходу.
func (c *resourceChecker) sharesServer(ctx context.Context, host string) bool {
	ctx, cancel := context.WithTimeout(ctx, serverLookupTimeout)
	defer cancel()
	c.serverMu.Lock()
	if len(c.serverIPs) == 0 {
		c.serverIPs, _ = lookupServer(ctx, c.origin.Hostname())
	}
	own := c.serverIPs
	c.serverMu.Unlock()
	if len(own) == 0 {
		return true
	}
	addresses, err := lookupServer(ctx, host)
	return err == nil && slices.ContainsFunc(addresses, func(ip netip.Addr) bool { return slices.Contains(own, ip) })
}

func lookupServer(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	for i := range addresses {
		addresses[i] = addresses[i].Unmap()
	}
	return addresses, err
}

type domainPresence int

const (
	domainUnknown domainPresence = iota
	domainMissing
	domainExists
)

// publicDomain питає публічні DNS через HTTPS, чи існує домен. Відповідь
// потрібна лише тоді, коли звичайний DNS сказав, що домену немає.
func (c *resourceChecker) publicDomain(ctx context.Context, host string) domainPresence {
	if c.dnsClient == nil || host == "" {
		return domainUnknown
	}
	for _, endpoint := range publicDNSEndpoints {
		presence, err := askPublicDNS(ctx, c.dnsClient, endpoint, host)
		if err == nil && presence != domainUnknown {
			return presence
		}
		if err != nil {
			slog.Debug("Публічний DNS не відповів", "endpoint", endpoint, "error", sanitizeError(err))
		}
	}
	return domainUnknown
}

func askPublicDNS(ctx context.Context, client *http.Client, endpoint, host string) (domainPresence, error) {
	const typeA, typeAAAA, nameError = 1, 28, 3
	for _, record := range []string{"A", "AAAA"} {
		answer, err := publicDNSAnswer(ctx, client, endpoint, host, record)
		if err != nil {
			return domainUnknown, err
		}
		switch {
		case answer.Status == nameError:
			return domainMissing, nil
		case answer.Status != 0:
			return domainUnknown, nil
		}
		for _, found := range answer.Answer {
			if found.Type == typeA || found.Type == typeAAAA {
				return domainExists, nil
			}
		}
	}
	return domainMissing, nil
}

type publicDNSReply struct {
	Status int `json:"Status"`
	Answer []struct {
		Type int `json:"type"`
	} `json:"Answer"`
}

func publicDNSAnswer(ctx context.Context, client *http.Client, endpoint, host, record string) (publicDNSReply, error) {
	ctx, cancel := context.WithTimeout(ctx, publicDNSTimeout)
	defer cancel()
	// Status = -1 відрізняє чужу JSON-відповідь від справжньої відповіді DNS.
	reply := publicDNSReply{Status: -1}
	query := url.Values{"name": {strings.TrimSuffix(host, ".") + "."}, "type": {record}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return reply, err
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := client.Do(req)
	if err != nil {
		return reply, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reply, errors.New("public DNS returned " + resp.Status)
	}
	return reply, json.NewDecoder(io.LimitReader(resp.Body, publicDNSBodyLimit)).Decode(&reply)
}

// missingDomain повертає назву домену, якого не знайшов DNS цієї мережі.
func missingDomain(err error, address string) string {
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.Name != "" {
		return strings.TrimSuffix(dns.Name, ".")
	}
	if u, parseErr := url.Parse(address); parseErr == nil {
		return u.Hostname()
	}
	return ""
}
