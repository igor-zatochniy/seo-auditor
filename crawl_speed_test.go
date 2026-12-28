package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appconfig "github.com/igor-zatochniy/seo-auditor/internal/config"
)

func TestCrawlSpeedFitsMemoryAndRendering(t *testing.T) {
	cfg := Config{Workers: 2, MaxConcurrentPerHost: 2, RateLimitInterval: 250 * time.Millisecond, MaxHTMLBodyBytes: 8 << 20, MaxHTMLTokenBytes: 5 << 20, CrawlSpeed: appconfig.CrawlSpeedMax}
	for limit, want := range map[int64]int{1 << 30: 16, 8 << 30: 16, 256 << 20: 4, 64 << 20: 1} {
		if got := speedWorkers(limit, cfg); got != want {
			t.Errorf("speedWorkers(%d MiB) = %d, want %d", limit>>20, got, want)
		}
	}
	if fast := withCrawlSpeed(cfg); fast.Workers < cfg.Workers || !fast.AdaptiveConcurrency || fast.RateLimitInterval != maxSpeedInterval {
		t.Fatalf("max speed was not applied: %+v", fast)
	}
	careful := cfg
	careful.CrawlSpeed = appconfig.CrawlSpeedCareful
	if got := withCrawlSpeed(careful); got.Workers != 2 || got.AdaptiveConcurrency || got.RateLimitInterval != 250*time.Millisecond {
		t.Fatalf("configured limits were ignored: %+v", got)
	}
	rendered := cfg
	rendered.RenderJavaScript = true
	if got := withCrawlSpeed(rendered); got.Workers != 2 || !got.AdaptiveConcurrency || got.MaxConcurrentPerHost < 4 || got.RateLimitInterval != maxSpeedInterval {
		t.Fatalf("JavaScript audit must open pages one by one at full pace: %+v", got)
	}
}

// crawlTestSite обходить сервер 16 workers так, як це робить режим max.
func crawlTestSite(t *testing.T, handler http.HandlerFunc, pages int) (*hostPolicyManager, int) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	manager := newHostPolicyManager(time.Millisecond, maxSpeedWorkers, 16, time.Minute)
	manager.adaptive = true
	client := &http.Client{Transport: &retryRoundTripper{base: server.Client().Transport, policies: manager,
		policy: retryPolicy{maxRetries: 2, attemptTimeout: 5 * time.Second, baseDelay: 20 * time.Millisecond, maxDelay: 200 * time.Millisecond}}}
	jobs := make(chan struct{}, pages)
	for range pages {
		jobs <- struct{}{}
	}
	close(jobs)
	var failed atomic.Int64
	var wg sync.WaitGroup
	for range maxSpeedWorkers {
		wg.Go(func() {
			for range jobs {
				ctx, cancel := withRequestBudget(context.Background(), 20*time.Second)
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
				resp, err := client.Do(req)
				if err != nil || resp.StatusCode != http.StatusOK {
					failed.Add(1)
				}
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				cancel()
			}
		})
	}
	wg.Wait()
	return manager, int(failed.Load())
}

func crawlTestState(m *hostPolicyManager) *hostPolicyState {
	for _, state := range m.states {
		return state
	}
	return nil
}

func TestMaxSpeedRampsUpOnHealthySite(t *testing.T) {
	manager, failed := crawlTestSite(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}, 300)
	if state := crawlTestState(manager); failed != 0 || state.limit != maxSpeedWorkers {
		t.Fatalf("failed=%d limit=%d, want full concurrency", failed, state.limit)
	}
}

func TestMaxSpeedDoesNotReportOverloadAsBrokenPages(t *testing.T) {
	const capacity = 5
	var active atomic.Int64
	manager, failed := crawlTestSite(t, func(w http.ResponseWriter, _ *http.Request) {
		defer active.Add(-1)
		if active.Add(1) > capacity {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}, 300)
	if state := crawlTestState(manager); failed != 0 || state.ceiling > capacity+3 {
		t.Fatalf("failed=%d ceiling=%d for a site that serves %d requests", failed, state.ceiling, capacity)
	}
}

func TestMaxSpeedKeepsPaceWithGenuinelyBrokenPages(t *testing.T) {
	var number atomic.Int64
	manager, failed := crawlTestSite(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(10 * time.Millisecond)
		if number.Add(1)%20 == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}, 300)
	if state := crawlTestState(manager); failed == 0 || state.limit != maxSpeedWorkers {
		t.Fatalf("failed=%d limit=%d: broken pages slowed the crawl", failed, state.limit)
	}
}

func TestRateEstimateFollowsServerWindow(t *testing.T) {
	manager := newHostPolicyManager(20*time.Millisecond, 16, 16, time.Minute)
	state := manager.getOrCreateStateLocked("example.com")
	now := time.Now()
	// Сайт віддав 30 сторінок одразу й до кінця хвилини мовчав.
	state.resumedAt, state.served = now.Add(-time.Minute), 30
	if got := manager.resumedInterval(state, now); got < 2*time.Second || got > 2200*time.Millisecond {
		t.Fatalf("interval = %s for a limit of 30 requests per minute", got)
	}
	// Після рівного обходу відмова означає лише невелике перевищення.
	state.interval, state.trend, state.paced = 1900*time.Millisecond, 2*time.Second, hostSteadySuccesses
	if got := manager.refusedInterval(state); got != 2160*time.Millisecond || state.refusedPace != 2*time.Second {
		t.Fatalf("interval = %s, refused pace = %s after a steady crawl", got, state.refusedPace)
	}
}

func TestThrottledHostIsReportedOnlyForActiveRun(t *testing.T) {
	run := &activeAudit{}
	manager := &AuditManager{active: map[string]*activeAudit{"run": run, "other": {}}}
	run.throttled.Store(&hostSlowdown{host: "example.com", interval: time.Second})
	if got := manager.slowdown("run"); got == nil || got.host != "example.com" || manager.slowdown("other") != nil {
		t.Fatal("throttled host is attributed to a wrong run")
	}
}
