package main

import (
	"os"
	"strings"
	"testing"
)

func TestEveryCheckIsUniqueAndDocumented(t *testing.T) {
	seen := map[string]bool{}
	for _, issue := range auditIssues {
		if seen[issue.Key] || issue.Title == "" || issue.Fix == "" || issue.where == "" && issue.rows == nil {
			t.Errorf("перевірка %q повторюється або неповна", issue.Key)
		}
		seen[issue.Key] = true
		if priorityRank(issue.Priority) < 0 {
			t.Errorf("%s: невідомий пріоритет %q", issue.Key, issue.Priority)
		}
	}
	// Кількість названо в документації, тому вона не має розійтися з кодом.
	if checks := len(seen) - 1; checks != 50 || !seen[issueNotChecked] {
		t.Fatalf("перевірок %d: оновіть README.md і docs/problem-checks.md", checks)
	}
	doc, err := os.ReadFile("docs/problem-checks.md")
	if err != nil || !strings.Contains(string(doc), "50 перевірок") {
		t.Fatalf("docs/problem-checks.md: %v", err)
	}
}

func TestMissingDataIsNamedInsteadOfPassing(t *testing.T) {
	site := func(change func(*checkFacts)) *checkFacts {
		facts := &checkFacts{Results: 5, Pages: 5, Markup: 5, Site: true, GraphReady: true, SitemapState: "done", SitemapPages: 5, ResourcesState: resourcesStateDone,
			RenderRequested: true, Rendered: 5, Coverage: &reportCoverage{SitemapKnown: 5, SitemapChecked: 5}, Traffic: trafficTotals{pages: 1},
			SiteChecks: &siteChecks{UnknownURLs: &unknownURLProbe{State: probeStateDone}, Hosts: &hostProbe{State: probeStateDone}, Mobile: &mobileProbe{State: probeStateDone}}}
		change(facts)
		return facts
	}
	all := needResults | needGraph | needSitemap | needResources | needRendering | needMarkup | needUnknownURLs | needHosts | needSearch | needMobile | ownScope
	if reason := site(func(*checkFacts) {}).missing(all); reason != "" {
		t.Fatalf("повні дані названо неповними: %s", reason)
	}
	for want, change := range map[string]func(*checkFacts){
		"Потрібен обхід сайту":           func(f *checkFacts) { f.Site = false },
		"Граф посилань":                  func(f *checkFacts) { f.GraphReady = false },
		"Sitemap прочитано не повністю":  func(f *checkFacts) { f.SitemapState = "partial" },
		"Перевірено адрес sitemap: 4 із": func(f *checkFacts) { f.Coverage.SitemapChecked = 4 },
		"Перевірено не всі картинки":     func(f *checkFacts) { f.ResourcesState = "partial" },
		"без JavaScript":                 func(f *checkFacts) { f.RenderRequested = false },
		"JavaScript виконано на 3 із 5":  func(f *checkFacts) { f.Rendered = 3 },
		"попередньою версією":            func(f *checkFacts) { f.Markup = 4 },
		"неіснуючі адреси":               func(f *checkFacts) { f.SiteChecks.UnknownURLs = nil },
		"варіанти адреси":                func(f *checkFacts) { f.SiteChecks.Hosts = nil },
		"мобільну версію":                func(f *checkFacts) { f.SiteChecks.Mobile = nil },
		"Завантажте CSV":                 func(f *checkFacts) { f.Traffic = trafficTotals{} },
		"Повторіть аудит сайту":          func(f *checkFacts) { f.Traffic.unverified = 2 },
	} {
		if reason := site(change).missing(all); !strings.Contains(reason, want) {
			t.Errorf("очікується «%s», отримано «%s»", want, reason)
		}
	}
}
