//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// resumeFixture — сайт із 40 сторінок у sitemap; рахує кожне звернення.
type resumeFixture struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
	// gate не дає обходу завершитися раніше, ніж тест його зупинить.
	gate chan struct{}
	free int
}

func newResumeFixture(t *testing.T, free int) *resumeFixture {
	t.Helper()
	f := &resumeFixture{hits: map[string]int{}, gate: make(chan struct{}), free: free}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /\nSitemap: http://%s/sitemap.xml\n", r.Host)
			return
		case "/sitemap.xml":
			_, _ = fmt.Fprint(w, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
			for i := range 20 {
				_, _ = fmt.Fprintf(w, "<url><loc>http://%s/page/%d</loc></url><url><loc>http://%s/ru/page/%d</loc></url>", r.Host, i, r.Host, i)
			}
			_, _ = fmt.Fprint(w, "</urlset>")
			return
		}
		f.mu.Lock()
		f.hits[r.URL.RequestURI()]++
		blocked := len(f.hits) > f.free
		f.mu.Unlock()
		if blocked {
			select {
			case <-f.gate:
			case <-r.Context().Done():
				return
			}
		}
		htmlPage(w, "<title>"+r.URL.Path+"</title>", `<h1>Page</h1><a href="/page/1?sort=price">sort</a><a href="/ru/">ru</a><a href="/about">about</a>`)
	}))
	t.Cleanup(f.Close)
	return f
}

