package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// limiterModel вирішує під час запиту, чи пускає його сайт, і який Retry-After додає.
type limiterModel func(now time.Time) (allowed bool, retryAfter string)

// slidingWindow — лічильник як у Cloudflare: попереднє вікно враховується
// пропорційно залишку, відмови теж рахуються, а lag — запізнення лічильника.
func slidingWindow(limit int, window, lag time.Duration) func() limiterModel {
	return func() limiterModel {
		counts := map[int64]float64{}
		var recent []time.Time
		return func(now time.Time) (bool, string) {
			for len(recent) > 0 && now.Sub(recent[0]) >= lag {
				counts[recent[0].UnixNano()/int64(window)]++
				recent = recent[1:]
			}
			recent = append(recent, now)
			index := now.UnixNano() / int64(window)
			part := float64(now.UnixNano()%int64(window)) / float64(window)
			return counts[index-1]*(1-part)+counts[index] < float64(limit), ""
		}
	}
}

func fixedWindow(limit int, window time.Duration, announce bool) func() limiterModel {
	return func() limiterModel {
		var started time.Time
		used := 0
		return func(now time.Time) (bool, string) {
			if started.IsZero() || now.Sub(started) >= window {
				started, used = now, 0
			}
			if used >= limit {
				if announce {
					return false, started.Add(window).UTC().Add(time.Second).Format(http.TimeFormat)
				}
				return false, ""
			}
			used++
			return true, ""
		}
	}
}

func tokenBucket(every time.Duration, burst float64) func() limiterModel {
	return func() limiterModel {
		tokens, last := burst, time.Time{}
		return func(now time.Time) (bool, string) {
			if !last.IsZero() {
				tokens = min(burst, tokens+float64(now.Sub(last))/float64(every))
			}
			last = now
			if tokens < 1 {
				return false, ""
			}
			tokens--
			return true, ""
		}
	}
}

type paceResult struct {
	pages, refused, failed int
	elapsed                time.Duration
}

func simulatePace(manager *hostPolicyManager, model limiterModel, latency time.Duration, pages int, limit time.Duration) paceResult {
	var result paceResult
	var refused, done, failed, next atomic.Int64
	var mu sync.Mutex
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		allowed, retryAfter := model(time.Now())
		mu.Unlock()
		time.Sleep(latency)
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: req}
		if !allowed {
			refused.Add(1)
			resp.StatusCode = 429
			if retryAfter != "" {
				resp.Header.Set("Retry-After", retryAfter)
			}
		}
		return resp, nil
	})
	transport := &retryRoundTripper{base: base, policies: manager, policy: retryPolicy{maxRetries: 2, attemptTimeout: 15 * time.Second, baseDelay: 200 * time.Millisecond, maxDelay: 2 * time.Second}}
	started := time.Now()
	ctx, cancel := context.WithDeadline(context.Background(), started.Add(limit))
	defer cancel()
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for ctx.Err() == nil && next.Add(1) <= int64(pages) {
				budgetCtx, stop := withRequestBudget(ctx, 30*time.Second)
				req, _ := http.NewRequestWithContext(budgetCtx, http.MethodGet, "https://limited.example/page", nil)
				resp, err := transport.RoundTrip(req)
				if err == nil && resp.StatusCode == 200 {
					done.Add(1)
				} else if errors.Is(err, errHostThrottled) || err == nil {
					failed.Add(1)
				}
				if err != nil {
					cancel() // Обхід завершено: сайт замовк або час вичерпано.
				}
				if resp != nil {
					_ = resp.Body.Close()
				}
				stop()
			}
		})
	}
	wg.Wait()
	result.pages, result.refused, result.failed, result.elapsed = int(done.Load()), int(refused.Load()), int(failed.Load()), time.Since(started)
	return result
}

func newSpeedManager() *hostPolicyManager {
	m := newHostPolicyManager(maxSpeedInterval, 16, 16, MaxRetryAfterDelay)
	m.adaptive = true
	return m
}

