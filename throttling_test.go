package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type deadlineLikeError struct{}

func (deadlineLikeError) Error() string   { return "timeout awaiting response headers" }
func (deadlineLikeError) Timeout() bool   { return true }
func (deadlineLikeError) Is(e error) bool { return e == context.DeadlineExceeded }

func TestRequestBudgetExcludesPauses(t *testing.T) {
	ctx, cancel := withRequestBudget(context.Background(), 60*time.Millisecond)
	defer cancel()
	budget := requestBudgetFrom(ctx)
	resume := budget.pause()
	child, stopChild := context.WithTimeout(ctx, time.Second)
	defer stopChild()
	time.Sleep(120 * time.Millisecond)
	if ctx.Err() != nil || child.Err() != nil {
		t.Fatalf("paused budget expired: %v / %v", ctx.Err(), child.Err())
	}
	resume()
	select {
	case <-child.Done():
	case <-time.After(time.Second):
		t.Fatal("resumed budget did not expire")
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || !errors.Is(child.Err(), context.DeadlineExceeded) {
		t.Fatalf("unexpected errors: %v / %v", ctx.Err(), child.Err())
	}
	resume() // Повторний виклик не має змінювати завершений бюджет.
}

func TestRequestBudgetRefundsRefusedAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := withRequestBudget(context.Background(), 10*time.Second)
		defer cancel()
		budget := requestBudgetFrom(ctx)
		for range 20 {
			time.Sleep(3 * time.Second)
			budget.refund(3 * time.Second)
		}
		if ctx.Err() != nil {
			t.Fatalf("slow refusals used up the page budget: %v", ctx.Err())
		}
		// Повернений час не перевищує початковий бюджет.
		budget.refund(time.Hour)
		time.Sleep(10*time.Second + time.Millisecond)
		synctest.Wait()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("budget outlived its limit: %v", ctx.Err())
		}
	})
}

func TestRequestBudgetFollowsParentCancellation(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := withRequestBudget(parent, time.Minute)
	defer cancel()
	defer requestBudgetFrom(ctx).pause()()
	cancelParent()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("parent cancellation was ignored during a pause")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal(ctx.Err())
	}
}

func TestRetryRoundTripperRetriesTransportTimeoutBeforeAttemptDeadline(t *testing.T) {
	var attempts atomic.Int32
	transport := &retryRoundTripper{
		base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return nil, deadlineLikeError{}
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
		}),
		policy: retryPolicy{maxRetries: 1, attemptTimeout: time.Minute, baseDelay: time.Nanosecond, maxDelay: time.Microsecond},
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com", nil)
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("header timeout was not retried: %v", err)
	}
	_ = resp.Body.Close()
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestHostPolicyAdaptsToThrottlingAndRecovers(t *testing.T) {
	target, _ := url.Parse("https://example.com/")
	manager := newHostPolicyManager(500*time.Millisecond, 2, 16, time.Minute)
	state := func() *hostPolicyState { return manager.states["example.com"] }

	manager.observeResponse(target, http.StatusTooManyRequests, "", time.Now())
	if s := state(); s.interval != 750*time.Millisecond || s.limit != 1 || time.Until(s.retryUntil) <= 0 {
		t.Fatalf("429 did not slow the host down: %+v", s)
	}
	manager.observeResponse(target, http.StatusTooManyRequests, "30", time.Now())
	if s := state(); s.interval != 750*time.Millisecond || time.Until(s.retryUntil) < 25*time.Second {
		t.Fatalf("Retry-After was not applied: %+v", s)
	}
	// Відмови поспіль — одна подія: інтервал зростає раз, далі лише пауза.
	for range 5 {
		manager.observeResponse(target, http.StatusTooManyRequests, "", time.Now())
	}
	if s := state(); s.interval != 750*time.Millisecond {
		t.Fatalf("one refusal episode slowed the host repeatedly: %+v", s)
	}
	// Одна відмова не залишає повільний сайт з одним запитом на сотні сторінок.
	for range hostRecoverySuccesses + 1 {
		manager.observeResponse(target, http.StatusOK, "", time.Now())
	}
	if s := state(); s.limit != 2 {
		t.Fatalf("concurrency did not recover: %+v", s)
	}
	for range 40 {
		manager.observeResponse(target, http.StatusTooManyRequests, "", time.Now())
		manager.observeResponse(target, http.StatusOK, "", time.Now())
	}
	if s := state(); s.interval != maxHostSlowInterval {
		t.Fatalf("interval = %s, want bounded %s", s.interval, maxHostSlowInterval)
	}
	previous := state().interval
	for range 1200 {
		manager.observeResponse(target, http.StatusOK, "", time.Now())
		if s := state(); s.interval > previous {
			t.Fatal("recovery increased the interval")
		} else {
			previous = s.interval
		}
	}
	if s := state(); s.interval != 500*time.Millisecond || s.limit != 2 || s.strikes != 0 || s.limited {
		t.Fatalf("host did not recover: %+v", s)
	}
}

