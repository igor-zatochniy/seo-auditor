//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// parallelSite відповідає, лише коли відкриють усі сайти: так видно, що аудити справді йдуть разом.
func parallelSite(t *testing.T, address string, opened *atomic.Int32, all int32) string {
	t.Helper()
	listener, err := net.Listen("tcp", address+":0")
	if err != nil {
		t.Skipf("адреса %s недоступна: %v", address, err)
	}
	var first atomic.Bool
	site := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/page/") {
			http.NotFound(w, r)
			return
		}
		if first.CompareAndSwap(false, true) {
			opened.Add(1)
		}
		for start := time.Now(); opened.Load() < all && time.Since(start) < 8*time.Second; {
			time.Sleep(10 * time.Millisecond)
		}
		links := ""
		for i := range 12 {
			links += fmt.Sprintf(`<a href="/page/%d">%d</a>`, i, i)
		}
		htmlPage(w, "<title>"+address+r.URL.Path+"</title>", "<h1>Сторінка</h1>"+links)
	}))
	site.Listener.Close()
	site.Listener = listener
	site.Start()
	t.Cleanup(site.Close)
	return site.URL
}

func TestDifferentSitesAreAuditedTogether(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	app := deleteTestServer(ctx, pool, cfg)
	app.manager.publish = func(context.Context, *pgxpool.Pool, Config, bool) {}
	t.Cleanup(app.manager.shutdown)
	var opened atomic.Int32
	sites := []string{}
	for _, address := range []string{"127.0.0.1", "127.0.0.2", "127.0.0.3"} {
		sites = append(sites, parallelSite(t, address, &opened, 3))
	}
	options := func(address string) siteCrawlOptions {
		return siteCrawlOptions{RootURL: address, MaxPages: 50, MaxDepth: 3}
	}
	ids := []string{}
	for _, address := range sites {
		id, err := app.manager.start(ctx, nil, "", options(address))
		if err != nil {
			t.Fatalf("%s: %v", address, err)
		}
		ids = append(ids, id)
	}
	// Той самий сайт удруге, навіть списком адрес і через інший порт.
	for _, start := range []func() (string, error){
		func() (string, error) { return app.manager.start(ctx, nil, "", options(sites[0])) },
		func() (string, error) { return app.manager.start(ctx, []string{"http://127.0.0.2/about"}, "") },
	} {
		if _, err := start(); !errors.As(err, new(errSiteBusy)) {
			t.Fatalf("the same site twice: %v", err)
		}
	}
	if _, err := app.manager.startScheduled(ctx, ""); !errors.Is(err, errAuditBusy) {
		t.Fatalf("an automatic audit did not wait: %v", err)
	}
	waitManager(t, ctx, app.manager)
	if opened.Load() != 3 {
		t.Fatalf("%d sites were opened together", opened.Load())
	}
	for i, id := range ids {
		run, err := loadWebRun(ctx, pool, cfg, id)
		if err != nil || run.Status != auditRunStatusCompleted || run.Total != 13 {
			t.Fatalf("%s: run=%+v error=%v", sites[i], run, err)
		}
		var foreign int
		if err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_results WHERE run_id=$1 AND position($2 IN safe_url)=0`, id, strings.TrimPrefix(sites[i], "http://")).Scan(&foreign); err != nil || foreign != 0 {
			t.Fatalf("%d pages of another site in the audit of %s, error=%v", foreign, sites[i], err)
		}
	}
	// Коли сайт перевірено, його знову можна запускати.
	if _, err := app.manager.start(ctx, nil, "", options(sites[0])); err != nil {
		t.Fatal(err)
	}
	waitManager(t, ctx, app.manager)
}

func TestStoppingOneAuditKeepsTheOthers(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	app := deleteTestServer(ctx, pool, cfg)
	app.manager.execute = func(ctx context.Context, _ *pgxpool.Pool, _ Config, _ bool) int { <-ctx.Done(); return exitCanceled }
	t.Cleanup(app.manager.shutdown)
	ids := []string{}
	for _, address := range []string{"https://one.example/", "https://two.example/"} {
		id, err := app.manager.start(ctx, nil, "", siteCrawlOptions{RootURL: address, MaxPages: 10, MaxDepth: 1})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if !app.manager.cancelRun(ids[0]) {
		t.Fatal("the audit was not stopped")
	}
	for app.manager.cancelRun(ids[0]) {
		time.Sleep(5 * time.Millisecond)
	}
	ready := deleteTestCall(app, http.MethodGet, "/readyz")
	var state struct {
		Running bool `json:"audit_running"`
	}
	if err := json.Unmarshal(ready.Body.Bytes(), &state); err != nil || !state.Running {
		t.Fatalf("readyz = %s, error = %v", ready.Body, err)
	}
	// Продовжити можна, доки той самий сайт не перевіряє інший аудит.
	if _, err := pool.Exec(ctx, `UPDATE audit_runs SET status='failed',finished_at=CURRENT_TIMESTAMP WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	other, err := app.manager.start(ctx, []string{"https://www.one.example/page"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = app.manager.start(ctx, nil, ids[0]); !errors.As(err, new(errSiteBusy)) {
		t.Fatalf("resumed next to an audit of the same site: %v", err)
	}
	for app.manager.cancelRun(other) {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err = app.manager.start(ctx, nil, ids[0]); err != nil {
		t.Fatalf("resume: %v", err)
	}
}
