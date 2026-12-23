package main

import (
	"strings"
	"testing"
)

func TestExcludePatterns(t *testing.T) {
	patterns, err := normalizeExcludePatterns([]string{" /RU/ ", "", "?", "/ru/", "/блог/"})
	if err != nil || strings.Join(patterns, " ") != "/ru/ ? /блог/" {
		t.Fatalf("patterns=%q error=%v", patterns, err)
	}
	for raw, want := range map[string]bool{
		"https://ru.example.com/":                        false,
		"https://example.com/ru/chay":                    true,
		"https://example.com/RU/chay":                    true,
		"https://example.com/product/tea":                false,
		"https://example.com/product/tea?page=2":         true,
		"https://example.com/%D0%B1%D0%BB%D0%BE%D0%B3/1": true,
		"https://example.com/rukola/":                    false,
	} {
		if got := excludedURL(raw, patterns); got != want {
			t.Errorf("%s: excluded=%v, want %v", raw, got, want)
		}
	}
	if excludedURL("https://example.com/ru/", nil) {
		t.Error("an address was excluded without patterns")
	}
	for _, invalid := range [][]string{{"/"}, {"https://example.com/ru/"}, {"a\nb"}, {strings.Repeat("a", maxExcludePatternLength+1)}, strings.Split(strings.Repeat("a,", 10)+"b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q,r,s,t,u,v", ",")} {
		if _, err := normalizeExcludePatterns(invalid); err == nil {
			t.Errorf("%q was accepted", invalid)
		}
	}
}