func TestSingleBrokenPageDoesNotPauseHost(t *testing.T) {
	target, _ := url.Parse("https://example.com/")
	manager := newHostPolicyManager(500*time.Millisecond, 2, 16, time.Minute)
	for range maxPageUnavailableStrikes {
		manager.observeResponse(target, http.StatusServiceUnavailable, "", time.Now())
	}
	s := manager.states["example.com"]
	if time.Until(s.retryUntil) > 0 || s.limit != 2 || s.interval >= 2*time.Second {
		t.Fatalf("one unavailable page paused the whole host: %+v", s)
	}
	for range 2 * hostRecoverySuccesses {
		manager.observeResponse(target, http.StatusOK, "", time.Now())
	}
	if s.interval != 500*time.Millisecond {
		t.Fatalf("interval did not recover quickly: %s", s.interval)
	}
	for range maxPageUnavailableStrikes + 1 {
		manager.observeResponse(target, http.StatusServiceUnavailable, "", time.Now())
	}
	if time.Until(s.retryUntil) <= 0 || s.limit != 1 {
		t.Fatalf("continuous 503 did not pause the host: %+v", s)
	}
}

func TestHostPolicyRestoresConcurrencyForWaitingRequest(t *testing.T) {
	target, _ := url.Parse("https://example.com/")
	manager := newHostPolicyManager(time.Nanosecond, 2, 16, time.Minute)
	first, err := manager.acquire(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer first.release()
	manager.mu.Lock()
	manager.states["example.com"].limit = 1
	manager.mu.Unlock()
	acquired := make(chan error, 1)
	go func() {
		second, err := manager.acquire(context.Background(), target)
		if err == nil {
			second.release()
		}
		acquired <- err
	}()
	select {
	case <-acquired:
		t.Fatal("reduced concurrency was ignored")
	case <-time.After(30 * time.Millisecond):
	}
	manager.observeResponse(target, http.StatusOK, "", time.Now())
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiting request missed the restored concurrency")
	}
}

// runThrottledWorkers обходить count сторінок одного host двома worker.
func runThrottledWorkers(t *testing.T, schedulingCtx context.Context, server *httptest.Server, manager *hostPolicyManager, count int, fatal func(error)) []Result {
	t.Helper()
	transport := &retryRoundTripper{base: server.Client().Transport, policies: manager,
		policy: retryPolicy{maxRetries: 2, attemptTimeout: time.Second, baseDelay: time.Millisecond, maxDelay: 2 * time.Millisecond}}
	pages := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	jobs := make(chan AuditTarget, count)
	for i := range count {
		address := fmt.Sprintf("%s/page/%d", server.URL, i+1)
		jobs <- newAuditTarget(targetURLRecord{ID: int64(i + 1), URL: address}, address, []byte(testTargetFingerprintKey))
	}
	close(jobs)
	results := make(chan Result, count)
	cfg := Config{HTTPAttemptTimeout: time.Second, HTTPTotalTimeout: 200 * time.Millisecond, RobotsAttemptTimeout: time.Second, RobotsTotalTimeout: 200 * time.Millisecond, MaxHTMLBodyBytes: DefaultMaxHTMLBodyBytes}
	cache := newRobotsPolicyCache(time.Hour, 16)
	var wg sync.WaitGroup
	for id := 1; id <= 2; id++ {
		wg.Add(1)
		go worker(schedulingCtx, context.Background(), id, jobs, results, pages, newRobotsHTTPClient(transport), cache, nil, cfg, &wg, fatal)
	}
	wg.Wait()
	close(results)
	var collected []Result
	for result := range results {
		collected = append(collected, result)
	}
	return collected
}

