package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
)

func externalTasks(host string, count int) (tasks []resourceTask) {
	for i := range count {
		address := fmt.Sprintf("https://%s/%d", host, i)
		tasks = append(tasks, resourceTask{fingerprint: []byte(address), kind: seo.ResourceExternal, url: address})
	}
	return tasks
}

func TestExternalQueueAlternatesHostsAndSamplesShareLinks(t *testing.T) {
	q := newExternalQueue()
	q.release()
	q.add(externalTasks("a.example", 3))
	var share []resourceTask
	for i := range 5 {
		share = append(share, resourceTask{url: fmt.Sprintf("https://share.example/send?u=%d", i)})
	}
	q.add(share)
	q.close()
	var similar int
	var order []string
	for {
		task, host, ok := q.next(t.Context())
		if !ok {
			break
		}
		if host == nil {
			similar++
			continue
		}
		u, _ := url.Parse(task.url)
		order = append(order, u.Host)
		q.done(host)
	}
	if len(order) != 6 || similar != 2 {
		t.Fatalf("перевірено %v, пропущено однотипних %d", order, similar)
	}
	for i := 1; i < len(order); i++ {
		if order[i] == order[i-1] {
			t.Fatalf("сайти не чергуються: %v", order)
		}
	}
}

func TestExternalQueueLimitsOneSite(t *testing.T) {
	q := newExternalQueue()
	q.release()
	q.add(externalTasks("slow.example", externalResourcePerHost+1))
	var last *externalHost
	for range externalResourcePerHost {
		_, last, _ = q.next(t.Context())
	}
	next := make(chan bool, 1)
	go func() {
		_, _, ok := q.next(t.Context())
		next <- ok
	}()
	select {
	case <-next:
		t.Fatal("сайт отримав більше одночасних запитів, ніж дозволено")
	case <-time.After(50 * time.Millisecond):
	}
	q.done(last)
	if !<-next {
		t.Fatal("звільнене місце не використано")
	}
}

func TestExternalQueueHoldsSiteNeighboursUntilCrawlEnds(t *testing.T) {
	q := newExternalQueue()
	q.add(externalTasks("sister.example", 3))
	q.add(externalTasks("far.example", 1))
	checked := func() (urls []string) {
		for range 2 {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			context.AfterFunc(ctx, q.wake)
			for {
				task, host, ok := q.next(ctx)
				if !ok {
					break
				}
				if q.needsPlacement(host) && !q.place(host, task, host.name == "sister.example") {
					continue
				}
				urls = append(urls, task.url)
				q.done(host)
			}
			cancel()
		}
		return urls
	}
	if urls := checked(); len(urls) != 1 || urls[0] != "https://far.example/0" {
		t.Fatalf("під час обходу перевірено %v", urls)
	}
	// Нові посилання сусіда також чекають.
	q.add([]resourceTask{{url: "https://sister.example/new"}})
	if urls := checked(); len(urls) != 0 {
		t.Fatalf("сусід по серверу не дочекався кінця обходу: %v", urls)
	}
	q.release()
	q.close()
	if urls := checked(); len(urls) != 4 || urls[0] != "https://sister.example/0" {
		t.Fatalf("після обходу перевірено %v", urls)
	}
}

func TestSharesServerComparesAddresses(t *testing.T) {
	checker := testResourceChecker(t, "http://site.test")
	checker.serverIPs = []netip.Addr{netip.MustParseAddr("203.0.113.5")}
	for host, want := range map[string]bool{"203.0.113.5": true, "203.0.113.6": false, "[2001:db8::1]": false} {
		if got := checker.sharesServer(t.Context(), host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
}

func publicDNSFixture(t *testing.T, replies map[string]string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/dns-json" {
			t.Errorf("Accept: %q", r.Header.Get("Accept"))
		}
		reply, known := replies[r.URL.Query().Get("name")+" "+r.URL.Query().Get("type")]
		if !known {
			reply = `{"Status":3}`
		}
		_, _ = io.WriteString(w, reply)
	}))
	original := publicDNSEndpoints
	publicDNSEndpoints = []string{server.URL + "/dns-query"}
	t.Cleanup(func() { publicDNSEndpoints = original; server.Close() })
}

type missingDNSTransport struct{ requests int }

func (m *missingDNSTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	m.requests++
	return nil, &net.DNSError{Err: "no such host", Name: r.URL.Hostname(), IsNotFound: true}
}

// DNS провайдера може не знати робочого сайту: таке посилання не є битим.
func TestMissingDomainNeedsPublicConfirmation(t *testing.T) {
	publicDNSFixture(t, map[string]string{
		"alive.example. A":    `{"Status":0,"Answer":[{"type":5},{"type":1,"data":"203.0.113.7"}]}`,
		"ipv6.example. A":     `{"Status":0}`,
		"ipv6.example. AAAA":  `{"Status":0,"Answer":[{"type":28}]}`,
		"empty.example. A":    `{"Status":0}`,
		"empty.example. AAAA": `{"Status":0}`,
		"error.example. A":    `{"Status":2}`,
		"portal.example. A":   `{"login":"required"}`,
		"html.example. A":     `<html>`,
	})
	for host, want := range map[string]resourceOutcome{
		"gone.example":   {state: resourceBroken, reason: "dns"},
		"empty.example":  {state: resourceBroken, reason: "dns"},
		"alive.example":  {state: resourceUnverified, reason: "dns_local"},
		"ipv6.example":   {state: resourceUnverified, reason: "dns_local"},
		"error.example":  {state: resourceUnverified, reason: "dns_unconfirmed"},
		"portal.example": {state: resourceUnverified, reason: "dns_unconfirmed"},
		"html.example":   {state: resourceUnverified, reason: "dns_unconfirmed"},
	} {
		checker := testResourceChecker(t, "http://site.test")
		transport := &missingDNSTransport{}
		checker.externalClient.Transport, checker.externalRobots = transport, newRobotsHTTPClient(transport)
		outcome, ok := checker.check(t.Context(), resourceTask{kind: seo.ResourceExternal, url: "https://" + host + "/page"})
		if !ok || outcome.state != want.state || outcome.reason != want.reason {
			t.Errorf("%s: %+v %v", host, outcome, ok)
		}
		if resourceReasonLabels[outcome.reason] == "" {
			t.Errorf("%s: немає пояснення для %q", host, outcome.reason)
		}
		if retried := transport.requests > 1; retried != (want.reason == "dns_local") {
			t.Errorf("%s: запитів %d", host, transport.requests)
		}
	}
}

func TestPublicDNSAsksNextServer(t *testing.T) {
	publicDNSFixture(t, map[string]string{"alive.example. A": `{"Status":0,"Answer":[{"type":1}]}`})
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer refused.Close()
	publicDNSEndpoints = append([]string{refused.URL}, publicDNSEndpoints...)
	checker := testResourceChecker(t, "http://site.test")
	if got := checker.publicDomain(t.Context(), "alive.example"); got != domainExists {
		t.Fatalf("%v", got)
	}
	if got := missingDomain(fmt.Errorf("head: %w", &net.DNSError{Name: "target.example.", IsNotFound: true}), "https://source.example/"); got != "target.example" {
		t.Fatalf("після редиректу перевіряється не той домен: %q", got)
	}
	if got := missingDomain(errors.New("x"), "https://source.example:8443/"); got != "source.example" {
		t.Fatalf("%q", got)
	}
}
