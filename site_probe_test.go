package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
)

// fakeSite відповідає на пробні запити без мережі: "301 https://…" або HTML.
type fakeSite func(address string) string

func (f fakeSite) fetch(_ context.Context, address string) probeResult {
	var result probeResult
	for range 6 {
		answer := f(address)
		result.Final = address
		code, rest, _ := strings.Cut(answer, " ")
		switch code {
		case probeNoDomain, probeUnreachable, probeCertificate, probeDenied, probeExternal:
			result.State = code
			return result
		}
		var status int
		if _, err := fmt.Sscan(code, &status); err != nil {
			panic(answer)
		}
		result.Hops = append(result.Hops, probeHop{URL: address, Status: status})
		if status >= 300 && status < 400 {
			address = rest
			continue
		}
		result.State = probeAnswered
		if status == 200 {
			data, err := seo.ParsePageWithLinks(&http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(rest))}, address, 1<<20, 1<<20)
			if err != nil {
				panic(err)
			}
			result.Data = &data
		}
		return result
	}
	result.State = probeLoop
	return result
}

func (f fakeSite) asker() siteAsker { return siteAsker{fetch: f.fetch} }

func fakePage(title, text string) string {
	return "200 <html><head><title>" + title + "</title></head><body><main>" + text + "</main></body></html>"
}

func numbered(prefix string, count int) string {
	var b strings.Builder
	for i := range count {
		fmt.Fprintf(&b, "%s%d ", prefix, i)
	}
	return b.String()
}

func TestHostVariantOrigins(t *testing.T) {
	for origin, want := range map[string][]string{
		"https://site.ua":          {"https://www.site.ua", "http://site.ua", "http://www.site.ua"},
		"https://www.site.com.ua":  {"https://site.com.ua", "http://site.com.ua", "http://www.site.com.ua"},
		"https://shop.site.ua":     {"http://shop.site.ua"},
		"https://www.shop.site.ua": {"https://shop.site.ua", "http://shop.site.ua", "http://www.shop.site.ua"},
		"http://site.ua:8080":      {"http://www.site.ua:8080"},
		"http://127.0.0.1:9090":    nil,
		"http://localhost":         nil,
	} {
		u, _ := url.Parse(origin)
		if got := hostVariantOrigins(u); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, очікується %v", origin, got, want)
		}
	}
}

func hostOutcomesOf(probe *hostProbe) map[string]string {
	found := map[string]string{}
	for _, variant := range probe.Variants {
		var list []string
		for _, page := range variant.Pages {
			list = append(list, page.Outcome)
		}
		found[variant.Origin] = strings.Join(list, " ")
	}
	return found
}

