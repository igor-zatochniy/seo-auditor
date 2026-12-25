package structureddata

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func issueCodes(report *Report) map[string]bool {
	result := map[string]bool{}
	for _, issue := range report.Issues {
		result[issue.Code] = true
	}
	return result
}

func TestDiagnosticsSyntaxPropertiesAndEscaping(t *testing.T) {
	c := NewCollector()
	c.AddBlock([]byte(`{"@type":"Product","name":"&amp;quot;Sample&amp;quot;"}`))
	c.AddBlock([]byte(`{"@type":`))
	r := c.Result("https://example.com/")
	codes := issueCodes(r)
	if r.Blocks != 2 || r.ValidBlocks != 1 || !codes["possible_overescaping"] || !codes["product_snippet_properties"] || !codes["invalid_json"] {
		t.Fatalf("unexpected report: %+v", r)
	}
	if r.Issues[len(r.Issues)-1].Offset == 0 {
		t.Fatal("syntax offset missing")
	}
}

func TestDiagnosticsCrossBlockReferencesAndConflicts(t *testing.T) {
	c := NewCollector()
	c.AddBlock([]byte(`{"@type":"Article","author":{"@id":"#person"},"publisher":{"@id":"#missing"}}`))
	c.AddBlock([]byte(`{"@type":"Person","@id":"#person","name":"Author"}`))
	c.AddBlock([]byte(`{"@type":"Organization","@id":"#person","name":"Other"}`))
	r := c.Result("https://example.com/page")
	count := 0
	for _, issue := range r.Issues {
		if issue.Code == "unresolved_local_id" {
			count++
		}
	}
	if count != 1 || !issueCodes(r)["conflicting_id"] {
		t.Fatalf("unexpected report: %+v", r)
	}
}

func TestNodesWithOneIDAreOneEntity(t *testing.T) {
	const page = "https://example.com/blog/post"
	for name, test := range map[string]struct {
		blocks []string
		want   []string // «код: шлях: повідомлення»
	}{
		"FAQPage, MedicalWebPage і mainEntityOfPage — та сама сторінка": {blocks: []string{
			`{"@type":"MedicalWebPage","@id":"` + page + `","name":"Сторінка"}`,
			`{"@type":"FAQPage","@id":"` + page + `"}`,
			`{"@type":"BlogPosting","@id":"` + page + `","name":"Стаття","headline":"Стаття","author":"А","datePublished":"2026-01-01","image":"/a.jpg","mainEntityOfPage":{"@type":"WebPage","@id":"` + page + `"}}`}},
		"клініка уточнює організацію": {blocks: []string{
			`{"@type":["Organization","Brand"],"@id":"#org","name":"Клініка","url":"/"}`, `{"@type":"Dentist","@id":"#org","name":" клініка "}`,
			`{"@type":"CustomType","@id":"#org"}`}},
		"сайт і організація — різні сутності": {blocks: []string{
			`{"@type":"WebSite","@id":"#main","name":"Сайт"}`, `{"@type":"Organization","@id":"#main","name":"Компанія","url":"/"}`, `{"@type":"WebSite","@id":"#main","name":"Сайт"}`},
			want: []string{"conflicting_id: $.@id: Один @id у різних сутностей: WebSite (блок 1) і Organization (блок 2)"}},
		"дві назви однієї організації": {blocks: []string{
			`{"@type":"Organization","@id":"#org","name":"Люмі-Дент","url":"/"}`, `{"@type":"Article","headline":"А","author":"А","datePublished":"2026-01-01","image":"/a.jpg","publisher":{"@type":"Organization","@id":"#org","name":"Lumi-Dent"}}`},
			want: []string{"conflicting_id: $.publisher.@id: Один @id має різні назви: Organization, блоки 1 і 2"}},
		"посилання з типом — не порожній опис": {blocks: []string{
			`{"@graph":[{"@type":"WebPage","@id":"#page","breadcrumb":{"@type":"BreadcrumbList","@id":"#crumbs"},"publisher":{"@type":"Organization","@id":"#org"},"about":{"@type":"Product","@id":"#gone"}},
				{"@type":"BreadcrumbList","@id":"#crumbs","itemListElement":[{"@type":"ListItem","position":1},{"@type":"ListItem","position":2}]},
				{"@type":"Organization","@id":"#org","name":"Компанія","url":"/"}]}`},
			want: []string{"unresolved_local_id: $.@graph[0].about.@id: Посилання @id на сутність цієї сторінки не знайдено у зібраних блоках"}},
		"товар описано у двох блоках": {blocks: []string{
			`{"@type":"Product","@id":"#product","name":"Чай"}`, `{"@type":"Product","@id":"#product","offers":{"@type":"Offer","price":"10"}}`}},
		"товар без ціни й назви": {blocks: []string{`{"@type":"Product","@id":"#product","sku":"1"}`},
			want: []string{"missing_name: $.name: Для Product snippets потрібна назва товару", "product_snippet_properties: $: Для Product snippets потрібне offers, review або aggregateRating; це не перевірка merchant listings"}},
		"адреса потрібна лише самій організації": {blocks: []string{
			`{"@graph":[{"@type":"Organization","name":"Компанія","memberOf":[{"@type":"Organization","name":"Асоціація"}],"subOrganization":{"@type":"Organization"}}]}`},
			want: []string{"missing_url: $.@graph[0].url: Для визначення організації рекомендовано url", "missing_name: $.@graph[0].subOrganization.name: Для визначення організації рекомендовано name"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewCollector()
			for _, block := range test.blocks {
				c.AddBlock([]byte(block))
			}
			var got []string
			for _, issue := range c.Result(page).Issues {
				got = append(got, issue.Code+": "+issue.Path+": "+issue.Message)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("застереження:\n%s\nочікується:\n%s", strings.Join(got, "\n"), strings.Join(test.want, "\n"))
			}
		})
	}
	c := NewCollector()
	c.AddBlock([]byte(`{"@type":"Product","@id":"#product","name":"Чай","brand":{"@type":"Product","@id":"#other"}}`))
	c.AddBlock([]byte(`{"@type":"Product","@id":"#product","offers":{"@type":"Offer","price":"10","availability":"InStock"}}`))
	if p := c.Result(page).Products; p.Count != 1 || p.WithPrice != 1 || *p.WithAvailability != 1 {
		t.Fatalf("товар із двох блоків: %+v", p)
	}
}

