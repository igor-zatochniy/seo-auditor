package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor/internal/international"
)

func TestSitemapHreflangNamespaceAndOrder(t *testing.T) {
	x := `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:x="http://www.w3.org/1999/xhtml"><url><x:link rel="alternate" hreflang="en" href="https://example.com/en"/><loc>https://example.com/en</loc><x:link rel="alternate" hreflang="uk" href="https://example.com/uk"/><link rel="alternate" hreflang="pl" href="https://example.com/pl"/></url></urlset>`
	e := map[string]*international.Evidence{}
	urls, index, limited, err := parseSitemap(context.Background(), strings.NewReader(x), 10, e)
	if err != nil || index || limited || len(urls) != 1 || len(e[urls[0]].Links) != 2 {
		t.Fatalf("err=%v e=%+v", err, e)
	}
}

func TestInternationalSecretsRemainDistinct(t *testing.T) {
	cfg := Config{TargetFingerprintKey: []byte("test-only-key")}
	e := &international.Evidence{Complete: true, Links: []international.Alternate{
		{Language: "en", URL: "https://example.com/?X-Amz-Signature=secret-alpha", Absolute: true, ValidURL: true},
		{Language: "es", URL: "https://example.com/?X-Amz-Signature=secret-beta", Absolute: true, ValidURL: true},
	}}
	v := secureInternationalEvidence(e, "https://example.com/?token=private-canonical", AuditTarget{}, cfg)
	b, _ := json.Marshal(v)
	for _, secret := range []string{"secret-alpha", "secret-beta", "private-canonical"} {
		if strings.Contains(string(b), secret) {
			t.Fatal("secret persisted")
		}
	}
	if v.Links[0].Fingerprint == v.Links[1].Fingerprint || v.Links[0].URL != v.Links[1].URL {
		t.Fatalf("redaction/identity mismatch: %+v", v)
	}
	if !strings.Contains(e.Links[0].URL, "secret-alpha") {
		t.Fatal("input evidence mutated")
	}
}

func TestInternationalEmptyLinksSerializeAsArray(t *testing.T) {
	v := secureInternationalEvidence(&international.Evidence{Complete: true}, "", AuditTarget{}, Config{})
	b, err := json.Marshal(v)
	if err != nil || !strings.Contains(string(b), `"links":[]`) {
		t.Fatalf("empty links must be a JSON array: %s, %v", b, err)
	}
}

// https://site і https://site/ — одна адреса, а не втрачене самопосилання.
func TestHreflangHomepageMatchesWithAndWithoutSlash(t *testing.T) {
	cfg := Config{TargetFingerprintKey: []byte("test-only-key")}
	for _, own := range []string{"https://example.com/", "https://example.com"} {
		page := newAuditTarget(targetURLRecord{ID: 1}, own, cfg.TargetFingerprintKey)
		evidence := &international.Evidence{Complete: true, Links: []international.Alternate{
			{Language: "uk", URL: "https://example.com", Absolute: true, ValidURL: true},
			{Language: "x-default", URL: "https://EXAMPLE.com:443/", Absolute: true, ValidURL: true},
			{Language: "ru", URL: "https://example.com/ru", Absolute: true, ValidURL: true},
		}}
		v := secureInternationalEvidence(evidence, "https://example.com", page, cfg)
		self := hex.EncodeToString(page.Fingerprint)
		if v.Links[0].Fingerprint != self || v.Links[1].Fingerprint != self || v.CanonicalFingerprint != self || v.Links[2].Fingerprint == self {
			t.Errorf("%s: %+v", own, v)
		}
	}
}

// На demo.example чеська версія не вказала себе у наборі: видно було п'ять однакових рядків, а причину — ні.
func TestHreflangEvidenceStartsWithTheCause(t *testing.T) {
	var issues []international.Issue
	for _, language := range []string{"ru", "de", "pl", "uz"} {
		for range 2 { // HTML і sitemap
			issues = append(issues, international.Issue{Severity: "error", Message: "Немає посилання назад.", Language: language, URL: "https://site.test/" + language})
		}
	}
	issues = append(issues,
		international.Issue{Severity: "error", Message: "Не HTTP 200.", Language: "es", URL: "https://site.test/es"},
		international.Issue{Severity: "error", Message: "Немає самої сторінки."},
		international.Issue{Severity: "review", Message: "Розгляньте x-default."})
	want := "Немає самої сторінки.\nНемає посилання назад. Мови: ru, de, pl, uz. Наприклад, ru: https://site.test/ru\nНе HTTP 200. es: https://site.test/es"
	if got := hreflangEvidence(issues); got != want {
		t.Fatalf("деталі hreflang:\n%s\nочікується:\n%s", got, want)
	}
	if got := hreflangEvidence(issues[len(issues)-1:]); got != "" {
		t.Fatalf("порада не є помилкою: %q", got)
	}
	issues = nil
	for i := range 20 {
		issues = append(issues, international.Issue{Severity: "error", Message: "Немає посилання назад.", Language: "l" + strconv.Itoa(i), URL: "https://site.test/"},
			international.Issue{Severity: "error", Message: "Помилка " + strconv.Itoa(i)})
	}
	if got := hreflangEvidence(issues); strings.Count(got, "\n") != 5 || !strings.HasSuffix(got, "Ще помилок: 16") {
		t.Fatalf("межа рядків: %q", got)
	}
	if got := hreflangEvidence(slices.DeleteFunc(issues, func(i international.Issue) bool { return i.Language == "" })); !strings.Contains(got, "l11 та ще 8.") {
		t.Fatalf("межа мов: %q", got)
	}
}
