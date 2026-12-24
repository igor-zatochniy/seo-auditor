//go:build integration

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestClosedVariantsAreSampledAndSkipped(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	var mu sync.Mutex
	var order []string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /\nSitemap: http://%s/sitemap.xml\n", r.Host)
			return
		case "/sitemap.xml":
			_, _ = fmt.Fprint(w, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
			for i := range 30 {
				_, _ = fmt.Fprintf(w, "<url><loc>http://%s/tea/%d</loc></url>", r.Host, i)
			}
			_, _ = fmt.Fprint(w, "</urlset>")
			return
		}
		if strings.Contains(r.URL.Path, "/seo-auditor-") {
			http.NotFound(w, r)
			return
		}
		if !comparesVersions(r) {
			mu.Lock()
			order = append(order, r.URL.RequestURI())
			mu.Unlock()
		}
		head := "<title>" + r.URL.RequestURI() + "</title>"
		if r.URL.Query().Has("sort") {
			head += `<meta name="robots" content="noindex, follow">`
		}
		body := `<h1>Tea</h1><a href="/cdn-cgi/l/email-protection">mail</a>`
		for i := range 5 {
			// sort закриває кожну сторінку від індексації, article — самостійні сторінки.
			body += fmt.Sprintf(`<a href="%s?sort=%d">sort</a>`, r.URL.Path, i)
			body += fmt.Sprintf(`<a href="/read?article=%d">article</a>`, i*7+len(r.URL.Path))
		}
		htmlPage(w, head, body)
	}))
	defer site.Close()

	crawl := func(skip bool) (string, []string) {
		order = nil
		app := deleteTestServer(ctx, pool, cfg)
		app.manager.publish = func(context.Context, *pgxpool.Pool, Config, bool) {}
		id, err := app.manager.start(ctx, nil, "", siteCrawlOptions{RootURL: site.URL, MaxPages: 1000, MaxDepth: 5, UseSitemaps: true, SkipVariants: skip})
		if err != nil {
			t.Fatal(err)
		}
		waitManager(t, ctx, app.manager)
		if run, err := loadWebRun(ctx, pool, cfg, id); err != nil || run.Status != auditRunStatusCompleted {
			t.Fatalf("run=%+v error=%v", run, err)
		}
		return id, order
	}
	count := func(paths []string, part string) (n int) {
		for _, path := range paths {
			if strings.Contains(path, part) {
				n++
			}
		}
		return n
	}

	_, all := crawl(false)
	id, limited := crawl(true)
	if got := count(all, "?sort="); got < 150 {
		t.Fatalf("baseline requested %d sorted pages", got)
	}
	if got := count(limited, "?sort="); got != variantSampleSize {
		t.Fatalf("requested %d closed variants, want a sample of %d", got, variantSampleSize)
	}
	// Самостійні сторінки з параметрами мають пройти всі.
	if got, want := count(limited, "?article="), count(all, "?article="); got != want || want == 0 {
		t.Fatalf("requested %d of %d independent pages", got, want)
	}
	if count(limited, "/cdn-cgi/") != 0 {
		t.Fatal("an edge service address was requested")
	}
	lastClean, firstVariant := 0, len(limited)
	for i, path := range limited {
		if strings.Contains(path, "?") {
			firstVariant = min(firstVariant, i)
		} else {
			lastClean = i
		}
	}
	if firstVariant < lastClean {
		t.Fatal("pages with parameters were crawled before the main pages")
	}
	coverage, err := loadReportCoverage(ctx, pool, id)
	if err != nil || coverage.SkippedVariants < 130 {
		t.Fatalf("coverage=%+v error=%v", coverage, err)
	}
	var queued int
	if err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_site_variants WHERE run_id=$1`, id).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued=%d error=%v", queued, err)
	}
	app := deleteTestServer(ctx, pool, cfg)
	w := deleteTestCall(app, http.MethodGet, "/api/audits/"+id+"/coverage")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "skipped_variant") {
		t.Fatalf("coverage: HTTP %d %s", w.Code, w.Body.String())
	}
}
