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
