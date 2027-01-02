package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/clientreport"
)

// Екран складає план у web/static/plan.js, файли — у audit_board.go. Порядок один.
func TestFilesAndScreenShareOneOrderOfFixes(t *testing.T) {
	raw, err := os.ReadFile("web/tests/plan-order.json")
	if err != nil {
		t.Fatal(err)
	}
	var samples []struct {
		Name     string            `json:"name"`
		Issues   []overviewIssue   `json:"issues"`
		Ignored  []string          `json:"ignored"`
		Order    []string          `json:"order"`
		Starters int               `json:"starters"`
		Reviews  []string          `json:"reviews"`
		Where    map[string]string `json:"where"`
	}
	if err = json.Unmarshal(raw, &samples); err != nil || len(samples) < 5 {
		t.Fatalf("приклади: %d, %v", len(samples), err)
	}
	ids := func(items []boardItem) (list []string) {
		for _, item := range items {
			list = append(list, item.ID)
		}
		return list
	}
	for _, sample := range samples {
		ignored := map[string]bool{}
		for _, id := range sample.Ignored {
			ignored[id] = true
		}
		fixes, reviews, starters := buildBoard(sample.Issues, ignored)
		if !reflect.DeepEqual(ids(fixes), sample.Order) || starters != sample.Starters || !reflect.DeepEqual(ids(reviews), sample.Reviews) {
			t.Errorf("%s: %v, перших %d, намір %v", sample.Name, ids(fixes), starters, ids(reviews))
		}
		for i := range fixes {
			if want := sample.Where[fixes[i].ID]; want != "" && fixes[i].where(clientreport.Ukrainian) != want {
				t.Errorf("%s: %s — «%s», очікується «%s»", sample.Name, fixes[i].ID, fixes[i].where(clientreport.Ukrainian), want)
			}
		}
	}
}

func TestReportConclusionNamesWhatMattersFirst(t *testing.T) {
	score := 84.0
	category := overviewIssue{ID: "noindex", Key: "noindex", Priority: issueHigh, Points: 4, Count: 1, Pages: 1, Hidden: true, Kinds: map[string]int{kindCategory: 1}, Rows: []overviewRow{{URL: "https://shop.test/torshery"}}}
	titles := overviewIssue{ID: "title_missing", Key: "title_missing", Priority: issueHigh, Points: 10, Count: 40, Pages: 40}
	lang := clientreport.Ukrainian
	conclude := func(now float64, partial string, issues ...overviewIssue) string {
		o := &siteOverview{Score: &now, Issues: issues, Partial: partial}
		fixes, _, starters := buildBoard(issues, nil)
		return o.conclusion(fixes, starters, o.forecast(fixes[:starters]), lang)
	}
	for want, got := range map[string]string{
		"Google не покаже категорію /torshery у пошуку. Почніть із цього: 2 правки піднімуть оцінку з 84 до 100.": conclude(score, "", titles, category),
		"1 правка підніме оцінку з 84 до 100.":                            conclude(score, "", titles),
		"Сайт у порядку. Лишилися покращення.":                            conclude(97, "", overviewIssue{ID: "title_wide", Key: "title_wide", Priority: issueLow, Points: 1, Count: 9, Pages: 9}),
		"1 правка підніме оцінку з 97 до 100.":                            conclude(97, "Перевірено не весь сайт.", overviewIssue{ID: "title_wide", Key: "title_wide", Priority: issueLow, Points: 1, Count: 9, Pages: 9}),
		"Серед перевірених сторінок проблем не знайдено.":                 conclude(100, ""),
		"Оцінити сайт не вдалося: жодна сторінка не відкрита для Google.": (&siteOverview{}).conclusion(nil, 0, nil, lang),
	} {
		if got != want {
			t.Errorf("«%s», очікується «%s»", got, want)
		}
	}
	if got := displayHost("xn--80aaxitdbjk.xn--j1amh, 12 адрес"); got != "магазин.укр, 12 адрес" && !strings.HasSuffix(got, ", 12 адрес") || strings.Contains(got, "xn--") {
		t.Errorf("домен: %s", got)
	}
	if got := lang.Date(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); got != "1 січня 2027" {
		t.Errorf("дата: %s", got)
	}
	lang = clientreport.English
	for want, got := range map[string]string{
		"Google will not show the category /torshery in search. Start with this: 2 fixes will raise the score from 84 to 100.": conclude(score, "", titles, category),
		"1 fix will raise the score from 84 to 100.": conclude(score, "", titles), "The site is in good shape. Only improvements are left.": conclude(97, "", overviewIssue{ID: "title_wide", Key: "title_wide", Priority: issueLow, Points: 1, Count: 9, Pages: 9}),
	} {
		if got != want {
			t.Errorf("«%s», очікується «%s»", got, want)
		}
	}
}

func TestStatusWordsAreUkrainianEverywhere(t *testing.T) {
	script, err := os.ReadFile("web/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for english, word := range statusWords {
		if !strings.Contains(string(script), english) || !strings.Contains(string(script), `"`+word+`"`) {
			t.Errorf("web/static/app.js не знає «%s» → «%s»", english, word)
		}
	}
	for key, want := range map[[2]string]string{{"title_status", "May truncate"}: "Може обрізатися", {"is_redirect", "true"}: "Так", {"scan_status", "redirect"}: "Редирект", {"title", "Missing"}: "Missing"} {
		if got := readableValue(key[0], key[1]); got != want {
			t.Errorf("%v: «%s», очікується «%s»", key, got, want)
		}
	}
}
