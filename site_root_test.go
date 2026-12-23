package main

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"
)

func TestSameSiteOrigin(t *testing.T) {
	for _, test := range []struct {
		from, to string
		want     bool
	}{
		{"http://example.com/", "https://example.com/", true},
		{"http://example.com/", "https://www.example.com/uk/", true},
		{"https://www.example.com/", "https://example.com/", true},
		{"https://EXAMPLE.com:443/", "https://www.example.com/", true},
		{"http://example.com:8080/", "http://www.example.com:8080/", true},
		{"http://example.com:8080/", "http://example.com:9090/", false},
		{"https://example.com/", "https://shop.example.com/", false},
		{"https://example.com/", "https://example.org/", false},
		{"https://example.com/", "https://example.com.evil.test/", false},
		{"https://example.com/", "ftp://example.com/", false},
	} {
		from, _ := url.Parse(test.from)
		to, _ := url.Parse(test.to)
		if got := sameSiteOrigin(from, to); got != test.want {
			t.Errorf("%s -> %s = %t, want %t", test.from, test.to, got, test.want)
		}
	}
}

func TestEgressGuardWaitsForFirewall(t *testing.T) {
	inactive := errors.New("inactive")
	attempts := 0
	err := waitForEgressGuard(context.Background(), func(context.Context) error {
		if attempts++; attempts < 3 {
			return inactive
		}
		return nil
	}, time.Second, time.Millisecond)
	if err != nil || attempts != 3 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
	err = waitForEgressGuard(context.Background(), func(context.Context) error { return inactive }, 20*time.Millisecond, time.Millisecond)
	if !errors.Is(err, inactive) {
		t.Fatalf("missing firewall was accepted: %v", err)
	}
	// Без egress-guard власний loopback-порт доступний, тому запуск заборонено.
	if err := probeEgressGuard(context.Background()); err == nil {
		t.Fatal("probe reported a firewall that does not exist")
	}
}

func TestStorableTextRemovesValuesRejectedByPostgreSQL(t *testing.T) {
	for input, want := range map[string]string{"a\x00b": "a\uFFFDb", "caf\xe9": "caf\uFFFD", "звичайний": "звичайний"} {
		if got := storableText(input); got != want {
			t.Errorf("storableText(%q) = %q, want %q", input, got, want)
		}
	}
	data := sanitizeSEODataForStorage(SEOData{H1: "x\x00y", XRobotsTag: "caf\xe9", ErrorMessage: "bad\x00"})
	if data.H1 != "x\uFFFDy" || data.XRobotsTag != "caf\uFFFD" || data.ErrorMessage != "bad\uFFFD" {
		t.Fatalf("unsafe stored text: %+v", data)
	}
}
