//go:build integration

package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/structureddata"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/net/dns/dnsmessage"
)

// Домени *.test резолвляться у loopback лише всередині тестового процесу, а
// *.far.test — в іншу його адресу, ніби сайт працює на окремому сервері.
func loopbackTestDNS(t *testing.T) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, addr, err := conn.ReadFrom(buffer)
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if query.Unpack(buffer[:n]) != nil {
				continue
			}
			response := dnsmessage.Message{Header: dnsmessage.Header{ID: query.ID, Response: true, RecursionAvailable: true}, Questions: query.Questions}
			for _, q := range query.Questions {
				if q.Type == dnsmessage.TypeA && strings.HasSuffix(q.Name.String(), ".test.") {
					server := byte(1)
					if strings.HasSuffix(q.Name.String(), ".far.test.") {
						server = 2
					}
					response.Answers = append(response.Answers, dnsmessage.Resource{
						Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET},
						Body:   &dnsmessage.AResource{A: [4]byte{127, 0, 0, server}},
					})
				}
			}
			if packed, err := response.Pack(); err == nil {
				_, _ = conn.WriteTo(packed, addr)
			}
		}
	}()
	original := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", conn.LocalAddr().String())
	}}
	t.Cleanup(func() { net.DefaultResolver = original; _ = conn.Close() })
	publicDNSFixture(t, nil)
}

func hostFixture(t *testing.T, hosts map[string]http.HandlerFunc) string {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		if handler := hosts[host]; handler != nil {
			handler(w, r)
			return
		}
		http.NotFound(w, r)
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	u, _ := url.Parse(server.URL)
	for host := range hosts {
		if !strings.HasSuffix(host, ".far.test") {
			continue
		}
		listener, err := net.Listen("tcp", "127.0.0.2:"+u.Port())
		if err != nil {
			t.Fatal(err)
		}
		far := &http.Server{Handler: handler, ReadHeaderTimeout: time.Minute}
		go func() { _ = far.Serve(listener) }()
		t.Cleanup(func() { _ = far.Close() })
		break
	}
	return u.Port()
}

func htmlPage(w http.ResponseWriter, head, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, "<!doctype html><html><head>"+head+"</head><body><main>"+body+"</main></body></html>")
}

func runSiteFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, cfg *Config, root string) int {
	t.Helper()
	if err := createSiteAuditRun(ctx, pool, cfg, siteCrawlOptions{RootURL: root, MaxPages: 20, MaxDepth: 2, UseSitemaps: true}); err != nil {
		t.Fatal(err)
	}
	return executeCapturedAuditRun(ctx, pool, *cfg, false)
}

func siteApp(t *testing.T, ctx context.Context, pool *pgxpool.Pool, cfg Config) *webServer {
	t.Helper()
	app := extensionApp(cfg)
	app.pool = pool
	app.manager = newAuditManager(ctx, pool, cfg)
	app.manager.publish = func(context.Context, *pgxpool.Pool, Config, bool) {}
	return app
}

