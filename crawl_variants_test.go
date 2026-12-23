package main

import "testing"

func TestVariantSignature(t *testing.T) {
	site := &siteCrawl{SkipVariants: true, SitemapState: "done"}
	for raw, want := range map[string]string{
		"https://shop.example/tea":                              "",
		"https://shop.example/tea?sort=price":                   "sort",
		"https://shop.example/tea?SORT=name&page=2":             "page&sort",
		"https://shop.example/tea?page=2":                       "page",
		"https://shop.example/tea?filter[0]=red&filter[1]=blue": "filter[]",
		"https://shop.example/tea?%D1%87%D0%B0%D0%B9=1":         "",
	} {
		if got := variantSignature(site, raw); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
	site.SitemapState = "partial"
	if variantSignature(site, "https://shop.example/tea?page=2") != "" {
		t.Error("pagination was postponed without a complete sitemap")
	}
	site.SkipVariants = false
	if variantSignature(site, "https://shop.example/tea?sort=price") != "" {
		t.Error("variants were postponed although the option is off")
	}
	if !isEdgeServiceURL("https://shop.example/cdn-cgi/l/email-protection") || isEdgeServiceURL("https://shop.example/blog/cdn-cgi/") {
		t.Error("edge service addresses are not recognized")
	}
}
