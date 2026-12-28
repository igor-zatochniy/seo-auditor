package main

import (
	"context"
	"errors"
	"testing"
	"time"

	appconfig "github.com/igor-zatochniy/seo-auditor/internal/config"
)

func TestAuditHostsMatchTheSameSite(t *testing.T) {
	hosts := auditHosts("https://www.Example.com/a", "http://example.com:8080/", "https://shop.example.com/", "::bad")
	if len(hosts) != 2 || !hosts["example.com"] || !hosts["shop.example.com"] {
		t.Fatalf("hosts = %v", hosts)
	}
	m := newAuditManager(t.Context(), nil, Config{})
	m.active["run"] = &activeAudit{hosts: hosts}
	if err := m.checkLocked(auditHosts("https://other.example/", "https://www.example.com/")); err != (errSiteBusy{"example.com"}) {
		t.Fatalf("the same site twice: %v", err)
	}
	if err := m.checkLocked(auditHosts("https://other.example/")); err != nil {
		t.Fatalf("another site: %v", err)
	}
	if err := m.checkIdleLocked(); !errors.Is(err, errAuditBusy) {
		t.Fatalf("an automatic audit interrupted a manual one: %v", err)
	}
}

func TestAuditsShareMemoryForPages(t *testing.T) {
	cfg := Config{Workers: 2, MaxHTMLBodyBytes: 8 << 20, MaxHTMLTokenBytes: 5 << 20, CrawlSpeed: appconfig.CrawlSpeedMax}
	for limit, want := range map[int64]int{1 << 30: 16, 2 << 30: 33, 8 << 30: maxSharedPages} {
		if got := sharedPages(limit, cfg); got != want {
			t.Errorf("sharedPages(%d MiB) = %d, want %d", limit>>20, got, want)
		}
	}

	capacity := &auditCapacity{pages: make(chan struct{}, 1), browser: make(chan struct{}, 1)}
	ctx := withAuditCapacity(t.Context(), capacity)
	release, err := takeSharedPage(withSharedPage(ctx))
	if err != nil {
		t.Fatal(err)
	}
	// Картинки не чекають, доки звільниться місце для сторінки.
	if _, err = takeSharedPage(ctx); err != nil {
		t.Fatal(err)
	}
	impatient, cancel := context.WithTimeout(withSharedPage(ctx), 20*time.Millisecond)
	defer cancel()
	if _, err = takeSharedPage(impatient); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a page did not wait for memory: %v", err)
	}
	release()
	release()
	if _, err = takeSharedPage(withSharedPage(ctx)); err != nil || len(capacity.pages) != 1 {
		t.Fatalf("places = %d, error = %v", len(capacity.pages), err)
	}
}

func TestStoppedAuditLeavesTheBrowserQueue(t *testing.T) {
	ctx := withAuditCapacity(t.Context(), &auditCapacity{browser: make(chan struct{}, 1)})
	release, err := takeBrowser(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	lifecycle, stop := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, stop)
	if _, err = takeBrowser(withPolitenessInterrupt(ctx, lifecycle)); !errors.Is(err, errPolitenessInterrupted) {
		t.Fatalf("stopped audit waits for the browser: %v", err)
	}
}