// Обхід має брати майже весь темп, який дозволяє сайт, хоч би як він рахував
// запити, і не псувати сторінок. Час у цих перевірках віртуальний.
func TestCrawlPaceFollowsSiteLimit(t *testing.T) {
	quiet := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(quiet)
	for _, c := range []struct {
		name    string
		model   func() limiterModel
		allowed float64 // сторінок за хвилину
	}{
		{"25 за хвилину, ковзне вікно", slidingWindow(25, time.Minute, 2*time.Second), 25},
		{"100 за хвилину, ковзне вікно", slidingWindow(100, time.Minute, 2*time.Second), 100},
		{"50 за 10 секунд", slidingWindow(50, 10*time.Second, time.Second), 300},
		{"150 за 5 хвилин", fixedWindow(150, 5*time.Minute, false), 30},
		{"60 за хвилину, Retry-After", fixedWindow(60, time.Minute, true), 60},
		{"60 за хвилину", fixedWindow(60, time.Minute, false), 60},
		{"2 за секунду, запас 10", tokenBucket(500*time.Millisecond, 10), 120},
		{"1 за 5 секунд, запас 5", tokenBucket(5*time.Second, 5), 12},
	} {
		for _, latency := range []time.Duration{50 * time.Millisecond, time.Second} {
			t.Run(c.name+"/"+latency.String(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					span := 2 * time.Hour
					r := simulatePace(newSpeedManager(), c.model(), latency, 1<<30, span)
					share := float64(r.pages) / span.Minutes() / c.allowed
					if r.failed != 0 || share < 0.93 {
						t.Fatalf("сторінок %d (%.0f%% ліміту), відмов %d, помилок %d", r.pages, 100*share, r.refused, r.failed)
					}
				})
			})
		}
	}
}

// Одночасні відмови — одна подія: інакше 16 запитів у польоті зупинили б аудит.
func TestSimultaneousRefusalsCountOnce(t *testing.T) {
	manager := newSpeedManager()
	target, _ := url.Parse("https://limited.example/")
	started := time.Now()
	for range 3 * maxHostThrottleStrikes {
		manager.observeResponse(target, http.StatusTooManyRequests, "", started)
	}
	state := manager.states["limited.example"]
	if state.strikes != 1 {
		t.Fatalf("strikes = %d, want one refusal event", state.strikes)
	}
	manager.observeResponse(target, http.StatusOK, "", started)
	if state.strikes != 1 || !state.slowed {
		t.Fatal("a response to an earlier request ended the refusal event")
	}
	manager.observeResponse(target, http.StatusOK, "", time.Now())
	if state.strikes != 0 || state.slowed {
		t.Fatal("a page served after the refusal did not resume the crawl")
	}
}

func TestRememberedPaceSkipsRefusalsAndNoticesRemovedLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := newSpeedManager()
		manager.known = map[string]time.Duration{"limited.example": 2470 * time.Millisecond}
		r := simulatePace(manager, slidingWindow(25, time.Minute, 2*time.Second)(), 300*time.Millisecond, 1<<30, 10*time.Minute)
		if r.refused > 5 || r.pages < 225 {
			t.Fatalf("pages=%d refused=%d: remembered pace was not used", r.pages, r.refused)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		manager := newSpeedManager()
		manager.known = map[string]time.Duration{"limited.example": 2470 * time.Millisecond}
		open := func(time.Time) (bool, string) { return true, "" }
		r := simulatePace(manager, open, 300*time.Millisecond, 5000, time.Hour)
		if state := manager.states["limited.example"]; state.limited || r.elapsed > 15*time.Minute {
			t.Fatalf("elapsed=%s interval=%s: removed limit was not noticed", r.elapsed, state.interval)
		}
	})
}

// Темп показуємо лише тоді, коли він щось означає: не під час різкого старту
// й не через одну сторінку з HTTP 503.
func TestReportedPaceIsMeaningful(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := newSpeedManager()
		type report struct {
			interval time.Duration
			limited  bool
		}
		var last report
		manager.onPace = func(_ string, interval time.Duration, limited bool) { last = report{interval, limited} }
		target, _ := url.Parse("https://limited.example/")
		for range maxPageUnavailableStrikes {
			manager.observeResponse(target, http.StatusServiceUnavailable, "", time.Now())
		}
		if last.limited {
			t.Fatal("one unavailable page was reported as a site limit")
		}
		for range 2 * hostRecoverySuccesses {
			manager.observeResponse(target, http.StatusOK, "", time.Now())
		}
		started := time.Now()
		manager.mu.Lock()
		manager.states["limited.example"].resumedAt = started
		manager.mu.Unlock()
		for range 30 {
			time.Sleep(10 * time.Millisecond)
			manager.observeResponse(target, http.StatusOK, "", time.Now())
		}
		manager.observeResponse(target, http.StatusTooManyRequests, "", time.Now())
		if !last.limited || last.interval != 0 {
			t.Fatalf("a burst was reported as %+v", last)
		}
		time.Sleep(time.Minute)
		manager.observeResponse(target, http.StatusOK, "", time.Now())
		if !last.limited || last.interval < time.Second {
			t.Fatalf("pace after the pause was reported as %+v", last)
		}
	})
}
