package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor/internal/clientreport"
)

func TestEveryFixHasAnEnglishText(t *testing.T) {
	for key, advice := range issueAdvices {
		english, found := englishAdvices[key]
		if !found {
			t.Errorf("%s: немає англійського тексту", key)
			continue
		}
		if (advice.Now == "") != (english.Now == "") || (advice.Review == "") != (english.Review == "") || (advice.Counted == nil) != (english.Counted == nil) {
			t.Errorf("%s: англійський текст має інші поля", key)
		}
		for _, text := range []string{english.Act, english.Why, english.Fix, english.Want, english.action(1, "https://shop.test/a", false), english.action(4, "", false), english.action(1, "", true)} {
			if text == "" || cyrillic(text) || strings.Contains(text, "%s") {
				t.Errorf("%s: «%s»", key, text)
			}
		}
	}
	if len(englishAdvices) != len(issueAdvices) {
		t.Errorf("англійських текстів %d, а проблем %d", len(englishAdvices), len(issueAdvices))
	}
}

func TestEvidenceIsTranslatedOrLeftOut(t *testing.T) {
	// Усі сталі причини, які може назвати аудит.
	var reasons []string
	for _, text := range unknownOutcomeText {
		reasons = append(reasons, text)
	}
	for _, outcome := range hostOutcomes {
		reasons = append(reasons, outcome.text)
	}
	for _, text := range mobileKinds {
		reasons = append(reasons, text+". Комп'ютер: немає. Телефон: HTTP 404.")
	}
	for _, reason := range failureReasons {
		reasons = append(reasons, strings.Replace(reason.text, "%s", failureCauses[0].text, 1))
	}
	for _, cause := range failureCauses {
		reasons = append(reasons, cause.text, failureReason("x for https://shop.test/: "+cause.mark), failureReason("cannot verify robots.txt for https://shop.test/: "+cause.mark))
	}
	for _, text := range reasons {
		for _, key := range []string{"mobile_differs", "request_failed"} {
			if got := englishEvidence(key, text); (got == "" || cyrillic(got)) && (key == "mobile_differs") == strings.Contains(text, "Телефон") {
				t.Errorf("%s: «%s» → «%s»", key, text, got)
			}
		}
	}
	for _, sample := range [][3]string{
		{"canonical_wrong", "Canonical веде на головну: https://shop.test/", "The canonical points to the home page: https://shop.test/"},
		{"canonical_wrong", "Стаття має canonical на сторінку іншого типу: https://shop.test/a", "An article has a canonical to a page of another type: https://shop.test/a"},
		{"googlebot_blocked", "Правило robots.txt для Googlebot: Disallow: /", "robots.txt rule for Googlebot: Disallow: /"},
		{"googlebot_blocked", "Правило robots.txt для Googlebot: правило не збережено", "robots.txt rule for Googlebot: the rule was not saved"},
		{"sitemap_errors", "Перенаправляє (301) на https://shop.test/b", "Redirects (301) to https://shop.test/b"},
		{"sitemap_errors", "Помилка сервера: HTTP 500", "Server error: HTTP 500"},
		{"images_alt", "Без alt: 1 із 3", "Without alt: 1 of 3"},
		{"images_alt", "Картинка з шаблону сайту: https://shop.test/логотип.png", "An image from the template of the site: https://shop.test/логотип.png"},
		{"redirect_chain", "Маршрут: https://shop.test/a (301) → https://shop.test/b (не перевірено)", "Route: https://shop.test/a (301) → https://shop.test/b (not checked)"},
		{"redirect_links", "Веде на: https://shop.test/b", "Leads to: https://shop.test/b"},
		{"redirect_links", "Інша версія адреси сайту: основна — https://shop.test. Перевірка: сайт не дозволяє автоматичну перевірку", "Another version of the site address, the main one is https://shop.test"},
		{"head_broken", "Рядок 7: текст «Знижка»", "Line 7: the text “Знижка”"},
		{"head_broken", "Рядок 7: <div>", "Line 7: <div>"},
		{"near_duplicates", "Схожий текст (збіг від 85%), сторінок у групі: 3", "Pages in the group: 3, the text matches by 85% or more"},
		{"thin_content", "Власних слів: 12 (усього на сторінці: 300)", "Words of its own: 12 (on the whole page: 300)"},
		{"slow_response", "Перший байт: 1500 мс без навантаження; 2000 мс під час обходу", "First byte: 1500 ms with no load, 2000 ms during the crawl"},
		{"mobile_differs", "Різний основний текст. Комп'ютер: 250 слів власного тексту. Телефон: збігається 40%.", "Different main text. Computer: 250 words of its own text. Phone: matches by 40%."},
		{"hreflang", "Мовна версія не посилається назад на цю сторінку. en: https://shop.test/en/", "The language version does not link back to this page. en: https://shop.test/en/"},
		{"hreflang", "Мовна версія не посилається назад на цю сторінку. Мови: en, de, pl та ще 4. Наприклад, en: https://shop.test/en/", "The language version does not link back to this page. Languages: en, de, pl and more: 4. For example, en: https://shop.test/en/"},
		{"hreflang", "HTML і sitemap вказують різні адреси для мов: en, uk.", "HTML and the sitemap name different addresses for the languages: en, uk"},
		{"jsonld", "Блок 2, $.offers[0]: Для Product snippets потрібна назва товару", "Block 2, $.offers[0]: Product snippets need the name of the product"},
		{"jsonld", "itemListElement: Для Article рекомендовано властивість author", "itemListElement: The property author is recommended for an article"},
		{"jsonld", "Некоректний синтаксис JSON-LD", "Wrong JSON-LD syntax"},
		{"snippet_blocked", "Часткове обмеження: Google покаже лише дозволений текст", "A partial limit: Google will show only the allowed text"},
		{"main_content_js", "Ризик: high", "The HTML has almost no main text"},
		{"request_failed", "Сервер розірвав з'єднання", "The server broke the connection"},
		// Назву сторінки лишаємо мовою сайту, а незнайоме пояснення не показуємо.
		{"title_duplicate", "Купити лампу", "Купити лампу"},
		{"request_failed", "unexpected status", "unexpected status"},
		{"deep_page", "Щось нове українською", ""},
	} {
		if got := englishEvidence(sample[0], sample[1]); got != sample[2] {
			t.Errorf("%s: «%s» → «%s», очікується «%s»", sample[0], sample[1], got, sample[2])
		}
	}
}

