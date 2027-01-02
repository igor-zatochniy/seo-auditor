package clientreport

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sampleReport(fixes int) Report {
	score, after := 56.0, 98.0
	report := Report{Site: "магазин.укр", Date: "1 січня 2027", Author: "Олена Коваль, SEO", Contact: "t.me/example", Summary: "Висновок.", Note: "Примітка.",
		Score: &score, After: &after, Pages: 300, Starters: fixes, Legend: Legend{High: 40, Good: 260}}
	for range fixes {
		fix := Fix{Act: "Прибрати посилання на неіснуючі сторінки", Why: "Чому це важливо для сайту 😀.", Fix: strings.Repeat("Довге пояснення, що саме зробити. ", 8), Found: "/a → 404", Want: "HTTP 200", Where: "40 сторінок", Count: 40, Points: 3.5}
		for row := range 8 {
			fix.Addresses = append(fix.Addresses, fmt.Sprintf("https://example.com/каталог/(товар)-%d?a=1", row))
		}
		report.Fixes = append(report.Fixes, fix)
	}
	if fixes > 0 {
		report.Fixes[0].Snippet = &Snippet{URL: "https://example.com/a/b", Shown: "Видно у видачі", Cut: " а це ні", Note: "Виділене не поміститься."}
	}
	report.Fixes = append(report.Fixes, Fix{Act: "Описати картинки", Where: "2 сторінки", Points: 0.01})
	report.Reviews = []Fix{{Act: "Перевірити noindex", Where: "3 сторінки"}}
	for i := range 260 {
		report.Tiles = append(report.Tiles, Tile{Tone: []Tone{ToneGood, ToneHigh, ToneMedium, ToneLow}[i%4], Share: float64(i%3) / 2})
	}
	return report
}

// readPDF перевіряє таблицю об'єктів і повертає розпаковані потоки.
func readPDF(t *testing.T, content []byte) string {
	t.Helper()
	start := bytes.LastIndex(content, []byte("startxref\n"))
	if !bytes.HasPrefix(content, []byte("%PDF-1.7\n")) || start < 0 || !bytes.HasSuffix(content, []byte("%%EOF\n")) {
		t.Fatal("це не PDF")
	}
	table, err := strconv.Atoi(strings.TrimSpace(string(content[start+10 : len(content)-6])))
	if err != nil || !bytes.HasPrefix(content[table:], []byte("xref\n0 ")) {
		t.Fatalf("startxref: %v", err)
	}
	for i, entry := range regexp.MustCompile(`(\d{10}) 00000 n `).FindAllSubmatch(content[table:start], -1) {
		if offset, _ := strconv.Atoi(string(entry[1])); !bytes.HasPrefix(content[offset:], []byte(strconv.Itoa(i+1)+" 0 obj\n")) {
			t.Fatalf("об'єкта %d немає за адресою %d", i+1, offset)
		}
	}
	var streams strings.Builder
	for _, match := range regexp.MustCompile(`/Length (\d+) /Filter /FlateDecode [^\n]*>>\nstream\n`).FindAllSubmatchIndex(content, -1) {
		length, _ := strconv.Atoi(string(content[match[2]:match[3]]))
		reader, err := zlib.NewReader(bytes.NewReader(content[match[1] : match[1]+length]))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(raw, []byte{0, 1, 0, 0}) { // не шрифт
			streams.Write(raw)
		}
	}
	return streams.String()
}

func TestReportPDF(t *testing.T) {
	pages := regexp.MustCompile(`/Type /Page /Parent`)
	for _, fixes := range []int{0, 1, 12} {
		content, err := sampleReport(fixes).PDF()
		if err != nil {
			t.Fatal(err)
		}
		count := len(pages.FindAll(content, -1))
		if count < 2 || count > 2+(fixes+1)/2 || len(content) > 400_000 {
			t.Errorf("правок %d: сторінок %d, байтів %d", fixes, count, len(content))
		}
		// Контакт є на кожній сторінці, а в кінці ще раз, якщо лишилося місце.
		if links := bytes.Count(content, []byte("/URI (https://t.me/example)")); links != count && links != count+1 {
			t.Errorf("контакт стоїть %d разів на %d сторінках", links, count)
		}
		if fixes > 0 && !bytes.Contains(content, []byte("/URI (https://example.com/%D0%BA%D0%B0%D1%82%D0%B0%D0%BB%D0%BE%D0%B3/%28")) {
			t.Error("адреси не є посиланнями")
		}
		if text := readPDF(t, content); !strings.Contains(text, "<0441>") || !strings.Contains(text, "] TJ ET") {
			t.Error("у тексті не можна шукати")
		}
	}
}

