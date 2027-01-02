package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactURLMasksSensitiveQueryValues(t *testing.T) {
	raw := "https://user:pass@example.com/reset?utm=1&token=secret&API_KEY=private&clientSecret=hidden&x-amz-security-token=aws&X-Amz-Signature=sig&X-Goog-Signature=goog&download_token_v2=download&temporarySignature=temp&mySecret=hidden&private_key=pk#access_token=fragment"
	got := redactURL(raw)
	want := "https://example.com/reset?utm=1&token=%5BREDACTED%5D&API_KEY=%5BREDACTED%5D&clientSecret=%5BREDACTED%5D&x-amz-security-token=%5BREDACTED%5D&X-Amz-Signature=%5BREDACTED%5D&X-Goog-Signature=%5BREDACTED%5D&download_token_v2=%5BREDACTED%5D&temporarySignature=%5BREDACTED%5D&mySecret=%5BREDACTED%5D&private_key=%5BREDACTED%5D"

	if got != want {
		t.Fatalf("redactURL() = %q, want %q", got, want)
	}
	for _, leaked := range []string{
		"token=secret",
		"API_KEY=private",
		"clientSecret=hidden",
		"private_key=pk",
		"x-amz-security-token=aws",
		"X-Amz-Signature=sig",
		"X-Goog-Signature=goog",
		"download_token_v2=download",
		"temporarySignature=temp",
		"mySecret=hidden",
		"access_token=fragment",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redactURL leaked sensitive data: %q", got)
		}
	}
}

func TestRedactURLKeepsOrdinaryParametersWorking(t *testing.T) {
	for _, raw := range []string{
		"https://www.shop.example/siatka?page=1",
		"https://www.shop.example/siatka?page=1&cell-size=0.600-1.200",
		"https://www.shop.example/a.webp?itok=ERttk7xJ",
		"https://example.com/f?color=%D1%81%D0%B8%D0%BD%D1%96%D0%B9&sort=price+asc&brand%5B%5D=12",
		"https://example.com/search?q=stainless-steel-garden-fence-net-0-25-mm",
		"https://example.com/p?id=550e8400-e29b-41d4-a716-446655440000",
		"https://example.com/p?flag&empty=",
		"https://example.com/r?u=https://example.org/some/long/path/without/secrets",
	} {
		if got := redactURL(raw); got != raw {
			t.Errorf("redactURL(%q) = %q", raw, got)
		}
		if got := redactURL(redactURL(raw)); got != raw {
			t.Errorf("redactURL не є ідемпотентною для %q: %q", raw, got)
		}
	}
}

func TestRedactURLMasksSecretsHiddenInValues(t *testing.T) {
	for name, raw := range map[string]string{
		"jwt":        "https://example.com/?data=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig",
		"email":      "https://example.com/unsubscribe?u=ivan%40example.com",
		"email key":  "https://example.com/?email=ivan",
		"hex":        "https://example.com/?h=9f86d081884c7d659a2feaa0c55ad015",
		"base62":     "https://example.com/?x=Ab3dEf6hIj9kLm2nOp5qRs8t",
		"bare token": "https://example.com/?9f86d081884c7d659a2feaa0c55ad015",
		"phpsessid":  "https://example.com/?PHPSESSID=abc123",
	} {
		got := redactURL(raw)
		if !strings.Contains(got, redactedQueryValue) {
			t.Errorf("%s: redactURL(%q) = %q", name, raw, got)
		}
		if again := redactURL(got); again != got {
			t.Errorf("%s: повторне маскування змінило %q на %q", name, got, again)
		}
	}
}

func TestRedactTextMasksURLsInsideErrorMessages(t *testing.T) {
	raw := `Get "https://example.com/api?token=secret&ok=1": dial tcp: timeout`
	got := redactText(raw)
	want := `Get "https://example.com/api?token=%5BREDACTED%5D&ok=1": dial tcp: timeout`

	if got != want {
		t.Fatalf("redactText() = %q, want %q", got, want)
	}
	if strings.Contains(got, "token=secret") {
		t.Fatalf("redactText leaked sensitive data: %q", got)
	}
}

func TestRedactTextKeepsAddressesWithoutSecrets(t *testing.T) {
	for raw, want := range map[string]string{
		"зі сторінки https://site.test/a («http://www.site.test»)": "зі сторінки https://site.test/a («http://www.site.test»)",
		"анкор «https://сайт.укр/чай?a=1», далі":                   "анкор «https://сайт.укр/чай?a=1», далі",
		"«https://site.test/?token=secret-value&a=1»":              "«https://site.test/?token=%5BREDACTED%5D&a=1»",
		"https://user:pass@site.test/ та https://site.test/#id=x":  "https://site.test/ та https://site.test/",
	} {
		if got := redactText(raw); got != want {
			t.Errorf("redactText(%q) = %q, очікується %q", raw, got, want)
		}
	}
}

func TestSanitizeSEODataForStorageRedactsURLFieldsAndTruncatesError(t *testing.T) {
	data := SEOData{
		URL:          "https://example.com/page?token=secret&view=full",
		RedirectURL:  "https://example.com/callback?code=oauth-code",
		CanonicalURL: "/canonical?signature=private-signature",
		OGImage:      "https://cdn.example.com/image.png?sig=image-signature",
		ErrorMessage: "failed " + strings.Repeat("x", maxStoredErrorLength+100) + " https://example.com/reset?password=secret",
	}

	got := sanitizeSEODataForStorage(data)
	for field, value := range map[string]string{
		"url":           got.URL,
		"redirect_url":  got.RedirectURL,
		"canonical_url": got.CanonicalURL,
		"og_image":      got.OGImage,
		"error_message": got.ErrorMessage,
	} {
		if strings.Contains(value, "token=secret") ||
			strings.Contains(value, "code=oauth-code") ||
			strings.Contains(value, "signature=private-signature") ||
			strings.Contains(value, "sig=image-signature") {
			t.Fatalf("%s leaked sensitive data: %q", field, value)
		}
	}

	if len(got.ErrorMessage) > maxStoredErrorLength+3 {
		t.Fatalf("error_message was not truncated: length=%d", len(got.ErrorMessage))
	}
}

func TestSanitizeSEODataForStorageBoundsDescriptions(t *testing.T) {
	data := SEOData{
		Description:   strings.Repeat("Д", storageDescriptionMaxRunes+100),
		OGDescription: strings.Repeat("G", storageDescriptionMaxRunes+100),
	}

	got := sanitizeSEODataForStorage(data)
	if length := utf8.RuneCountInString(got.Description); length != storageDescriptionMaxRunes {
		t.Fatalf("description length = %d, want %d", length, storageDescriptionMaxRunes)
	}
	if length := utf8.RuneCountInString(got.OGDescription); length != storageDescriptionMaxRunes {
		t.Fatalf("og_description length = %d, want %d", length, storageDescriptionMaxRunes)
	}
}
