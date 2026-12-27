package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func routeLine(steps []routeStep) string {
	parts := make([]string, len(steps))
	for i, step := range steps {
		parts[i] = strings.TrimSpace(step.Text + " " + step.Code)
		if step.Bad {
			parts[i] += "!"
		}
	}
	return strings.Join(parts, " → ")
}

func TestRoutesOfFindings(t *testing.T) {
	const site = "https://a.test"
	for name, tt := range map[string]struct {
		key       string
		row       auditIssueRow
		now, want string
	}{
		"видалена сторінка в меню": {"broken_links", auditIssueRow{URL: site + "/old", HTTP: "404", Evidence: "Посилань зі сторінок: 100 — більшість сайту, тож шукайте посилання в меню\nзі сторінки " + site + "/"},
			"усі сторінки → https://a.test/old 404!", "усі сторінки → робоча сторінка 200"},
		"видалена сторінка в одному місці": {"broken_links", auditIssueRow{URL: site + "/old", HTTP: "404", Evidence: "Посилань зі сторінок: 1\nзі сторінки " + site + "/"},
			"1 сторінка → https://a.test/old 404!", "1 сторінка → робоча сторінка 200"},
		"посилання через редирект": {"redirect_links", auditIssueRow{URL: site + "/a", HTTP: "301", Evidence: "Веде на: " + site + "/b\nПосилань зі сторінок: 7", Route: []probeHop{{URL: site + "/a"}, {URL: site + "/b"}}},
			"7 сторінок → https://a.test/a 301! → https://a.test/b", "7 сторінок → https://a.test/b 200"},
		"редирект у sitemap": {"sitemap_errors", auditIssueRow{URL: site + "/a", HTTP: "301", Evidence: "Перенаправляє (301) на " + site + "/b", Route: []probeHop{{URL: site + "/a"}, {URL: site + "/b"}}},
			"sitemap.xml → https://a.test/a 301! → https://a.test/b", "sitemap.xml → лише робочі сторінки 200"},
		"noindex у sitemap": {"sitemap_errors", auditIssueRow{URL: site + "/a", HTTP: "200", Evidence: "Закрита від індексації (noindex)"},
			"sitemap.xml → https://a.test/a noindex!", "sitemap.xml → лише робочі сторінки 200"},
		"чужий canonical у sitemap": {"sitemap_errors", auditIssueRow{URL: site + "/a", HTTP: "200", Evidence: "Canonical веде на іншу адресу: " + site + "/b"},
			"sitemap.xml → https://a.test/a canonical! → https://a.test/b", "sitemap.xml → лише робочі сторінки 200"},
		"ланцюжок": {"redirect_chain", auditIssueRow{URL: site + "/a", Route: []probeHop{{site + "/a", 301}, {site + "/b", 302}, {site + "/c", 200}}},
			"https://a.test/a 301 → https://a.test/b 302! → https://a.test/c 200", "https://a.test/a 301 → https://a.test/c 200"},
		"редирект на помилку": {"redirect_chain", auditIssueRow{URL: site + "/a", Route: []probeHop{{site + "/a", 301}, {site + "/c", 404}}},
			"https://a.test/a 301 → https://a.test/c 404!", "https://a.test/a 301 → робоча сторінка 200"},
		"копія сайту": {"host_variants", auditIssueRow{URL: "http://a.test/", Evidence: "Основна версія: https://a.test\nСторінка відкривається без редиректу", Route: []probeHop{{"http://a.test/", 200}}},
			"http://a.test/ 200!", "http://a.test/ 301 → https://a.test/ 200"},
		"копія внутрішньої сторінки": {"host_variants", auditIssueRow{URL: "http://a.test/", Evidence: "Основна версія: https://www.a.test\nСторінка відкривається без редиректу", Route: []probeHop{{"http://a.test/tea/1", 200}}},
			"http://a.test/tea/1 200!", "http://a.test/tea/1 301 → https://www.a.test/tea/1 200"},
		"вигадана адреса": {"unknown_url_ok", auditIssueRow{URL: site + "/x", Route: []probeHop{{site + "/x", 301}, {site + "/", 200}}},
			"https://a.test/x 301! → https://a.test/ 200", "вигадана адреса 404"},
		"глибока сторінка": {"deep_page", auditIssueRow{URL: site + "/deep", HTTP: "200", Evidence: "Кліків: 5"},
			"головна → ще 4 сторінки! → https://a.test/deep", "головна → розділ → https://a.test/deep"},
		"canonical на помилку": {"canonical_broken", auditIssueRow{URL: site + "/a", HTTP: "200", Evidence: "404 " + site + "/b"},
			"https://a.test/a canonical → https://a.test/b 404!", "https://a.test/a canonical → робоча сторінка 200"},
		"пагінація": {"pagination_canonical", auditIssueRow{URL: site + "/p/2", HTTP: "200", Evidence: "Сторінка 2 вказує canonical на першу: " + site + "/p"},
			"https://a.test/p/2 canonical! → https://a.test/p", "https://a.test/p/2 canonical → https://a.test/p/2"},
	} {
		route := describeRoute(tt.key, tt.row, 100)
		if route == nil || routeLine(route.Now) != tt.now || routeLine(route.Want) != tt.want {
			t.Errorf("%s: %+v", name, route)
		}
	}
	for _, key := range []string{"title_wide", "redirect_chain", "host_variants", "unknown_url_ok", "deep_page"} {
		if route := describeRoute(key, auditIssueRow{URL: site + "/"}, 1); route != nil {
			t.Errorf("%s without a route: %+v", key, route)
		}
	}
	if describeRoute("broken_links", auditIssueRow{}, 1) != nil {
		t.Error("a row without an address has no route")
	}
}