func TestReportInEnglish(t *testing.T) {
	ukrainian, english := sampleReport(3), sampleReport(3)
	english.Language = English
	for _, report := range []struct {
		data  Report
		lang  string
		title string
	}{{ukrainian, "/Lang (uk-UA)", "SEO-аудит: магазин.укр, 1 січня 2027"}, {english, "/Lang (en)", "SEO audit: магазин.укр, 1 січня 2027"}} {
		content, err := report.data.PDF()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(content, []byte(report.lang)) || !bytes.Contains(content, []byte(pdfString(report.title))) {
			t.Errorf("немає %s або назви «%s»", report.lang, report.title)
		}
	}
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	for want, got := range map[string]string{
		"2 січня 2027": Ukrainian.Date(day), "2 January 2027": English.Date(day), "1" + nbsp + "484 сторінки": Ukrainian.Count(1484, Page), "1,484 pages": English.Count(1484, Page),
		"1 page": English.Count(1, Page), "21 pages": English.Count(21, Page), "+6,1": Ukrainian.Gain(6.13), "+6.1": English.Gain(6.13), "<0.1": English.Gain(0.01),
	} {
		if got != want {
			t.Errorf("«%s», очікується «%s»", got, want)
		}
	}
}

func TestAISearchPage(t *testing.T) {
	pages := regexp.MustCompile(`/Type /Page /Parent`)
	count := func(report Report) (int, []byte) {
		t.Helper()
		content, err := report.PDF()
		if err != nil {
			t.Fatal(err)
		}
		return len(pages.FindAll(content, -1)), content
	}
	report := sampleReport(0)
	before, _ := count(report)
	report.AI = &AISearch{Summary: "Закрито для: Perplexity.", Notes: []string{"Примітка"}, Bots: []AIBot{{Service: "ChatGPT", Token: "OAI-SearchBot", Access: AccessOpen}, {Service: "Perplexity", Token: "PerplexityBot", Access: AccessPartly, Detail: "Закрито 3 сторінки"},
		{Service: "Claude", Token: "Claude-SearchBot", Access: AccessUnknown}, {Service: "Google", Token: "Googlebot", Access: AccessClosed}}}
	for i := range 40 {
		report.AI.Queries = append(report.AI.Queries, AIQuery{Text: strings.Repeat("довгий запит ", 9)}, AIQuery{Text: "запит", Page: fmt.Sprintf("https://example.com/blog/%d", i)})
	}
	// Розділ стає в кінець плану і займає щонайбільше ще одну сторінку, хоч би скільки було запитів.
	after, content := count(report)
	if after < before || after > before+1 {
		t.Errorf("сторінок було %d, стало %d", before, after)
	}
	if links := bytes.Count(content, []byte("/URI (https://example.com/blog/")); links < 2 || links > maxCoveredQueries {
		t.Errorf("посилань на сторінки: %d", links)
	}
	// Без правок розділ не стає на першу сторінку.
	report.Fixes, report.Reviews, report.AI.Queries = nil, nil, report.AI.Queries[:6]
	if alone, _ := count(report); alone != 2 {
		t.Errorf("сторінок без правок: %d", alone)
	}
}

func TestReportWithoutScoreOrContact(t *testing.T) {
	report := sampleReport(0)
	report.Score, report.After, report.Fixes, report.Reviews, report.Tiles, report.Author, report.Contact = nil, nil, nil, nil, nil, "", ""
	content, err := report.PDF()
	if err != nil {
		t.Fatal(err)
	}
	if readPDF(t, content); bytes.Contains(content, []byte("/URI")) {
		t.Error("зайві посилання")
	}
}

func TestContactBecomesALink(t *testing.T) {
	for contact, want := range map[string]string{
		"@olena": "https://t.me/olena", "t.me/olena": "https://t.me/olena", "https://olena.example/seo": "https://olena.example/seo", "olena@example.com": "mailto:olena@example.com",
		"+38 (067) 123-45-67": "tel:+380671234567", "Київ, вул. Садова 1": "", "@": "", "a@b@c": "", "javascript:alert(1)": "",
	} {
		if got := contactLink(contact); got != want {
			t.Errorf("%q → %q, очікується %q", contact, got, want)
		}
	}
}
