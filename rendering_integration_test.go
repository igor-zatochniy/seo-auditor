//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
)

func TestRenderingPersistsBothStatesWithoutReplacingSEO(t *testing.T) {
	endpoint := os.Getenv("RENDER_TEST_BROWSER_URL")
	if endpoint == "" {
		t.Skip("RENDER_TEST_BROWSER_URL не налаштовано")
	}
	ctx, pool, cfg := webIntegration(t)
	cfg.RenderJavaScript = true
	cfg.RenderBrowserURL = endpoint
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>Response title</title><meta name="description" content="Response description"><link rel="canonical" href="/before"><meta name="robots" content="index"></head><body><p>Initial text.</p><script>
document.title='Rendered title';document.querySelector('meta[name=description]').content='Rendered description';document.querySelector('link[rel=canonical]').href='/after?token=do-not-store';document.querySelector('meta[name=robots]').content='noindex';document.head.insertAdjacentHTML('beforeend','<link rel="alternate" hreflang="uk" href="/uk">');const data=document.createElement('script');data.type='application/ld+json';data.textContent='{"@type":"Article"}';document.head.append(data);document.body.insertAdjacentHTML('beforeend','<h1>Rendered H1</h1><p>More useful page content appears now.</p><a href="/new">New link</a>');</script></body></html>`)
	}))
	defer fixture.Close()
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{fixture.URL + "/page"}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatalf("exit=%d", code)
	}
	var title, status string
	var comparison *seo.RenderComparison
	if err := pool.QueryRow(ctx, "SELECT title,scan_status,rendering FROM audit_results WHERE run_id=$1", cfg.RunID).Scan(&title, &status, &comparison); err != nil {
		t.Fatal(err)
	}
	if title != "Response title" || status != "completed" || comparison == nil || comparison.Status != "completed" || comparison.Rendered.Title != "Rendered title" || !comparison.Delta.JSONLDInjected || !comparison.Delta.H1OnlyAfterRendering || !comparison.Delta.Hreflang {
		t.Fatalf("incorrect states: title=%s comparison=%+v", title, comparison)
	}
	if strings.Contains(string(comparison.JSON()), "do-not-store") {
		t.Fatal("URL leaked into rendering JSON")
	}
	if comparison.Performance == nil || comparison.Performance.Status != "completed" || comparison.Performance.LCPMS == nil || comparison.Performance.CLS == nil {
		t.Fatalf("laboratory measurements lost: %+v", comparison.Performance)
	}
	run, err := loadWebRun(ctx, pool, cfg, cfg.RunID)
	if err != nil || !run.RenderJavaScript {
		t.Fatalf("run option lost: %v", err)
	}
	page, err := loadResultPage(ctx, pool, cfg.RunID, resultQuery{After: 0, Limit: 50, Filter: "javascript_changes"})
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("API failed: %v", err)
	}
	var report bytes.Buffer
	var rendering map[string]any
	if err := json.Unmarshal(comparison.JSON(), &rendering); err != nil {
		t.Fatal(err)
	}
	page.Rows[0]["rendering"] = rendering
	if err := renderFullReport(&report, run, emptyReportPlan(), webAnalytics{}, func(visit func(reportRecord) error) error { return visit(page.Rows[0]) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.String(), "Rendered title") || !strings.Contains(report.String(), "Response title") {
		t.Fatal("export lost rendering")
	}
	var csv bytes.Buffer
	if err := writeCSVReport(&csv, func(visit func(reportRecord) error) error { return visit(page.Rows[0]) }); err != nil || !strings.Contains(csv.String(), "Rendered title") {
		t.Fatalf("CSV missing comparison: %v", err)
	}
	// Відновлення використовує збережений режим навіть після зміни ENV.
	if _, err := pool.Exec(ctx, "UPDATE audit_runs SET status='failed' WHERE id=$1", cfg.RunID); err != nil {
		t.Fatal(err)
	}
	cfg.RenderJavaScript = false
	if err := createAuditRun(ctx, pool, &cfg); err != nil || !cfg.RenderJavaScript {
		t.Fatalf("resume lost mode: %v", err)
	}
}

func TestRenderingFailureKeepsResponseResult(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	cfg.RenderJavaScript = true
	cfg.RenderBrowserURL = "http://127.0.0.1:1"
	fixture := webFixture()
	defer fixture.Close()
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{fixture.URL + "/page"}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatalf("render failure broke SEO: %d", code)
	}
	var status, title, renderStatus string
	if err := pool.QueryRow(ctx, "SELECT scan_status,title,rendering->>'status' FROM audit_results WHERE run_id=$1", cfg.RunID).Scan(&status, &title, &renderStatus); err != nil || status != "completed" || title == "" || renderStatus != "failed" {
		t.Fatalf("lost raw result: %s %s %s %v", status, title, renderStatus, err)
	}
	var encoded []byte
	var saved seo.RenderComparison
	if err := pool.QueryRow(ctx, "SELECT rendering FROM audit_results WHERE run_id=$1", cfg.RunID).Scan(&encoded); err != nil || json.Unmarshal(encoded, &saved) != nil {
		t.Fatalf("invalid JSON: %s", encoded)
	}
	if saved.Performance == nil || saved.Performance.Status != "failed" || saved.Performance.Error != saved.Error {
		t.Fatalf("lab result without a browser: %+v", saved.Performance)
	}
	// Перелік перевірок має пояснити, чому JavaScript не виконано.
	run, err := loadWebRun(ctx, pool, cfg, cfg.RunID)
	if err != nil {
		t.Fatal(err)
	}
	report, err := loadIssuesReport(ctx, pool, run)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range report.Checks {
		if check.Key == "main_content_js" && (check.State != checkInsufficient || !strings.Contains(check.Detail, "на 0 із 1") || !strings.Contains(check.Detail, "Chromium недоступний")) {
			t.Fatalf("причину не показано: %+v", check)
		}
	}
}

// Скрипт шаблону для порівняння DOM завантажується один раз, а не з кожною сторінкою.
func TestRenderingAsksForSharedFilesOnce(t *testing.T) {
	endpoint := os.Getenv("RENDER_TEST_BROWSER_URL")
	if endpoint == "" {
		t.Skip("RENDER_TEST_BROWSER_URL не налаштовано")
	}
	ctx, pool, cfg := webIntegration(t)
	cfg.RenderJavaScript, cfg.RenderBrowserURL = true, endpoint
	var scripts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			http.NotFound(w, r)
		case "/app.js":
			scripts.Add(1)
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `document.querySelector("h1").textContent="після "+location.pathname`)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<title>x</title><h1>до</h1><script src="/app.js"></script>`)
		}
	}))
	defer server.Close()
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{server.URL + "/a", server.URL + "/b", server.URL + "/c"}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatalf("exit=%d", code)
	}
	var rendered int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_results WHERE run_id=$1 AND rendering->'rendered'->>'h1' LIKE 'після /_'`, cfg.RunID).Scan(&rendered); err != nil || rendered != 3 {
		t.Fatalf("скрипт виконано на %d із 3 сторінок, err=%v", rendered, err)
	}
	// Одне завантаження для порівняння і по одному для вимірювання швидкості.
	if got := scripts.Load(); got != 4 {
		t.Fatalf("запитів до скрипта: %d, очікується 4", got)
	}
}

// Коли аудит витримує паузи між файлами, другий прохід нічого не виміряє.
func TestRenderingSkipsSpeedWhenRequestsArePaced(t *testing.T) {
	endpoint := os.Getenv("RENDER_TEST_BROWSER_URL")
	if endpoint == "" {
		t.Skip("RENDER_TEST_BROWSER_URL не налаштовано")
	}
	ctx, pool, cfg := webIntegration(t)
	cfg.RenderJavaScript, cfg.RenderBrowserURL, cfg.RateLimitInterval = true, endpoint, 200*time.Millisecond
	var pages atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/page":
			pages.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<title>x</title><h1>x</h1>`+`<script src="/a.js"></script><script src="/b.js"></script><script src="/c.js"></script>`)
		case strings.HasSuffix(r.URL.Path, ".js"):
			w.Header().Set("Content-Type", "text/javascript")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{server.URL + "/page"}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatalf("exit=%d", code)
	}
	var status, speed, note string
	if err := pool.QueryRow(ctx, `SELECT rendering->>'status',rendering->'performance'->>'status',rendering->'performance'->'warnings'->>0 FROM audit_results WHERE run_id=$1`, cfg.RunID).Scan(&status, &speed, &note); err != nil {
		t.Fatal(err)
	}
	if status != "completed" || speed != "skipped" || !strings.Contains(note, "витримував паузи") || pages.Load() != 1 {
		t.Fatalf("DOM %s, швидкість %s (%s), запитів сторінки %d", status, speed, note, pages.Load())
	}
}

