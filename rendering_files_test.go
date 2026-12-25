package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/render"
)

func TestRenderFilesKeepOnlySharedStaticFiles(t *testing.T) {
	ctx := withRenderFiles(t.Context(), nil)
	files := renderFilesFrom(ctx)
	file := func(status int, kind, caching string, size int) render.Resource {
		return render.Resource{Status: status, Header: http.Header{"Content-Type": {kind}, "Cache-Control": {caching}}, Body: make([]byte, size)}
	}
	get := func(address, origin string) render.Request {
		return render.Request{Method: http.MethodGet, URL: address, Header: http.Header{"Origin": {origin}}}
	}
	for address, test := range map[string]struct {
		file render.Resource
		kept bool
	}{
		"app.js":     {file(200, "text/javascript; charset=utf-8", "", 10), true},
		"old.js":     {file(200, "application/x-javascript", "max-age=60", 10), true},
		"style.css":  {file(200, "text/css", "", 10), true},
		"font.woff2": {file(200, "font/woff2", "", 10), true},
		"data.json":  {file(200, "application/json", "", 10), false},
		"user.js":    {file(200, "text/javascript", "private, no-store", 10), false},
		"moved.js":   {file(302, "text/javascript", "", 10), false},
		"huge.js":    {file(200, "text/javascript", "", maxRenderFilesBytes), false},
	} {
		if address == "huge.js" {
			files.add(get("first.css", ""), file(200, "text/css", "", 1))
		}
		files.add(get(address, ""), test.file)
		if _, kept := files.get(get(address, "")); kept != test.kept {
			t.Errorf("%s: збережено %v, очікується %v", address, kept, test.kept)
		}
	}
	if _, kept := files.get(get("app.js", "https://shop.test")); kept {
		t.Error("відповідь без дозволу CORS віддано запиту, якому він потрібен")
	}
	// Без аудиту в контексті сховища немає, і це не помилка.
	none := renderFilesFrom(t.Context())
	none.add(get("app.js", ""), file(200, "text/javascript", "", 1))
	if _, ok := none.get(get("app.js", "")); ok {
		t.Error("файл з’явився без сховища")
	}
}

// Сайт обмежив обхід сторінок, але файли однієї відкритої сторінки віддає вільно.
func TestBrowserFilesDoNotInheritPagePace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/page" {
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer server.Close()
	cfg := Config{RateLimitInterval: time.Second, MaxConcurrentPerHost: 4, AdaptiveConcurrency: true}
	policies := newHostPolicyManager(cfg.RateLimitInterval, cfg.MaxConcurrentPerHost, 16, time.Minute)
	policies.adaptive = true
	pages := retryRoundTripper{base: server.Client().Transport, policies: policies, policy: retryPolicy{attemptTimeout: time.Second}}
	load := func(client *http.Client, path string) time.Duration {
		ctx, wait := withPageFiles(t.Context())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return time.Duration(wait.total.Load())
	}
	load(&http.Client{Transport: &pages}, "/page")
	browser := newBrowserClient(cfg, pages)
	for range 5 {
		if waited := load(browser, "/app.js"); waited > 100*time.Millisecond {
			t.Fatalf("файл сторінки чекав %s через обмеження обходу", waited)
		}
	}
	if pages.policies != policies {
		t.Fatal("темп обходу сторінок підмінено")
	}
	// Сайт обмежив і файли: тоді паузи діють і для них.
	load(browser, "/page")
	if waited := load(browser, "/app.js"); waited < 500*time.Millisecond {
		t.Fatalf("після 429 файл не чекав: %s", waited)
	}
	cfg.AdaptiveConcurrency = false
	if careful := newBrowserClient(cfg, pages).Transport.(*retryRoundTripper); careful.policies != policies {
		t.Fatal("обережний режим має рахувати всі запити разом")
	}
}
