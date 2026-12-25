package main

import (
	"context"
	"net/http/httptrace"
	"sync"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/geo"
)

type httpTimingKey struct{}

// httpTiming зберігає час першого байта фінальної HTTP-спроби.
type httpTiming struct {
	mu      sync.Mutex
	written time.Time
	elapsed *int64
	// parallel — скільки запитів аудитор одночасно надсилав цьому сайту.
	parallel int
}

const (
	slowResponseMS = 1000
	slowLoadMS     = 5000
	// За більшої кількості одночасних запитів чергу на сервері створює сам
	// аудитор, тож такий вимір ще не означає, що сторінка повільна.
	calmParallelRequests = 3
)

func (t *httpTiming) load(parallel int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parallel = parallel
}

// sent — скільки запитів було одночасно, коли сторінку запитали востаннє.
func (t *httpTiming) sent() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.parallel
}

func (t *httpTiming) value() *int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.elapsed == nil {
		return nil
	}
	v := *t.elapsed
	return &v
}

func (t *httpTiming) replay(elapsed *int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.elapsed = elapsed
}

// loaded — час від надсилання запиту до цієї миті.
func (t *httpTiming) loaded() *int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.written.IsZero() {
		return nil
	}
	v := time.Since(t.written).Milliseconds()
	return &v
}

func httpTimingFrom(ctx context.Context) *httpTiming {
	timing, _ := ctx.Value(httpTimingKey{}).(*httpTiming)
	return timing
}

// Власний rate limit, DNS, TLS та backoff не є затримкою відповіді сервера.
func observeHTTP(ctx context.Context) (context.Context, func(int) *geo.HTTPObservation) {
	timing := &httpTiming{}
	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			timing.mu.Lock()
			defer timing.mu.Unlock()
			timing.written = time.Time{}
			timing.elapsed = nil
			if info.Err == nil {
				timing.written = time.Now()
			}
		},
		GotFirstResponseByte: func() {
			timing.mu.Lock()
			defer timing.mu.Unlock()
			if !timing.written.IsZero() {
				v := time.Since(timing.written).Milliseconds()
				timing.elapsed = &v
			}
		},
	}
	ctx = context.WithValue(httptrace.WithClientTrace(ctx, trace), httpTimingKey{}, timing)
	return ctx, func(status int) *geo.HTTPObservation {
		timing.mu.Lock()
		parallel := timing.parallel
		timing.mu.Unlock()
		r := &geo.HTTPObservation{Status: status, ResponseMS: timing.value(), Parallel: parallel}
		r.Slow = r.ResponseMS != nil && *r.ResponseMS > slowResponseMS && parallel <= calmParallelRequests
		return r
	}
}
