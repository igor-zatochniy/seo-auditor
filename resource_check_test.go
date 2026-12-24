package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
)

func TestClassifyResourceNeedsProofOfFailure(t *testing.T) {
	for _, tc := range []struct {
		kind        string
		internal    bool
		status      int
		contentType string
		want        string
	}{
		{seo.ResourceImage, true, 200, "image/png", resourceOK},
		{seo.ResourceImage, true, 200, "text/html; charset=utf-8", resourceBroken},
		{seo.ResourceExternal, false, 200, "text/html", resourceOK},
		{seo.ResourceExternal, false, 404, "", resourceBroken},
		{seo.ResourceExternal, false, 410, "", resourceBroken},
		{seo.ResourceExternal, false, 403, "", resourceUnverified},
		{seo.ResourceExternal, false, 999, "", resourceUnverified},
		{seo.ResourceExternal, false, 500, "", resourceUnverified},
		{seo.ResourceFile, true, 500, "", resourceBroken},
		{seo.ResourceFile, true, 503, "", resourceUnverified},
		{seo.ResourceFile, true, 403, "", resourceUnverified},
	} {
		response := &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.contentType}}, ContentLength: -1}
		if got := classifyResource(resourceTask{kind: tc.kind, internal: tc.internal}, response); got.state != tc.want {
			t.Errorf("%s internal=%v HTTP %d: %s, очікується %s", tc.kind, tc.internal, tc.status, got.state, tc.want)
		}
	}
}

func TestConnectionFailuresAreNotBrokenLinks(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
		state  string
	}{
		{&net.DNSError{IsNotFound: true}, "dns", resourceBroken},
		{&net.DNSError{IsTimeout: true}, "timeout", resourceUnverified},
		{fmt.Errorf("head: %w", context.DeadlineExceeded), "timeout", resourceUnverified},
		{&net.OpError{Op: "dial", Err: errors.New("refused")}, "connection", resourceUnverified},
		{errors.New("private or local network target is disabled"), "", resourceUnverified},
	} {
		if got := connectionFailureOutcome(tc.err); got.reason != tc.reason || got.state != tc.state {
			t.Errorf("%v: %+v", tc.err, got)
		}
	}
}

func TestSpreadExternalTasksAlternatesHostsAndSamplesShareLinks(t *testing.T) {
	var tasks []resourceTask
	for i := range 3 {
		tasks = append(tasks, resourceTask{url: fmt.Sprintf("https://a.example/%d", i)})
	}
	for i := range 5 {
		tasks = append(tasks, resourceTask{url: fmt.Sprintf("https://share.example/send?u=%d", i)})
	}
	spread, similar := spreadExternalTasks(tasks)
	if len(spread) != 6 || len(similar) != 2 {
		t.Fatalf("перевіряються %d, пропущено однотипних %d", len(spread), len(similar))
	}
	for i := range 3 {
		first, _ := url.Parse(spread[2*i].url)
		second, _ := url.Parse(spread[2*i+1].url)
		if first.Host == second.Host {
			t.Fatalf("сайти не чергуються: %v", spread)
		}
	}
}

func testResourceChecker(t *testing.T, site string) *resourceChecker {
	t.Helper()
	cfg := Config{Workers: 2, AllowPrivateTargets: true, RobotsTotalTimeout: time.Second}
	origin, err := url.Parse(site)
	if err != nil {
		t.Fatal(err)
	}
	manual := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	own := newHTTPTransport(cfg, time.Second)
	cfg.AllowPrivateTargets = false
	foreign := newHTTPTransport(cfg, time.Second)
	cfg.AllowPrivateTargets = true
	t.Cleanup(own.CloseIdleConnections)
	t.Cleanup(foreign.CloseIdleConnections)
	return &resourceChecker{
		cfg: cfg, site: site, origin: origin, robots: newRobotsPolicyCache(time.Minute, 10), failures: map[string]*externalHostFailure{},
		internalClient: &http.Client{Transport: own, CheckRedirect: manual}, internalRobots: newRobotsHTTPClient(own),
		externalClient: &http.Client{Transport: foreign, CheckRedirect: manual}, externalRobots: newRobotsHTTPClient(foreign),
	}
}

// Чужа сторінка не повинна змусити аудитор звернутися до внутрішньої мережі.
func TestResourceCheckNeverReachesPrivateNetwork(t *testing.T) {
	var hits atomic.Int32
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer private.Close()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, private.URL+"/admin", http.StatusFound)
	}))
	defer site.Close()
	checker := testResourceChecker(t, site.URL)
	for _, task := range []resourceTask{
		{kind: seo.ResourceExternal, url: private.URL + "/admin"},
		{kind: seo.ResourceImage, internal: true, url: site.URL + "/logo.png"},
	} {
		outcome, ok := checker.check(t.Context(), task)
		if !ok || outcome.state != resourceUnverified {
			t.Errorf("%s: %+v", task.url, outcome)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("внутрішня адреса отримала запитів: %d", hits.Load())
	}
}

func TestDeadExternalHostIsNotAskedForEveryLink(t *testing.T) {
	checker := testResourceChecker(t, "http://site.test")
	checker.failures["dead.example"] = &externalHostFailure{count: maxExternalHostFailures, outcome: resourceOutcome{state: resourceBroken, reason: "dns"}}
	outcome, ok := checker.check(t.Context(), resourceTask{kind: seo.ResourceExternal, url: "https://dead.example/page"})
	if !ok || outcome.state != resourceBroken || outcome.reason != "dns" {
		t.Fatalf("%+v %v", outcome, ok)
	}
}

type offlineTransport struct {
	base    http.RoundTripper
	offline *atomic.Bool
}

func (t offlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.offline.Load() {
		return nil, &net.DNSError{Err: "no such host", Name: r.URL.Hostname(), IsNotFound: true}
	}
	return t.base.RoundTrip(r)
}

func TestResourceCheckWaitsForOwnInternet(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".txt") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
	}))
	defer site.Close()
	checker := testResourceChecker(t, site.URL)
	offline := &atomic.Bool{}
	offline.Store(true)
	transport := offlineTransport{base: http.DefaultTransport, offline: offline}
	checker.internalClient.Transport, checker.internalRobots = transport, newRobotsHTTPClient(transport)
	checker.reach = newHostReachability(t.Context(), transport)
	time.AfterFunc(300*time.Millisecond, func() { offline.Store(false) })
	outcome, ok := checker.check(t.Context(), resourceTask{kind: seo.ResourceImage, internal: true, url: site.URL + "/logo.png"})
	if !ok || outcome.state != resourceOK {
		t.Fatalf("після обриву зв'язку ресурс названо битим: %+v %v", outcome, ok)
	}
}