func TestRenderingConsoleBudgetKeepsResponseAndTerminalRun(t *testing.T) {
	endpoint := os.Getenv("RENDER_TEST_BROWSER_URL")
	if endpoint == "" {
		t.Skip("RENDER_TEST_BROWSER_URL не налаштовано")
	}
	ctx, pool, cfg := webIntegration(t, 2*time.Minute)
	cfg.RenderJavaScript = true
	cfg.RenderBrowserURL = endpoint
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>Freeze fixture</title></head><body><main>Visible content remains small.</main><script>const s='x'.repeat(64*1024*1024);for(let i=0;i<4;i++)console.log(s,i);</script></body></html>`)
	}))
	defer fixture.Close()
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{fixture.URL + "/page"}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatalf("CDP budget failure broke raw SEO: exit=%d", code)
	}
	var status, title, renderStatus, renderError string
	if err := pool.QueryRow(ctx, `SELECT scan_status,title,rendering->>'status',rendering->>'error' FROM audit_results WHERE run_id=$1`, cfg.RunID).Scan(&status, &title, &renderStatus, &renderError); err != nil {
		t.Fatal(err)
	}
	if status != "completed" || title != "Freeze fixture" || renderStatus != "failed" || !strings.Contains(renderError, "CDP") {
		t.Fatalf("lost raw result or controlled error: %s %s %s %s", status, title, renderStatus, renderError)
	}
	var terminal bool
	if err := pool.QueryRow(ctx, `SELECT status='completed' AND finished_at IS NOT NULL FROM audit_runs WHERE id=$1`, cfg.RunID).Scan(&terminal); err != nil || !terminal {
		t.Fatalf("run did not reach a terminal state: %v", err)
	}
	var incomplete int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_run_targets WHERE run_id=$1 AND status IN ('pending','running')`, cfg.RunID).Scan(&incomplete); err != nil || incomplete != 0 {
		t.Fatalf("CDP failure left incomplete targets: %d %v", incomplete, err)
	}
}

func TestRenderingDisabledOnExistingAudits(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	fixture := webFixture()
	defer fixture.Close()
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{fixture.URL + "/page"}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatalf("exit=%d", code)
	}
	page, err := loadResultPage(context.Background(), pool, cfg.RunID, resultQuery{After: 0, Limit: 1, Filter: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Rows[0]["rendering"] != nil || page.Rows[0]["rendering_status"] != "disabled" {
		t.Fatal("normal audit unexpectedly rendered")
	}
}