func TestEnglishReportHasNoUkrainianWords(t *testing.T) {
	note := (&siteOverview{Partial: "Перевірено не весь сайт: спрацював ліміт сторінок (500); глибше 3-го рівня залишилися сторінки (знайдено 12), збільште глибину обходу.", NotChecked: &overviewIssue{Count: 2}}).reportNote(clientreport.English)
	if want := "Not the whole site was checked: the page limit was reached (500); there are pages deeper than level 3 (found: 12). The score counts only the checked pages. Could not check 2 pages: this did not affect the score."; note != want {
		t.Errorf("примітка: %s", note)
	}
	if got := englishSite("shop.test, 12 адрес"); got != "shop.test, 12 addresses" {
		t.Errorf("назва: %s", got)
	}
	for key := range issueAdvices {
		for _, once := range []string{"", "template", "setting"} {
			issue := overviewIssue{ID: key, Key: key, Act: "Дія", Why: "Бо", Fix: "Так", Want: "Ось", Who: workerDeveloper, Now: issueAdvices[key].Now, Once: once, Count: 1200, Pages: 1200, Kinds: map[string]int{kindHome: 1, kindCategory: 2, kindService: 1},
				Rows: []overviewRow{{URL: "https://shop.test/a", Found: "Немає X-Frame-Options або frame-ancestors — не дає вбудувати сайт.\nСторінок без заголовка: 3 із 4"}}}
			if snippetFields[key].name != "" {
				issue.Snippet = &issueSnippet{Field: snippetFields[key].name, Shown: "A", Cut: "B", Width: 1234, Limit: 580}
			}
			switch {
			case quotedEvidence[key]:
				issue.Rows[0].Found = "Title"
			case key == "ai_search_blocked":
				issue.Rows[0].Found = "PerplexityBot: пошук Perplexity"
			}
			fix := issue.clientFix("", clientreport.English)
			text := strings.Join([]string{fix.Act, fix.Why, fix.Fix, fix.Found, fix.Want, fix.Where, fix.Who}, "|")
			if fix.Snippet != nil {
				text += fix.Snippet.Note
			}
			if cyrillic(text) {
				t.Errorf("%s: %s", key, text)
			}
		}
	}
	plan := &reportPlan{AI: &aiAccess{Pages: 1269, Training: []string{"GPTBot"}, Queries: []clientreport.AIQuery{{Text: "buy a lamp"}, {Text: "floor lamp", Page: "https://shop.test/floor"}},
		Bots: []aiBotAccess{{Token: "OAI-SearchBot", Closed: 1269}, {Token: "PerplexityBot", Open: 1257, Closed: 12, Sections: []countedText{{"/blog/", 12}}}, {Token: "Claude-SearchBot"}, {Token: "Googlebot", Open: 1269}}},
		Fixes: []boardItem{{overviewIssue: overviewIssue{Key: "ai_search_blocked", Act: "Відкрити", Count: 2}}}, Starters: 1}
	ai := plan.aiSearch(clientreport.English)
	text := ai.Summary + strings.Join(ai.Notes, " ")
	states := ""
	for _, bot := range ai.Bots {
		text, states = text+bot.Service+bot.Detail, states+string(bot.Access)+" "
	}
	if cyrillic(text) || states != "closed partly unknown open " || !regexp.MustCompile(`Closed for: ChatGPT, Perplexity\..*with no page: 1\..*open the site for AI search bots \(fix 1\)\..*GPTBot.*Closed: 12 pages of 1,269 \(/blog/\)`).MatchString(text) {
		t.Errorf("%s: %s", states, text)
	}
	if uk := plan.aiSearch(clientreport.Ukrainian); !strings.Contains(uk.Summary, "Закрито для: ChatGPT, Perplexity.") || !strings.Contains(uk.Notes[0], "відкрити (правка 1)") {
		t.Errorf("українською: %+v", uk)
	}
}