func TestHostVariantsNeedPermanentRedirectToTheSamePage(t *testing.T) {
	pages := []probePage{{URL: "https://site.ua/"}, {URL: "https://site.ua/tea/1"}, {URL: "https://site.ua/tea/2"}, {URL: "https://site.ua/about"}, {URL: "https://site.ua/blog/x"}}
	main := func(address string) string {
		return fakePage("Сторінка "+strings.TrimPrefix(address, "https://site.ua"), numbered("слово", 60))
	}
	same := func(code string) fakeSite {
		return func(address string) string {
			u, _ := url.Parse(address)
			return code + " https://site.ua" + u.RequestURI()
		}
	}
	for name, test := range map[string]struct {
		variants map[string]fakeSite
		want     map[string]string
		state    string
	}{
		"правильно": {map[string]fakeSite{}, map[string]string{"http://site.ua": "ok ok ok ok", "http://www.site.ua": "ok ok ok ok", "https://www.site.ua": "ok ok ok ok"}, probeStateDone},
		"копії": {map[string]fakeSite{
			"https://www.site.ua": func(address string) string {
				return main(strings.Replace(address, "www.", "", 1))
			},
			"http://site.ua": func(address string) string {
				return strings.Replace(main(strings.Replace(address, "http:", "https:", 1)), "<title>", `<link rel="canonical" href="https://site.ua/x"><title>`, 1)
			},
			"http://www.site.ua": func(string) string { return fakePage("Welcome to nginx!", "default page") },
		}, map[string]string{"https://www.site.ua": "duplicate duplicate duplicate duplicate", "http://site.ua": strings.Repeat(" duplicate_canonical", 4)[1:], "http://www.site.ua": strings.Repeat(" foreign_content", 4)[1:]}, probeStateDone},
		"усе на головну": {map[string]fakeSite{
			"http://site.ua":      func(string) string { return "301 https://site.ua/" },
			"http://www.site.ua":  same("302"),
			"https://www.site.ua": func(string) string { return probeCertificate },
		}, map[string]string{"http://site.ua": "ok home home home", "http://www.site.ua": "temporary temporary temporary temporary", "https://www.site.ua": "certificate"}, probeStateDone},
		"немає www, захист": {map[string]fakeSite{
			"http://www.site.ua":  func(string) string { return probeNoDomain },
			"https://www.site.ua": func(string) string { return probeDenied },
			"http://site.ua": func(address string) string {
				if strings.HasSuffix(address, "/about") {
					return "404 "
				}
				return same("308")(address)
			},
		}, map[string]string{"http://www.site.ua": "absent", "https://www.site.ua": "unverified", "http://site.ua": "ok ok error ok"}, probeStatePartial},
		"довгий шлях": {map[string]fakeSite{
			"http://www.site.ua": func(address string) string {
				return "301 " + strings.Replace(address, "http://www.", "http://", 1)
			},
			"http://site.ua": func(address string) string {
				return "301 " + strings.Replace(address, "http://", "https://www.", 1)
			},
		}, map[string]string{"http://www.site.ua": "long long long long", "http://site.ua": "ok ok ok ok", "https://www.site.ua": "ok ok ok ok"}, probeStateDone},
	} {
		t.Run(name, func(t *testing.T) {
			probe := probeHostVariants(context.Background(), "https://site.ua", pages, fakeSite(func(address string) string {
				u, _ := url.Parse(address)
				origin := u.Scheme + "://" + u.Host
				if origin == "https://site.ua" {
					return main(address)
				}
				if site := test.variants[origin]; site != nil {
					return site(address)
				}
				return same("301")(address)
			}).asker())
			if got := hostOutcomesOf(probe); !reflect.DeepEqual(got, test.want) || probe.State != test.state || probe.Main != "https://site.ua" {
				t.Fatalf("%s %s %v", probe.Main, probe.State, got)
			}
		})
	}
}

func TestSecureVersionBecomesMain(t *testing.T) {
	probe := probeHostVariants(context.Background(), "http://site.ua", []probePage{{URL: "http://site.ua/a"}}, fakeSite(func(address string) string {
		if strings.Contains(address, "www.") {
			return probeNoDomain
		}
		return fakePage("Однакова", numbered("слово", 60))
	}).asker())
	if got := hostOutcomesOf(probe); probe.Main != "https://site.ua" || got["http://site.ua"] != "duplicate duplicate" {
		t.Fatalf("%s %v", probe.Main, got)
	}
	probe = probeHostVariants(context.Background(), "http://127.0.0.1", nil, siteAsker{fetch: func(context.Context, string) probeResult { return probeResult{State: probeUnreachable} }})
	if probe.complete() || !strings.Contains(probe.missing(), "IP") {
		t.Fatalf("%+v", probe)
	}
}