func throttlingFixture(t *testing.T, page http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		page(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestRetryAfterLongerThanBudgetDoesNotFailQueuedPages(t *testing.T) {
	var limited atomic.Bool
	server := throttlingFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		if limited.CompareAndSwap(false, true) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<title>Page</title>")
	})
	manager := newHostPolicyManager(time.Millisecond, 2, 16, time.Minute)
	started := time.Now()
	results := runThrottledWorkers(t, context.Background(), server, manager, 6, nil)
	if len(results) != 6 {
		t.Fatalf("results = %d, want 6", len(results))
	}
	for _, result := range results {
		if result.Error != nil || result.Data.StatusCode == nil || *result.Data.StatusCode != http.StatusOK {
			t.Fatalf("pause became a page failure: %+v", result.Error)
		}
	}
	if elapsed := time.Since(started); elapsed < 900*time.Millisecond {
		t.Fatalf("Retry-After was ignored: %s", elapsed)
	}
}

func TestContinuousThrottlingStopsSiteCrawlWithoutPageErrors(t *testing.T) {
	server := throttlingFixture(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	newManager := func() *hostPolicyManager {
		manager := newHostPolicyManager(time.Microsecond, 2, 16, time.Minute)
		manager.pauseBase = time.Millisecond
		return manager
	}
	scheduling, stop := context.WithCancel(context.Background())
	defer stop()
	var cause atomic.Value
	results := runThrottledWorkers(t, scheduling, server, newManager(), 12, func(err error) { cause.CompareAndSwap(nil, err); stop() })
	err, _ := cause.Load().(error)
	if !errors.Is(err, errHostThrottled) {
		t.Fatalf("site crawl was not stopped: %v", err)
	}
	for _, result := range results {
		if result.Data.ErrorCode != errorCodeRateLimited {
			t.Fatalf("throttling was reported as %q", result.Data.ErrorCode)
		}
	}
	// Для списку URL інші host мають перевірятися далі, тому потрібні результати.
	results = runThrottledWorkers(t, context.Background(), server, newManager(), 12, nil)
	if len(results) != 12 {
		t.Fatalf("results = %d, want 12", len(results))
	}
	for _, result := range results {
		if result.Data.ErrorCode != errorCodeRateLimited || result.Data.StatusCode != nil {
			t.Fatalf("unexpected throttled result: %+v", result.Data)
		}
	}
}

func TestCancellationInterruptsHostPause(t *testing.T) {
	server := throttlingFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	scheduling, stop := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, stop)
	started := time.Now()
	results := runThrottledWorkers(t, scheduling, server, newHostPolicyManager(time.Millisecond, 2, 16, 5*time.Minute), 4, nil)
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("cancellation waited for the host pause: %s", elapsed)
	}
	if len(results) != 0 {
		t.Fatalf("interrupted targets were reported as checked: %d", len(results))
	}
}

// Зупинка не повинна чекати, доки черга дійде до сайту з повільним темпом.
func TestCancellationInterruptsPacedQueue(t *testing.T) {
	server := throttlingFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		htmlTestPage(w)
	})
	host := strings.Split(strings.TrimPrefix(server.URL, "http://"), ":")[0]
	manager := newHostPolicyManager(time.Millisecond, 2, 16, time.Minute)
	manager.known = map[string]time.Duration{host: 5 * time.Second}
	scheduling, stop := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, stop)
	started := time.Now()
	results := runThrottledWorkers(t, scheduling, server, manager, 6, nil)
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("cancellation waited for the paced queue: %s", elapsed)
	}
	for _, result := range results {
		if result.Error != nil {
			t.Fatalf("an unsent request was reported as a page error: %v", result.Error)
		}
	}
}

func htmlTestPage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, "<!doctype html><title>Page</title><h1>Page</h1>")
}
