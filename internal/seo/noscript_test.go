package seo

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func parseNoscriptFixture(t *testing.T, body string) Data {
	t.Helper()
	data, err := ParsePageWithLinks(&http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, "https://example.com/page", 1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestNoscriptInHeadKeepsFollowingMetadata(t *testing.T) {
	const metadata = `<title>Page title</title><meta name="description" content="Page description"><link rel="canonical" href="https://example.com/page">
<link rel="alternate" hreflang="uk" href="https://example.com/uk"><meta name="viewport" content="width=device-width"><meta property="og:title" content="OG title">`
	for name, noscript := range map[string]string{
		"style":      `<noscript><style>.lazy{display:none}</style></noscript>`,
		"stylesheet": `<noscript><link rel="stylesheet" href="/a.css"></noscript>`,
		"pixel":      `<noscript><img height="1" width="1" src="https://tracker.example/tr?id=1"/></noscript>`,
	} {
		t.Run(name, func(t *testing.T) {
			data := parseNoscriptFixture(t, `<!doctype html><html><head>`+noscript+metadata+`</head><body><h1>Heading</h1><p>one two</p></body></html>`)
			if data.Title != "Page title" || data.Description != "Page description" || data.CanonicalURL != "https://example.com/page" || !data.IsSelfCanonical || !data.HasViewport || data.OGTitle != "OG title" {
				t.Fatalf("metadata after noscript was lost: %+v", data)
			}
			if data.International == nil || len(data.International.Links) != 1 {
				t.Fatalf("hreflang after noscript was lost: %+v", data.International)
			}
			if data.WordCount != 3 {
				t.Fatalf("words = %d, want 3", data.WordCount)
			}
		})
	}
}

func TestNoscriptMarkupIsNotPageContent(t *testing.T) {
	data := parseNoscriptFixture(t, `<html><head><title>T</title></head><body><main><h1>Heading</h1><p>one two</p>
<noscript><iframe src="https://tracker.example/ns.html?id=1" height="0" width="0"></iframe></noscript><p>three</p></main></body></html>`)
	if data.WordCount != 4 || data.GEO == nil || strings.Contains(data.GEO.Excerpt, "iframe") {
		t.Fatalf("noscript markup leaked into content: words=%d excerpt=%q", data.WordCount, data.GEO.Excerpt)
	}
}