func TestUnknownAddressesAreClassifiedAndConfirmed(t *testing.T) {
	var pages []probePage
	for i := range 6 {
		pages = append(pages, probePage{URL: fmt.Sprintf("https://site.ua/tea/%d.html", i)}, probePage{URL: fmt.Sprintf("https://site.ua/blog/post-%d/", i)})
	}
	home := fakePage("Магазин чаю", numbered("головна", 80))
	for name, test := range map[string]struct {
		unknown fakeSite
		want    string
		shell   bool
	}{
		"404":          {func(string) string { return "404 " }, unknownOK, false},
		"410":          {func(string) string { return "410 " }, unknownOK, false},
		"на головну":   {func(string) string { return "302 https://site.ua/" }, unknownHome, false},
		"на 404 з 404": {func(string) string { return "302 https://site.ua/404" }, unknownOK, false},
		"на розділ":    {func(string) string { return "301 https://site.ua/catalog" }, unknownOther, false},
		"текст помилки": {func(string) string {
			return fakePage("Сторінку не знайдено", numbered("меню", 40))
		}, unknownErrorPage, false},
		"порожня":  {func(string) string { return fakePage("Магазин", "мало слів") }, unknownEmpty, false},
		"копія":    {func(string) string { return home }, unknownHomeCopy, false},
		"шаблон":   {func(string) string { return fakePage("Товар", numbered("шаблон", 60)) }, unknownTemplate, false},
		"оболонка": {func(string) string { return fakePage("Справжня", numbered("справжня", 90)) }, unknownTemplate, true},
		"noindex": {func(string) string {
			return "200 <head><meta name=robots content=noindex><title>x</title></head>" + numbered("a", 60)
		}, unknownNoindex, false},
		"збій":   {func(string) string { return "500 " }, unknownServerError, false},
		"захист": {func(string) string { return probeDenied }, unknownUnverified, false},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			probe := probeUnknownURLs(context.Background(), "https://site.ua", pages, nil, fakeSite(func(address string) string {
				switch {
				case strings.Contains(address, "seo-auditor-"):
					asked = append(asked, address)
					return test.unknown(address)
				case address == "https://site.ua/":
					return home
				case address == "https://site.ua/404":
					return "404 "
				}
				return fakePage("Справжня", numbered("справжня", 90))
			}).asker())
			if len(probe.Items) != 3 {
				t.Fatalf("очікується корінь і два розділи: %+v", probe.Items)
			}
			for _, item := range probe.Items {
				if item.Outcome != test.want || item.Shell != test.shell {
					t.Errorf("%s: %+v", item.Section, item)
				}
			}
			if probe.complete() == (test.want == unknownUnverified) {
				t.Errorf("стан %s", probe.State)
			}
			list := strings.Join(asked, " ")
			for _, address := range asked {
				if strings.Contains(address, "/tea/") && !strings.HasSuffix(address, ".html") || strings.Contains(address, "/blog/") && !strings.HasSuffix(address, "/") {
					t.Errorf("адреса не схожа на адреси розділу: %s", address)
				}
			}
			if strings.Count(list, "/tea/") == 0 || strings.Count(list, "/blog/") == 0 {
				t.Errorf("розділи не перевірено: %s", list)
			}
		})
	}
	flip := 0
	probe := probeUnknownURLs(context.Background(), "https://site.ua", nil, nil, fakeSite(func(address string) string {
		if flip++; flip == 1 {
			return fakePage("Випадкова", numbered("x", 60))
		}
		return "404 "
	}).asker())
	if probe.Items[0].Outcome != unknownUnverified || probe.complete() {
		t.Fatalf("непідтверджена відповідь не є помилкою сайту: %+v", probe)
	}
}

func TestProbeFailureReasons(t *testing.T) {
	for want, err := range map[string]error{
		probeNoDomain:    &url.Error{Err: &net.DNSError{IsNotFound: true}},
		probeCertificate: fmt.Errorf("robots: %w", x509.HostnameError{Certificate: &x509.Certificate{}, Host: "x"}),
		probeDenied:      errHostThrottled,
		probeUnreachable: errors.New("connection refused"),
	} {
		if got := probeFailure(err); got != want {
			t.Errorf("%v: %s, очікується %s", err, got, want)
		}
	}
}
