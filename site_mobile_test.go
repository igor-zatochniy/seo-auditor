package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func versionPage(head, body string) string {
	return "200 <html><head>" + head + "</head><body>" + body + "</body></html>"
}

func TestMobileVersionDifferences(t *testing.T) {
	const page = "https://site.ua/tea/1"
	text := "<main><p>" + numbered("слово", 100) + "</p></main>"
	links := ""
	for i := range 12 {
		links += fmt.Sprintf(`<a href="/tea/%d">x</a>`, i)
	}
	head := `<title>Чай</title><link rel="canonical" href="/tea/1"><script type="application/ld+json">{"@context":"https://schema.org","@type":"Product","name":"Чай"}</script>`
	desktop := versionPage(head, "<h1>Чай</h1>"+text+links)
	calls := 0
	for name, test := range map[string]struct {
		mobile fakeSite
		kinds  string
		severe bool
	}{
		"однакова": {func(string) string { return desktop }, "", false},
		"інша верстка": {func(string) string {
			return versionPage(head, "<h1> чай </h1><div>"+numbered("слово", 100)+"</div>"+links)
		}, "", false},
		"404":        {func(string) string { return "404 " }, mobileUnavailable, true},
		"на головну": {func(a string) string { return map[bool]string{true: "302 https://site.ua/", false: desktop}[a == page] }, mobileRedirect, true},
		"noindex": {func(string) string {
			return versionPage(head+`<meta name="robots" content="noindex">`, "<h1>Чай</h1>"+text+links)
		}, mobileRobots, true},
		"canonical": {func(string) string { return strings.Replace(desktop, `href="/tea/1">`, `href="/">`, 1) }, mobileCanonical, true},
		"мало тексту": {func(string) string {
			return versionPage(head, "<h1>Чай</h1><p>"+numbered("слово", 20)+"</p>"+links)
		}, mobileText, true},
		"title і H1": {func(string) string { return versionPage(strings.Replace(head, "Чай<", "Інше<", 1), text+links) }, mobileTitle + " " + mobileH1, false},
		"розмітка": {func(string) string {
			return versionPage(head[:strings.Index(head, "<script")], "<h1>Чай</h1>"+text+links)
		}, mobileSchema, false},
		"посилання": {func(string) string { return versionPage(head, "<h1>Чай</h1>"+text+`<a href="/tea/1">x</a>`) }, mobileLinks, false},
		"окрема версія": {func(a string) string {
			return map[bool]string{true: "301 https://m.site.ua/tea/1", false: strings.Replace(desktop, `href="/tea/1">`, `href="https://site.ua/tea/1">`, 1)}[a == page]
		}, "", false},
		"окрема без зв'язку": {func(a string) string {
			return map[bool]string{true: "301 https://m.site.ua/tea/1", false: desktop}[a == page]
		}, mobileCanonical, true},
		"непостійна різниця": {func(string) string {
			if calls++; calls%2 == 1 {
				return versionPage(head, "<h1>Чай</h1>"+links)
			}
			return desktop
		}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			calls = 0
			probe := probeMobile(context.Background(), "https://site.ua", []probePage{{ID: 7, URL: page}}, nil,
				fakeSite(func(string) string { return desktop }).fetch, test.mobile.fetch)
			var kinds []string
			severe := false
			for _, found := range probe.Pages {
				for _, diff := range found.Diffs {
					kinds, severe = append(kinds, diff.Kind), severe || diff.Severe
				}
			}
			if strings.Join(kinds, " ") != test.kinds || severe != test.severe || !probe.complete() {
				t.Fatalf("%s: %+v", probe.State, probe.Pages)
			}
		})
	}
	// Випадкові товари змінюються і на комп'ютері: це не різниця версій.
	round := 0
	random := fakeSite(func(string) string {
		round++
		return versionPage(head, "<h1>Чай</h1><p>"+numbered(fmt.Sprintf("добірка%d-", round), 80)+"</p>"+links)
	})
	if probe := probeMobile(context.Background(), "https://site.ua", []probePage{{URL: page}}, nil, random.fetch, random.fetch); len(probe.Pages) != 0 || !probe.complete() {
		t.Fatalf("хибна різниця: %+v", probe)
	}
	denied := fakeSite(func(string) string { return probeDenied })
	if probe := probeMobile(context.Background(), "https://site.ua", []probePage{{URL: page}}, nil, denied.fetch, denied.fetch); probe.complete() || !strings.Contains(probe.missing(), "0 із 1") {
		t.Fatalf("захист від ботів — не різниця: %+v", probe)
	}
}

func TestMobileSampleCoversSections(t *testing.T) {
	pages := []probePage{{URL: "https://site.ua/tea/0"}}
	for i := range 40 {
		pages = append(pages, probePage{URL: fmt.Sprintf("https://site.ua/tea/%d", i+1)})
	}
	pages = append(pages, probePage{URL: "https://site.ua/blog/a"}, probePage{URL: "https://site.ua/about"}, probePage{URL: "https://site.ua/"})
	sample := mobileSample("https://site.ua", pages)
	var list []string
	for _, page := range sample {
		list = append(list, strings.TrimPrefix(page.URL, "https://site.ua"))
	}
	if len(sample) != mobileSamplePages || strings.Join(list[:4], " ") != "/ /tea/0 /blog/a /about" {
		t.Fatalf("вибірка: %v", list)
	}
}
