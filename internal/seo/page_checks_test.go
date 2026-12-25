package seo

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func parseChecks(t *testing.T, body string) Data {
	t.Helper()
	response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(body))}
	data, err := ParsePageWithLinks(response, "https://example.com/dir/page", 1<<20, 1<<18)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPageChecksFindMarkupAltAndResources(t *testing.T) {
	data := parseChecks(t, `<html><head><title>Дім</title><link rel="stylesheet" href="/main.css"><link rel="icon" href="/icon.png"><script src="//cdn.example.net/app.js"></script></head><body vocab="http://schema.org/">
<ol itemscope itemtype="https://schema.org/BreadcrumbList"><li itemscope itemtype="http://schema.org/ListItem">x</li></ol>
<div typeof="schema:Product Offer">y</div><div itemtype="https://example.org/Custom">z</div>
<img src="a.png" alt=""><img src="a.png" alt="  "><img src="data:image/png;base64,AA" data-src="/lazy.jpg" alt="Опис"><img src="/b c.png"></body></html>`)
	checks := data.Checks
	if checks == nil || checks.ImagesEmptyAlt != 2 || data.ImagesMissingAlt != 1 {
		t.Fatalf("alt: %+v, без атрибута %d", checks, data.ImagesMissingAlt)
	}
	if !slices.Equal(checks.Microdata, []string{"BreadcrumbList", "ListItem"}) || !slices.Equal(checks.RDFa, []string{"Offer", "Product"}) {
		t.Fatalf("розмітка: microdata=%v rdfa=%v", checks.Microdata, checks.RDFa)
	}
	got := []string{}
	for _, r := range data.Resources {
		got = append(got, r.Kind+" "+r.URL)
	}
	want := []string{"style https://example.com/main.css", "script https://cdn.example.net/app.js", "image https://example.com/dir/a.png", "image https://example.com/lazy.jpg", "image https://example.com/b%20c.png"}
	if !slices.Equal(got, want) {
		t.Fatalf("ресурси:\n%v\nочікується:\n%v", got, want)
	}
	if data.TitleStatus != "Too Short" {
		t.Fatalf("title із трьох літер: %q", data.TitleStatus)
	}
}

func TestResourceCollectionIsBounded(t *testing.T) {
	var body strings.Builder
	for i := range MaxDiscoveredResources + 50 {
		fmt.Fprintf(&body, `<img src="/%d.png">`, i)
	}
	if got := len(parseChecks(t, body.String()).Resources); got != MaxDiscoveredResources {
		t.Fatal(got)
	}
}

func TestReadSecurityHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("Strict-Transport-Security", "max-age=1")
	h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "NoSniff")
	if got := *ReadSecurityHeaders(h); got != (SecurityHeaders{HSTS: true, CSP: true, NoSniff: true, Frame: true}) {
		t.Fatalf("%+v", got)
	}
	if got := *ReadSecurityHeaders(http.Header{}); got != (SecurityHeaders{}) {
		t.Fatalf("%+v", got)
	}
}

func TestAltImageListFitsTheResultRow(t *testing.T) {
	var body strings.Builder
	for i := range 400 {
		fmt.Fprintf(&body, `<img src="/%s/%d.jpg" alt=""><img src="/%s/%d.png">`, strings.Repeat("зображення", 25), i, strings.Repeat("x", 280), i)
	}
	checks := parseChecks(t, body.String()).Checks
	raw, err := json.Marshal(checks)
	if err != nil || len(raw) > 60<<10 || len(checks.EmptyAlt) == 0 || len(checks.MissingAlt) == 0 {
		t.Fatalf("size=%d empty=%d missing=%d %v", len(raw), len(checks.EmptyAlt), len(checks.MissingAlt), err)
	}
}