func TestSiteCrawlFollowsSameSiteRedirect(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	var port string
	var rootHits atomic.Int32
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://www.shop.test:"+port+r.URL.Path, http.StatusMovedPermanently)
	}
	port = hostFixture(t, map[string]http.HandlerFunc{
		"shop.test": redirect,
		"www.shop.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" && !comparesVersions(r) {
				rootHits.Add(1)
			}
			if strings.HasPrefix(r.URL.Path, "/seo-auditor-") {
				http.NotFound(w, r)
				return
			}
			switch r.URL.Path {
			case "/robots.txt":
				_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /\nSitemap: http://www.shop.test:%s/sitemap.xml\n", port)
			case "/sitemap.xml":
				_, _ = fmt.Fprintf(w, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>http://www.shop.test:%s/from-sitemap</loc></url></urlset>`, port)
			default:
				htmlPage(w, "<title>Page "+r.URL.Path+"</title>", `<h1>Page</h1><a href="/first">1</a><a href="/second">2</a>`)
			}
		},
	})
	if code := runSiteFixture(t, ctx, pool, &cfg, "http://shop.test:"+port+"/"); code != exitSuccess {
		t.Fatalf("exit code %d", code)
	}
	if rootHits.Load() != 1 {
		t.Fatalf("final root was fetched %d times, want 1", rootHits.Load())
	}
	var responseMS *int64
	if err := pool.QueryRow(ctx, `SELECT (geo_signals->'http'->>'response_ms')::BIGINT FROM audit_results WHERE run_id=$1 AND target_id=1`, cfg.RunID).Scan(&responseMS); err != nil || responseMS == nil {
		t.Fatalf("reused response lost its timing: %v err=%v", responseMS, err)
	}
	progress, err := loadWebProgress(ctx, pool, cfg, cfg.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Run.Status != auditRunStatusCompleted || progress.Run.Total != 4 || progress.Run.Successful != 4 {
		t.Fatalf("crawl stopped at the redirect: %+v", progress.Run)
	}
	if progress.Notice == nil || progress.Notice.Kind != siteNoticeFollowed || !strings.Contains(progress.Notice.From, "//shop.test") || !strings.Contains(progress.Notice.To, "//www.shop.test") {
		t.Fatalf("notice = %+v", progress.Notice)
	}
	coverage, err := loadReportCoverage(ctx, pool, cfg.RunID)
	if err != nil || coverage.Known != 4 || coverage.Checked != 4 || coverage.SitemapKnown != 1 || coverage.Partial {
		t.Fatalf("coverage = %+v err=%v", coverage, err)
	}
	var unreachable int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_site_nodes WHERE run_id=$1 AND crawl_depth IS NULL AND NOT in_sitemap`, cfg.RunID).Scan(&unreachable); err != nil || unreachable != 0 {
		t.Fatalf("unreachable=%d err=%v", unreachable, err)
	}
}

func TestExternalRedirectOffersContinuation(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	var port string
	port = hostFixture(t, map[string]http.HandlerFunc{
		"old.test": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://new.test:"+port+"/start?token=private#top", http.StatusFound)
		},
		"new.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/robots.txt" || r.URL.Path == "/sitemap.xml" {
				http.NotFound(w, r)
				return
			}
			htmlPage(w, "<title>New</title>", `<h1>New</h1><a href="/next">next</a>`)
		},
	})
	runSiteFixture(t, ctx, pool, &cfg, "http://old.test:"+port+"/")
	app := siteApp(t, ctx, pool, cfg)
	progress, err := loadWebProgress(ctx, pool, cfg, cfg.RunID)
	if err != nil || progress.Run.Total != 1 || progress.Notice == nil || progress.Notice.Kind != siteNoticeExternal || strings.Contains(progress.Notice.To, "private") {
		t.Fatalf("progress=%+v notice=%+v err=%v", progress.Run, progress.Notice, err)
	}
	response := extensionAPI(t, app, http.MethodPost, "/api/audits/"+cfg.RunID+"/continue-redirect", map[string]any{})
	if response.Code != http.StatusAccepted {
		t.Fatalf("continue: %d %s", response.Code, response.Body)
	}
	var created struct{ ID string }
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	<-app.manager.done
	next, err := loadWebProgress(ctx, pool, cfg, created.ID)
	if err != nil || next.Run.Status != auditRunStatusCompleted || next.Run.Total != 2 || next.Notice != nil {
		t.Fatalf("continued run=%+v notice=%+v err=%v", next.Run, next.Notice, err)
	}
	if response = extensionAPI(t, app, http.MethodPost, "/api/audits/"+created.ID+"/continue-redirect", map[string]any{}); response.Code != http.StatusConflict {
		t.Fatalf("run without a redirect was continued: %d", response.Code)
	}
}

func TestMalformedPagesDoNotFailSiteCrawl(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	port := hostFixture(t, map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt", "/sitemap.xml":
			http.NotFound(w, r)
		case "/nul":
			htmlPage(w, "<title>Nul</title>", "<h1>a\x00b</h1><a href=\"/ok\">a\x00b</a>")
		case "/header":
			w.Header().Set("X-Robots-Tag", "caf\xe9")
			htmlPage(w, "<title>Header</title>", "<h1>Header</h1>")
		default:
			htmlPage(w, "<title>Ok</title>", `<h1>Ok</h1><a href="/nul">1</a><a href="/header">2</a><a href="/ok">3</a>`)
		}
	}})
	if code := runSiteFixture(t, ctx, pool, &cfg, "http://site.test:"+port+"/"); code != exitSuccess {
		t.Fatalf("exit code %d", code)
	}
	run, err := loadWebRun(ctx, pool, cfg, cfg.RunID)
	if err != nil || run.Status != auditRunStatusCompleted || run.Successful != 4 {
		t.Fatalf("run=%+v err=%v", run, err)
	}
}

func TestRejectedPageDataIsStoredAsPageError(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{"https://example.com/bad", "https://example.com/good"}); err != nil {
		t.Fatal(err)
	}
	records, err := claimTargetURLBatch(ctx, pool, cfg, 2)
	if err != nil || len(records) != 2 {
		t.Fatalf("records=%d err=%v", len(records), err)
	}
	results := make(chan Result, 2)
	for i, record := range records {
		data := SEOData{URL: record.URL, StatusCode: httpStatus(200), ScanStatus: scanStatusCompleted, RobotsAllowed: true, RobotsOutcome: robotsOutcomeAllowed}
		if i == 0 {
			// JSONB відхиляє U+0000: це значення проходить повз очищення текстових полів.
			data.StructuredData = &structureddata.Report{Version: "bad\x00version"}
		}
		results <- Result{Target: newAuditTarget(record, record.URL, cfg.TargetFingerprintKey), Data: data}
	}
	close(results)
	summary := saveResults(ctx, pool, results, cfg)
	if summary.Saved != 2 || summary.PersistenceFailures != 0 || summary.Failed != 1 || summary.Successful != 1 {
		t.Fatalf("summary = %+v", summary)
	}
	var code, status string
	if err := pool.QueryRow(ctx, `SELECT r.error_code,t.status FROM audit_results r JOIN audit_run_targets t USING(run_id,target_id) WHERE r.run_id=$1 AND r.target_id=$2`, cfg.RunID, records[0].ID).Scan(&code, &status); err != nil || code != errorCodeStorageRejected || status != auditTargetStatusFailed {
		t.Fatalf("code=%q status=%q err=%v", code, status, err)
	}
}

func TestThrottledSiteCrawlStopsAndResumes(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	previous := hostPauseBase
	hostPauseBase = time.Millisecond
	t.Cleanup(func() { hostPauseBase = previous })
	var limited atomic.Bool
	port := hostFixture(t, map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" || r.URL.Path == "/sitemap.xml" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/" && limited.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var links strings.Builder
		for i := range 12 {
			_, _ = fmt.Fprintf(&links, `<a href="/p%d">p</a>`, i)
		}
		htmlPage(w, "<title>Page</title>", "<h1>Page</h1>"+links.String())
	}})
	limited.Store(true)
	if code := runSiteFixture(t, ctx, pool, &cfg, "http://site.test:"+port+"/"); code != exitFatal {
		t.Fatalf("throttled crawl exit code %d", code)
	}
	progress, err := loadWebProgress(ctx, pool, cfg, cfg.RunID)
	if err != nil || progress.Run.Status != auditRunStatusFailed || !progress.Run.Resumable || progress.Notice == nil || progress.Notice.Kind != siteNoticeThrottled {
		t.Fatalf("run=%+v notice=%+v err=%v", progress.Run, progress.Notice, err)
	}
	if progress.Counts[auditTargetStatusPending] < 8 {
		t.Fatalf("unchecked pages were reported as failures: %+v", progress.Counts)
	}
	limited.Store(false)
	if err := createAuditRun(ctx, pool, &cfg); err != nil {
		t.Fatal(err)
	}
	executeCapturedAuditRun(ctx, pool, cfg, false)
	progress, err = loadWebProgress(ctx, pool, cfg, cfg.RunID)
	if err != nil || progress.Run.Status != auditRunStatusCompleted && progress.Run.Status != auditRunStatusCompletedWithErrors || progress.Notice != nil || progress.Counts[auditTargetStatusPending] != 0 {
		t.Fatalf("resumed run=%+v counts=%+v notice=%+v err=%v", progress.Run, progress.Counts, progress.Notice, err)
	}
}

func TestIssuesExportListsPrioritisedProblems(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	var port string
	port = hostFixture(t, map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
		base := "http://site.test:" + port
		meta := func(title, description, canonical string) string {
			return "<title>" + title + `</title><meta name="description" content="` + description + `"><meta name="viewport" content="width=device-width"><link rel="canonical" href="` + base + canonical + `">`
		}
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = io.WriteString(w, "User-agent: *\nDisallow: /private\n")
		case "/":
			htmlPage(w, meta("Home", "Home description", "/"), `<h1>Home</h1><a href="/a">a</a><a href="/b">b</a><a href="/missing">m</a><a href="/moved">r</a><a href="/hidden">h</a><a href="/empty">e</a><a href="/private/x">p</a><a href="/canonical">c</a>`)
		case "/a", "/b":
			htmlPage(w, meta("=Same title", "Description "+r.URL.Path, r.URL.Path), "<h1>"+r.URL.Path+"</h1>")
		case "/moved":
			http.Redirect(w, r, "/a", http.StatusMovedPermanently)
		case "/hidden":
			htmlPage(w, meta("Hidden", "Hidden description", "/hidden")+`<meta name="robots" content="noindex">`, "<h1>Hidden</h1>")
		case "/empty":
			htmlPage(w, "", `<p>text</p><img src="/x.png">`)
		case "/canonical":
			htmlPage(w, meta("Canonical", "Canonical description", "/missing"), "<h1>Canonical</h1>")
		default:
			http.NotFound(w, r)
		}
	}})
	if code := runSiteFixture(t, ctx, pool, &cfg, "http://site.test:"+port+"/"); code != exitSuccess {
		t.Fatalf("exit code %d", code)
	}
	app := siteApp(t, ctx, pool, cfg)
	response := extensionAPI(t, app, http.MethodGet, "/api/audits/"+cfg.RunID+"/export/issues-csv", nil)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Body.String(), "\ufeff") {
		t.Fatalf("csv: %d", response.Code)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(response.Body.String(), "\ufeff"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	details := map[string]string{}
	rank := map[string]int{"Критичний": 0, "Високий": 1, "Середній": 2, "Низький": 3}
	last := 0
	for _, row := range rows[1:] {
		u, _ := url.Parse(row[2])
		found[row[6]] = append(found[row[6]], u.Path)
		details[row[6]+u.Path] = row[4]
		if rank[row[0]] < last || row[5] == "" {
			t.Fatalf("rows are not ordered by priority or lack a recommendation: %v", row)
		}
		last = rank[row[0]]
	}
	for key, want := range map[string]string{
		"noindex": "/hidden", "title_missing": "/empty", "h1_missing": "/empty", "images_alt": "/empty",
		"title_duplicate": "/a,/b", "broken_links": "/missing", "redirect_links": "/moved", "robots_blocked": "/private/x", "canonical_broken": "/canonical",
	} {
		if got := strings.Join(found[key], ","); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if len(found["http_4xx"]) != 0 || !strings.Contains(details["broken_links/missing"], "Посилань зі сторінок: 1") || !strings.Contains(details["broken_links/missing"], "зі сторінки http://site.test") || !strings.Contains(details["redirect_links/moved"], "/a") || !strings.HasPrefix(details["title_duplicate/a"], "'=") {
		t.Errorf("evidence is missing or unsafe: %q / %q", details["broken_links/missing"], details["title_duplicate/a"])
	}
	response = extensionAPI(t, app, http.MethodGet, "/api/audits/"+cfg.RunID+"/export/issues-html", nil)
	page := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(page, "Немає title") || !strings.Contains(page, `id="broken_links"`) || strings.Contains(page, "ZgotmplZ") {
		t.Fatalf("html: %d", response.Code)
	}
	if name := response.Header().Get("Content-Disposition"); !strings.Contains(name, "filename=seo-issues-site.test-") {
		t.Fatalf("за назвою файлу не видно сайт: %s", name)
	}
}

func TestCompetitorAuditFollowsRedirectBetweenWWWAndApex(t *testing.T) {
	app, parent, cfg := visibilityReportFixture(t)
	cleanupStrategy(t, app)
	loopbackTestDNS(t)
	ctx := t.Context()
	app.manager = newAuditManager(ctx, app.pool, cfg)
	app.manager.publish = func(context.Context, *pgxpool.Pool, Config, bool) {}
	t.Cleanup(app.manager.shutdown)
	page := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" || r.URL.Path == "/sitemap.xml" {
			http.NotFound(w, r)
			return
		}
		htmlPage(w, "<title>Chargeback protection</title>", `<h1>Chargeback protection</h1><p>Chargeback protection for merchants</p><a href="/more">more</a>`)
	}
	var port string
	redirectTo := func(host string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+host+":"+port+r.URL.Path, http.StatusMovedPermanently)
		}
	}
	port = hostFixture(t, map[string]http.HandlerFunc{
		"first.test": redirectTo("www.first.test"), "www.first.test": page,
		"www.second.test": redirectTo("second.test"), "second.test": page,
	})
	input := competitorSetInput{ID: newWebRunID(), MaxPages: 5, Competitors: []competitorInput{{URL: "http://first.test:" + port + "/"}, {URL: "http://www.second.test:" + port + "/"}}}
	if err := app.storeCompetitorSet(ctx, parent.ID, input); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := app.manager.startCompetitor(ctx); err != nil {
			t.Fatal(err)
		}
		waitScheduled(t, app.manager)
		if ok, err := app.processCompetitorReport(ctx); err != nil || !ok {
			t.Fatalf("report: %v %v", ok, err)
		}
	}
	rows, err := app.pool.Query(ctx, `SELECT j.status,g.page_count FROM geo_competitor_jobs j JOIN geo_reports g ON g.id=j.report_id WHERE j.set_id=$1 ORDER BY j.ordinal`, input.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var status string
		var pages int
		if err = rows.Scan(&status, &pages); err != nil {
			t.Fatal(err)
		}
		if count++; status != "ready" || pages != 2 {
			t.Errorf("competitor %d: status=%s pages=%d", count, status, pages)
		}
	}
	if err = rows.Err(); err != nil || count != 2 {
		t.Fatalf("reports=%d err=%v", count, err)
	}
}