func waitManager(t *testing.T, ctx context.Context, m *AuditManager) {
	t.Helper()
	m.mu.Lock()
	done := m.done
	m.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func waitProgress(t *testing.T, ctx context.Context, app *webServer, id string, ready func(webProgress) bool) webProgress {
	t.Helper()
	for {
		w := deleteTestCall(app, http.MethodGet, "/api/audits/"+id+"/progress")
		var p webProgress
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || w.Code != http.StatusOK {
			t.Fatalf("progress: HTTP %d %s", w.Code, w.Body.String())
		}
		if ready(p) {
			return p
		}
		select {
		case <-ctx.Done():
			t.Fatalf("progress did not become ready: %+v", p)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestStoppedSiteAuditResumesWithoutRescanning(t *testing.T) {
	for _, stop := range []string{"button", "restart"} {
		t.Run(stop, func(t *testing.T) {
			ctx, pool, cfg := webIntegration(t)
			site := newResumeFixture(t, 10)
			root, shutdown := context.WithCancel(ctx)
			defer shutdown()
			app := deleteTestServer(root, pool, cfg)
			app.manager.publish = func(context.Context, *pgxpool.Pool, Config, bool) {}
			id, err := app.manager.start(ctx, nil, "", siteCrawlOptions{RootURL: site.URL, MaxPages: 100, MaxDepth: 3, UseSitemaps: true})
			if err != nil {
				t.Fatal(err)
			}
			running := waitProgress(t, ctx, app, id, func(p webProgress) bool { return p.Counts["completed"] >= 10 })
			// Черга sitemap входить у прогрес, хоча більшість її сторінок ще не є цілями.
			if running.Remaining < 25 || running.Percentage > 50 {
				t.Fatalf("remaining=%d percentage=%.0f: sitemap queue is not visible", running.Remaining, running.Percentage)
			}
			if stop == "button" {
				if w := deleteTestCall(app, http.MethodPost, "/api/audits/"+id+"/cancel"); w.Code != http.StatusAccepted && w.Code != http.StatusBadRequest {
					t.Fatalf("cancel: HTTP %d %s", w.Code, w.Body.String())
				}
				app.manager.cancelRun(id)
			} else {
				shutdown()
			}
			waitManager(t, ctx, app.manager)
			run, err := loadWebRun(ctx, pool, cfg, id)
			if err != nil || run.Status != auditRunStatusCanceled || !run.Resumable {
				t.Fatalf("run=%+v error=%v", run, err)
			}
			stopped, err := loadWebProgress(ctx, pool, cfg, id)
			if err != nil || stopped.Percentage >= 100 {
				t.Fatalf("a stopped audit looks finished: %+v error=%v", stopped, err)
			}
			// Сторінки в черзі не є сторінками, які сайт не показав.
			coverage, err := loadReportCoverage(ctx, pool, id)
			reasons := strings.Join(coverage.Reasons, "; ")
			if err != nil || !coverage.Partial || !strings.Contains(reasons, "ще не перевірено") || strings.Contains(reasons, "сайт не показав") {
				t.Fatalf("reasons=%q error=%v", reasons, err)
			}
			rows, err := pool.Query(ctx, `SELECT safe_url FROM audit_results WHERE run_id=$1`, id)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || len(saved) < 10 {
				t.Fatalf("saved=%d error=%v", len(saved), err)
			}

			close(site.gate)
			next := newAuditManager(ctx, pool, cfg)
			next.publish = func(context.Context, *pgxpool.Pool, Config, bool) {}
			if _, err = next.start(ctx, nil, id); err != nil {
				t.Fatal(err)
			}
			waitManager(t, ctx, next)
			if run, err = loadWebRun(ctx, pool, cfg, id); err != nil || run.Status != auditRunStatusCompleted || run.Resumable {
				t.Fatalf("run=%+v error=%v", run, err)
			}
			var results, distinct int
			if err = pool.QueryRow(ctx, `SELECT COUNT(*),COUNT(DISTINCT safe_url) FROM audit_results WHERE run_id=$1`, id).Scan(&results, &distinct); err != nil {
				t.Fatal(err)
			}
			if results != 44 || distinct != results || run.Total != 44 {
				t.Fatalf("results=%d distinct=%d total=%d, want 44 pages", results, distinct, run.Total)
			}
			for _, page := range saved {
				if path := strings.TrimPrefix(page, site.URL); path != "/" && !strings.Contains(path, "?") && site.hits[path] != 1 {
					t.Fatalf("saved page %s was requested %d times", path, site.hits[path])
				}
			}
			var leftover int
			if err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_run_targets WHERE run_id=$1 AND request_url<>''`, id).Scan(&leftover); err != nil || leftover != 0 {
				t.Fatalf("leftover=%d error=%v", leftover, err)
			}
		})
	}
}

func TestExcludedAddressesAreNotRequested(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	site := newResumeFixture(t, 1000)
	app := deleteTestServer(ctx, pool, cfg)
	app.manager.publish = func(context.Context, *pgxpool.Pool, Config, bool) {}
	id, err := app.manager.start(ctx, nil, "", siteCrawlOptions{RootURL: site.URL, MaxPages: 100, MaxDepth: 3, UseSitemaps: true, Exclude: []string{" /RU/ ", "?", "/ru/"}})
	if err != nil {
		t.Fatal(err)
	}
	waitManager(t, ctx, app.manager)
	run, err := loadWebRun(ctx, pool, cfg, id)
	if err != nil || run.Status != auditRunStatusCompleted || run.Total != 22 {
		t.Fatalf("run=%+v error=%v, want 22 pages", run, err)
	}
	for path := range site.hits {
		if strings.Contains(path, "/ru/") || strings.Contains(path, "?") {
			t.Fatalf("excluded address was requested: %s", path)
		}
	}
	coverage, err := loadReportCoverage(ctx, pool, id)
	if err != nil || coverage.Excluded != 22 || !coverage.GraphPartial {
		t.Fatalf("coverage=%+v error=%v", coverage, err)
	}
	var patterns []string
	var limited bool
	if err = pool.QueryRow(ctx, `SELECT exclude_patterns,limit_reached FROM audit_site_crawls WHERE run_id=$1`, id).Scan(&patterns, &limited); err != nil || len(patterns) != 2 || limited {
		t.Fatalf("patterns=%q limited=%v error=%v", patterns, limited, err)
	}
	w := deleteTestCall(app, http.MethodGet, "/api/audits/"+id+"/coverage")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"excluded"`) {
		t.Fatalf("coverage: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestHostPaceIsRememberedBetweenAudits(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	if _, err := pool.Exec(ctx, `DELETE FROM host_crawl_pace`); err != nil {
		t.Fatal(err)
	}
	manager := newHostPolicyManager(20*time.Millisecond, 16, 16, time.Minute)
	manager.mu.Lock()
	state := manager.getOrCreateStateLocked("limited.example")
	state.limited, state.interval, state.refusedPace = true, 2300*time.Millisecond, 2400*time.Millisecond
	manager.getOrCreateStateLocked("fast.example")
	manager.mu.Unlock()
	saveHostPaces(ctx, pool, cfg, manager.limitedPaces())
	known := loadHostPaces(ctx, pool, cfg)
	if len(known) != 1 || known["limited.example"] != 2472*time.Millisecond {
		t.Fatalf("known=%v", known)
	}
	next := newHostPolicyManager(20*time.Millisecond, 16, 16, time.Minute)
	next.known = known
	next.mu.Lock()
	remembered := next.getOrCreateStateLocked("limited.example")
	if remembered.interval != 2472*time.Millisecond || !remembered.limited {
		t.Fatalf("remembered=%+v", remembered)
	}
	remembered.interval, remembered.limited = next.interval, false
	next.mu.Unlock()
	// Сайт зняв обмеження: наступний аудит має стартувати на повній швидкості.
	saveHostPaces(ctx, pool, cfg, next.limitedPaces())
	if known = loadHostPaces(ctx, pool, cfg); len(known) != 0 {
		t.Fatalf("known=%v after the limit was removed", known)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO host_crawl_pace(host,interval_ms,observed_at) VALUES('old.example',2000,CURRENT_TIMESTAMP-INTERVAL '30 days')`); err != nil {
		t.Fatal(err)
	}
	if known = loadHostPaces(ctx, pool, cfg); len(known) != 0 {
		t.Fatalf("known=%v: an outdated limit was used", known)
	}
}
