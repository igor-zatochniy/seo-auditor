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
		r := &geo.HTTPObservation{Status: status, ResponseMS: timing.value()}
		r.Slow = r.ResponseMS != nil && *r.ResponseMS > 1000
		return r
	}
}