func TestDiagnosticsNeverPersistExternalValues(t *testing.T) {
	c := NewCollector()
	c.AddBlock([]byte(`{"@type":"Product","name":"https://example.com/?token=private-fixture","https://private.example/?token=secret":{"@id":"#missing"}}`))
	r := c.Result("https://example.com/")
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-fixture") || strings.Contains(string(encoded), "private.example") {
		t.Fatalf("external data leaked: %s", encoded)
	}
}

func TestDiagnosticsLimitsAndIncompleteReferences(t *testing.T) {
	c := NewCollector()
	c.AddBlock([]byte(`{"author":{"@id":"#missing"}}`))
	c.Incomplete()
	for range 100 {
		c.AddBlock([]byte(`{"@type":"Article"}`))
	}
	r := c.Result("https://example.com/")
	if r.Complete || len(r.Issues) > MaxIssues || issueCodes(r)["unresolved_local_id"] {
		t.Fatalf("invalid bounded report: %+v", r)
	}
}

func TestNoJSONLDIsNotAnError(t *testing.T) {
	r := NewCollector().Result("https://example.com/")
	if r.Blocks != 0 || len(r.Issues) != 0 || !r.Complete {
		t.Fatalf("unexpected absent report: %+v", r)
	}
}

func TestBreadcrumbPositionMayBeText(t *testing.T) {
	for position, wrong := range map[string]bool{`1`: false, `"1"`: false, `" 12 "`: false, `0`: true, `"0"`: true, `1.5`: true, `"перший"`: true, `null`: true} {
		c := NewCollector()
		c.AddBlock([]byte(`{"@type":"BreadcrumbList","itemListElement":[{"@type":"ListItem","position":` + position + `,"name":"A"},{"@type":"ListItem","position":2,"name":"B"}]}`))
		if got := issueCodes(c.Result("https://example.com/"))["invalid_position"]; got != wrong {
			t.Errorf("position %s: помилка=%v, очікується %v", position, got, wrong)
		}
	}
}
