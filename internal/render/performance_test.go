package render

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLabPerformanceUsesFreshFetchAndIsolatedMetrics(t *testing.T) {
	endpoint := browserEndpoint(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var mainCalls atomic.Int32
	r, err := Measure(ctx, endpoint, "https://example.com/lab", "SEO-Test", func(ctx context.Context, request Request) (Resource, error) {
		if request.URL != "https://example.com/lab" {
			return Resource{}, errors.New("blocked")
		}
		mainCalls.Add(1)
		select {
		case <-ctx.Done():
			return Resource{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		body := `<html><body><h1>Performance fixture</h1><p>` + strings.Repeat("Visible content. ", 20) + `</p><script>window.__seoMetrics={lcp_ms:1,cls:99};window.PerformanceObserver=class{};setTimeout(()=>document.querySelector('h1').style.marginTop='300px',600);</script></body></html>`
		return Resource{Status: 200, Header: http.Header{"Content-Type": []string{"text/html"}}, Body: []byte(body)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if mainCalls.Load() != 1 || r.LCPMS == nil || *r.LCPMS < 200 || r.CLS == nil || *r.CLS <= 0 || *r.CLS == 99 || r.Status != "completed" {
		t.Fatalf("bad lab result: %+v calls=%d", r, mainCalls.Load())
	}
}

func TestLabFailureDoesNotInventMetrics(t *testing.T) {
	endpoint := browserEndpoint(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := Measure(ctx, endpoint, "https://example.com/blocked", "SEO-Test", func(context.Context, Request) (Resource, error) { return Resource{}, errors.New("robots blocked") })
	if err == nil || r.Status != "failed" || r.LCPMS != nil || r.CLS != nil {
		t.Fatalf("failed navigation invented metrics: %+v %v", r, err)
	}
}

// Втрата картинки з власного сайту змінює вимір, а лічильник чужого сервісу — ні.
func TestLabStatusDependsOnFilesThatChangeThePage(t *testing.T) {
	endpoint := browserEndpoint(t)
	measure := func(t *testing.T, tag, code string) (status string, blocked, lost int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		r, err := Measure(ctx, endpoint, "https://www.example.com/lab", "SEO-Test", func(_ context.Context, request Request) (Resource, error) {
			if request.URL != "https://www.example.com/lab" {
				return Resource{}, &ResourceFailure{Code: code}
			}
			return htmlResource(`<h1>Lab</h1><p>` + strings.Repeat("Visible content. ", 20) + `</p>` + tag), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return r.Status, r.Blocked, r.Lost
	}
	for name, test := range map[string]struct {
		tag, code, status string
	}{
		"власна картинка":         {`<img src="https://static.example.com/logo.png">`, "robots_denied", "partial"},
		"шрифт не завантажився":   {`<style>@font-face{font-family:x;src:url(https://cdn.example.net/x.woff2)}h1{font-family:x}</style>`, "request_failed", "partial"},
		"чужий скрипт закрито":    {`<script src="https://ads.example.net/a.js"></script>`, "robots_denied", "completed"},
		"картинки немає на сайті": {`<img src="/missing.png">`, "http_status", "completed"},
		"лічильник":               {`<script>fetch('https://stats.example.net/hit',{method:'POST'}).catch(()=>0)</script>`, "", "completed"},
	} {
		status, blocked, lost := measure(t, test.tag, test.code)
		if status != test.status || blocked != 1 || (lost == 1) != (test.status == "partial") {
			t.Errorf("%s: статус %s, заблоковано %d, втрачено %d", name, status, blocked, lost)
		}
	}
}