func TestSharedTailsOfTitles(t *testing.T) {
	const tail = " ┋ Купити в Києві від 450 грн з доставкою ┋ Sample"
	all, wide := map[string]int{}, []string{}
	add := func(text string, long bool) {
		_, keys := textTails(text)
		for _, key := range keys {
			all[key]++
		}
		if long {
			wide = append(wide, text)
		}
	}
	for i := range 20 {
		add(fmt.Sprintf("Чай номер %d%s", i, strings.Replace(tail, "450", fmt.Sprint(100+i), 1)), true)
	}
	long := strings.Repeat("Дуже довга назва товару ", 4)
	add(long+tail, true)
	add("Один і без шаблону: "+long, true)
	add("Коротка ┋ Sample", false)
	got := sharedTails(all, 23, wide, titleField)
	if len(got.tails) != 1 || got.covered != 21 || got.fit != 20 || got.example != 0 || got.tails[0].Pages != 21 || !strings.HasPrefix(got.tails[0].Text, "┋ Купити в Києві від") {
		t.Fatalf("tails = %+v", got)
	}
	if few := sharedTails(all, 5000, wide, titleField); few.covered != 0 || few.example != -1 {
		t.Fatalf("21 pages of 5000 is not a template: %+v", few)
	}
	for text, want := range map[string][]string{
		"Чай | Магазин": {"Магазин"}, "Чай «Пуер» купити": nil, "Вага 10–15 кг": nil, "A - Розділ - Сайт": {"Розділ - Сайт", "Сайт"},
		"Чай: купити ▶️ Sample": {"купити ▶️ Sample", "Sample"}, "| Магазин": nil, "Чай | тут": nil, "Ціна – 5 кг": {"# кг"}, "Час 10:30": nil,
	} {
		if _, keys := textTails(text); !reflect.DeepEqual(keys, want) {
			t.Errorf("%q → %q, want %q", text, keys, want)
		}
	}
}

func TestTemplateTurnsManualWorkIntoOneFix(t *testing.T) {
	issue := overviewIssue{ID: "title_wide", Key: "title_wide", Count: 1200, Rows: []overviewRow{{URL: "https://a.test/"}}}
	issue.setSnippet(&issueSnippet{Field: "title", Fit: 900, Template: true})
	if issue.Who != workerDeveloper || issue.Once != "template" || !strings.Contains(issue.Fix, "900 із 1\u00a0200") || issue.Act != "Скоротити кінець title у шаблоні" {
		t.Fatalf("template = %+v", issue)
	}
	issue.setSnippet(&issueSnippet{Field: "title"})
	if issue.Who != workerContent || issue.Once != "" || issue.Act != "Скоротити title" || issue.Fix == "" || strings.Contains(issue.Fix, "Шаблон") {
		t.Fatalf("without a template = %+v", issue)
	}
	snippet := newSnippet(titleField, snippetPage{URL: "https://a.test/", Title: strings.Repeat("Чай ", 40), Description: strings.Repeat("Опис ", 200)})
	if snippet.Shown == "" || snippet.Cut == "" || snippet.Width <= snippet.Limit || snippet.Shown+snippet.Cut != strings.Repeat("Чай ", 40) || len([]rune(snippet.Description)) > snippetText {
		t.Fatalf("snippet = %+v", snippet)
	}
	if width, _ := titleField.measure(strings.TrimSpace(snippet.Shown), titleField.limit); width > titleField.limit {
		t.Fatalf("the visible part is %d px wide", width)
	}
	if empty := newSnippet(descriptionField, snippetPage{Title: "Назва"}); empty.Shown != "" || empty.Cut != "" || empty.Width != 0 || empty.Title != "Назва" {
		t.Fatalf("empty = %+v", empty)
	}
}
