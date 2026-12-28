//go:build integration

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appconfig "github.com/igor-zatochniy/seo-auditor/internal/config"
	"github.com/jackc/pgx/v5/pgxpool"
)

const deleteTestToken = "delete-test-token-delete-test-token-01"

func deleteTestServer(ctx context.Context, pool *pgxpool.Pool, cfg Config) *webServer {
	return &webServer{pool: pool, cfg: cfg, web: appconfig.WebConfig{AccessToken: deleteTestToken, MaxURLs: 100},
		manager: newAuditManager(ctx, pool, cfg), queries: make(chan struct{}, 3), submissions: make(chan struct{}, 1)}
}

func deleteTestCall(s *webServer, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, nil)
	r.Header.Set("Authorization", "Bearer "+deleteTestToken)
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	r.Header.Set("X-SEO-Auditor-Request", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}

func deleteTestRun(t *testing.T, ctx context.Context, pool *pgxpool.Pool, cfg Config, status string) string {
	t.Helper()
	cfg.RunID = newWebRunID()
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{"https://example.com/", "https://example.com/page"}); err != nil {
		t.Fatal(err)
	}
	if status == auditRunStatusRunning {
		return cfg.RunID
	}
	if _, err := pool.Exec(ctx, `UPDATE audit_runs SET status=$2,finished_at=CURRENT_TIMESTAMP WHERE id=$1`, cfg.RunID, status); err != nil {
		t.Fatal(err)
	}
	return cfg.RunID
}

