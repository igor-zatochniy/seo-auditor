//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestPageValuesGiveThePlanASecondOrder(t *testing.T) {
	site := auditTestSite(t, siteCrawlOptions{}, func(port func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/robots.txt":
				_, _ = io.WriteString(w, "User-agent: *\nAllow: /\n")
			case r.URL.Path == "/":
				links := `<a href="/best/">1</a><a href="/%D1%87%D0%B0%D0%B9">1</a><a href="/hop1">1</a>`
				for i := range 20 {
					links += `<a href="/page-` + strconv.Itoa(i) + `">1</a>`
				}
				htmlPage(w, "<title>Головна</title>", "<h1>Головна</h1>"+links)
			case r.URL.Path == "/best/": // найприбутковіша сторінка закрита від Google
				htmlPage(w, `<title>Найкраще</title><meta name="robots" content="noindex">`, "<h1>x</h1>")
			case r.URL.Path == "/чай":
				htmlPage(w, "<title>Чай</title>", "Без H1")
			case r.URL.Path == "/hop1":
				http.Redirect(w, r, "/hop2", http.StatusMovedPermanently)
			case r.URL.Path == "/hop2":
				http.Redirect(w, r, "/", http.StatusMovedPermanently)
			case strings.HasPrefix(r.URL.Path, "/page-"):
				htmlPage(w, "", "<h1>x</h1>") // без title
			default:
				http.NotFound(w, r)
			}
		}}
	})
	base := "http://site.test:" + site.port
	type answer struct {
		Overview json.RawMessage
		Values   *siteValues
	}
	read := func() answer {
		t.Helper()
		var a answer
		w := extensionAPI(t, site.app, http.MethodGet, "/api/audits/"+site.id+"/overview", nil)
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 {
			t.Fatalf("підсумок: %d %v %.300s", w.Code, err, w.Body)
		}
		return a
	}
	send := func(want int, basis, currency string, total float64, pages map[string]float64) string {
		t.Helper()
		list := []map[string]any{}
		for url, value := range pages {
			list = append(list, map[string]any{"url": url, "value": value})
		}
		w := extensionAPI(t, site.app, http.MethodPost, "/api/audits/"+site.id+"/values", map[string]any{"basis": basis, "currency": currency, "total": total, "pages": list})
		if w.Code != want {
			t.Fatalf("імпорт: %d, очікується %d: %s", w.Code, want, w.Body)
		}
		return w.Body.String()
	}

	before := read()
	if before.Values != nil {
		t.Fatalf("без імпорту цінності немає: %+v", before.Values)
	}
	// Адреси збігаються незалежно від www, протоколу, скісної риски й кодування.
	pages := map[string]float64{"https://www.site.test/best": 500, base + "/%D1%87%D0%B0%D0%B9/": 300, base + "/hop1": 100, base + "/page-3": 60, base + "/": 40, "https://other.test/": 999}
	for range 2 { // повторний імпорт нічого не додає
		if got := send(200, "money", "USD", 1000, pages); !strings.Contains(got, `"pages":5`) || !strings.Contains(got, `"skipped":1`) {
			t.Fatalf("відповідь: %s", got)
		}
	}
	after := read()
	if !bytes.Equal(before.Overview, after.Overview) {
		t.Error("імпорт не повинен змінювати знахідки й оцінку")
	}
	v := after.Values
	if v == nil || v.Basis != "money" || v.Currency != "USD" || v.Total != 1000 || v.Pages != 5 {
		t.Fatalf("цінність: %+v", v)
	}
	var overview siteOverview
	if err := json.Unmarshal(after.Overview, &overview); err != nil {
		t.Fatal(err)
	}
	byKey := func(key string) (*overviewIssue, issueValue) {
		t.Helper()
		for i := range overview.Issues {
			if overview.Issues[i].Key == key {
				return &overview.Issues[i], v.Issues[overview.Issues[i].ID]
			}
		}
		t.Fatalf("немає знахідки %s", key)
		return nil, issueValue{}
	}
	for key, want := range map[string]issueValue{"noindex": {Value: 500, Points: 25}, "h1_missing": {Value: 300}, "title_missing": {Value: 60}, "redirect_chain": {Value: 100}} {
		issue, got := byKey(key)
		if points := scoreWeight(issue.Key, issue.Priority) * want.Value / 1000; got.Value != want.Value || got.Points != points || want.Points != 0 && got.Points != want.Points {
			t.Errorf("%s: %+v, очікується цінність %v і %v балів", key, got, want.Value, points)
		}
	}
	if issue, got := byKey("security_headers"); got.Points != issue.Points || got.Value != 0 {
		t.Errorf("проблема всього сайту зберігає свої бали: %+v, %v", got, issue.Points)
	}
	if _, title := byKey("title_missing"); overview.Issues[0].Key != "title_missing" || title.Place == 1 {
		t.Errorf("за балами першим іде title, а не %s", overview.Issues[0].Key)
	}
	if _, best := byKey("noindex"); best.Place != 1 {
		t.Errorf("за грошима першою має бути закрита сторінка: %+v", v.Issues)
	}

	send(400, "money", "", 1000, pages)
	send(400, "clicks", "USD", 1000, pages)
	send(400, "money", "USD", 10, pages) // сума сайту менша за суму сторінок
	send(400, "money", "USD", 1000, map[string]float64{base + "/": -1})
	send(400, "money", "USD", 1000, map[string]float64{"https://other.test/": 5})
	if got := read().Values; got == nil || got.Pages != 5 {
		t.Errorf("відхилений імпорт не чіпає попередній: %+v", got)
	}
	// Без загальної суми її дають самі сторінки.
	send(200, "clicks", "", 0, map[string]float64{base + "/best/": 30, base + "/": 70})
	if got := read().Values; got == nil || got.Basis != "clicks" || got.Total != 100 || got.Pages != 2 {
		t.Errorf("новий імпорт замінює попередній: %+v", got)
	}
	if w := extensionAPI(t, site.app, http.MethodPost, "/api/audits/"+site.id+"/values/delete", map[string]any{}); w.Code != 200 {
		t.Fatalf("видалення: %d %s", w.Code, w.Body)
	}
	if got := read(); got.Values != nil || !bytes.Equal(before.Overview, got.Overview) {
		t.Errorf("після видалення план такий, як був: %+v", got.Values)
	}
}