func deleteTestExists(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM audit_runs WHERE id=$1)`, id).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func deleteTestReport(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID string) string {
	t.Helper()
	id := newWebRunID()
	if _, err := pool.Exec(ctx, `INSERT INTO geo_reports(id,source_run_id,request_hash,domain,model,query_count,page_count,matched_count,ambiguous_count)
	 VALUES($1,$2,decode(repeat('00',32),'hex'),'example.com','fixture',1,1,0,0)`, id, runID); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDeleteAuditRemovesOnlyItsOwnData(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	s := deleteTestServer(ctx, pool, cfg)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" || strings.Contains(r.URL.Path, "sitemap") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Page</title></head><body><a href="/">home</a><a href="/second">second</a></body></html>`))
	}))
	defer site.Close()
	crawl := func() string {
		run := cfg
		run.RunID = newWebRunID()
		if err := createSiteAuditRun(ctx, pool, &run, siteCrawlOptions{RootURL: site.URL + "/", MaxPages: 5, MaxDepth: 2}); err != nil {
			t.Fatal(err)
		}
		if code := executeCapturedAuditRun(ctx, pool, run, false); code != exitSuccess {
			t.Fatal("crawl exit code", code)
		}
		return run.RunID
	}
	removed, kept := crawl(), crawl()
	report := deleteTestReport(t, ctx, pool, removed)
	if _, err := pool.Exec(ctx, `UPDATE audit_results SET reused_from_run_id=$1 WHERE run_id=$2`, removed, kept); err != nil {
		t.Fatal(err)
	}

	preview := deleteTestCall(s, "GET", "/api/audits/"+removed+"/deletion")
	if preview.Code != 200 || !strings.Contains(preview.Body.String(), `"allowed":true`) || !strings.Contains(preview.Body.String(), `"geo_reports":1`) {
		t.Fatal(preview.Code, preview.Body)
	}
	if !deleteTestExists(t, ctx, pool, removed) {
		t.Fatal("preview deleted the audit")
	}

	t.Chdir(t.TempDir())
	if err := os.MkdirAll(reportsDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"seo-audit-2026-12-23_10-00-00-" + removed[:8] + ".html": removed,
		"seo-audit-2026-12-23_11-00-00-" + kept[:8] + ".html":    kept,
		// Однаковий початок ID ще не доводить належність файлу.
		"seo-audit-2026-12-23_12-00-00-" + removed[:8] + ".html": kept,
		latestReportFilename: removed,
	}
	for name, id := range files {
		if err := os.WriteFile(filepath.Join(reportsDirectory, name), []byte("<title>SEO Auditor - звіт "+id+"</title>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if w := deleteTestCall(s, "DELETE", "/api/audits/"+removed); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	for _, scope := range []struct{ table, column, id string }{
		{"audit_runs", "id", removed}, {"audit_run_targets", "run_id", removed}, {"audit_results", "run_id", removed},
		{"audit_site_crawls", "run_id", removed}, {"audit_site_nodes", "run_id", removed}, {"audit_site_edges", "run_id", removed},
		{"audit_crawl_inventory", "run_id", removed}, {"geo_reports", "id", report},
	} {
		var count int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+scope.table+` WHERE `+scope.column+`=$1`, scope.id).Scan(&count); err != nil || count != 0 {
			t.Fatal("dependent rows survived", scope.table, count, err)
		}
	}
	var results, edges, reused int
	if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM audit_results WHERE run_id=$1),(SELECT COUNT(*) FROM audit_site_edges WHERE run_id=$1),
	 (SELECT COUNT(*) FROM audit_results WHERE run_id=$1 AND reused_from_run_id IS NOT NULL)`, kept).Scan(&results, &edges, &reused); err != nil || results != 2 || edges == 0 || reused != 0 {
		t.Fatal("unrelated audit changed", results, edges, reused, err)
	}
	for name, id := range files {
		_, err := os.Stat(filepath.Join(reportsDirectory, name))
		if gone := errors.Is(err, os.ErrNotExist); gone != (id == removed) {
			t.Fatal("report file", name, "removed:", gone)
		}
	}
	for _, method := range []string{"DELETE", "GET"} {
		path := "/api/audits/" + removed
		if w := deleteTestCall(s, method, path); w.Code != 404 {
			t.Fatal(method, w.Code, w.Body)
		}
	}
}

func TestDeleteAuditStates(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	s := deleteTestServer(ctx, pool, cfg)
	for _, status := range []string{"completed", "completed_with_errors", "canceled", "failed", "abandoned"} {
		id := deleteTestRun(t, ctx, pool, cfg, status)
		if w := deleteTestCall(s, "DELETE", "/api/audits/"+strings.ToUpper(id)); w.Code != 200 || deleteTestExists(t, ctx, pool, id) {
			t.Fatal(status, w.Code, w.Body)
		}
	}

	running := deleteTestRun(t, ctx, pool, cfg, auditRunStatusRunning)
	if w := deleteTestCall(s, "DELETE", "/api/audits/"+running); w.Code != 409 || !strings.Contains(w.Body.String(), "audit_active") {
		t.Fatal(w.Code, w.Body)
	}
	if w := deleteTestCall(s, "GET", "/api/audits/"+running+"/deletion"); !strings.Contains(w.Body.String(), `"allowed":false`) {
		t.Fatal(w.Body)
	}
	// Процес зник, heartbeat застарів: такий запуск уже не виконується.
	if _, err := pool.Exec(ctx, `UPDATE audit_runs SET heartbeat_at=CURRENT_TIMESTAMP-INTERVAL '1 day' WHERE id=$1`, running); err != nil {
		t.Fatal(err)
	}
	if w := deleteTestCall(s, "DELETE", "/api/audits/"+running); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}

	// Скасований аудит ще дописує результати в цьому процесі.
	finishing := deleteTestRun(t, ctx, pool, cfg, "canceled")
	s.manager.active[finishing] = &activeAudit{}
	if w := deleteTestCall(s, "DELETE", "/api/audits/"+finishing); w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
	delete(s.manager.active, finishing)

	resumable := deleteTestRun(t, ctx, pool, cfg, "failed")
	s.manager.deleting = map[string]bool{resumable: true}
	if _, err := s.manager.start(ctx, nil, resumable); !errors.Is(err, errAuditBusy) {
		t.Fatal("resume during deletion", err)
	}
	if w := deleteTestCall(s, "DELETE", "/api/audits/"+resumable); w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}

	if w := deleteTestCall(s, "DELETE", "/api/audits/not-a-uuid"); w.Code != 400 {
		t.Fatal(w.Code, w.Body)
	}
	r := httptest.NewRequest("DELETE", "http://127.0.0.1:8080/api/audits/"+finishing, nil)
	r.Header.Set("Authorization", "Bearer "+deleteTestToken)
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	if w.Code != 403 || !deleteTestExists(t, ctx, pool, finishing) {
		t.Fatal("cross-origin deletion", w.Code)
	}
}

func TestDeleteAuditProtectsMonitoringAndCompetitors(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	s := deleteTestServer(ctx, pool, cfg)
	_, schedule := integrationSchedule(t, ctx, pool, cfg, "https://example.com/")
	points := make([]string, 0, 4)
	for i := 0; i < 4; i++ {
		id := deleteTestRun(t, ctx, pool, cfg, "completed")
		status := "compared"
		if i == 3 {
			status = "pending"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO audit_schedule_runs(run_id,schedule_id,scheduled_at,key_check,comparison_status)
		 VALUES($1,$2,CURRENT_TIMESTAMP-($3::INT*INTERVAL '1 day'),decode(repeat('00',32),'hex'),$4)`, id, schedule, 10-i, status); err != nil {
			t.Fatal(err)
		}
		points = append(points, id)
	}
	expect := func(id string, code int, reason string) {
		t.Helper()
		if w := deleteTestCall(s, "DELETE", "/api/audits/"+id); w.Code != code || !strings.Contains(w.Body.String(), reason) {
			t.Fatal(w.Code, w.Body)
		}
	}
	expect(points[3], 409, "audit_in_use")
	expect(points[2], 409, "audit_monitored")
	expect(points[1], 409, "audit_monitored")
	expect(points[0], 200, "deleted")

	source, competitor := deleteTestRun(t, ctx, pool, cfg, "completed"), deleteTestRun(t, ctx, pool, cfg, "completed")
	report, set := deleteTestReport(t, ctx, pool, source), newWebRunID()
	if _, err := pool.Exec(ctx, `INSERT INTO geo_competitor_sets(id,report_id,request_hash,max_pages,fresh_hours) VALUES($1,$2,decode(repeat('00',32),'hex'),1,24)`, set, report); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO geo_competitor_jobs(set_id,ordinal,requested_url,domain,site_mode,run_id,report_id,status)
	 VALUES($1,1,'https://competitor.example/','competitor.example',false,$2,$3,'scanning')`, set, competitor, newWebRunID()); err != nil {
		t.Fatal(err)
	}
	expect(source, 409, "audit_in_use")
	if _, err := pool.Exec(ctx, `UPDATE geo_competitor_jobs SET status='ready' WHERE set_id=$1`, set); err != nil {
		t.Fatal(err)
	}
	expect(competitor, 409, "audit_competitor")
	expect(source, 200, "deleted")
	expect(competitor, 200, "deleted")
}
