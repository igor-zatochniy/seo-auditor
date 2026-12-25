package seo

import (
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func parseHeadFixture(t *testing.T, address, body string) Data {
	t.Helper()
	data, err := ParsePageWithLinks(&http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Body: io.NopCloser(strings.NewReader(body))}, address, 1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const headMetadata = `<title>Назва</title>
<meta name="description" content="Опис"><link rel="canonical" href="/page"><meta name="robots" content="index">
<link rel="alternate" hreflang="uk" href="/uk">`

func TestHeadBreakNamesElementLineAndLostTags(t *testing.T) {
	all := []string{"Title", "Description", "Canonical", "Robots", "Hreflang"}
	for name, test := range map[string]struct {
		html, element string
		line          int
		lost          []string
	}{
		"div":              {"<!doctype html>\n<html><head>\n<meta charset=utf-8>\n<div>\n</div>" + headMetadata + "</head><body>x</body></html>", "<div>", 4, all},
		"iframe":           {"<html><head><title>Назва</title><iframe src=x></iframe><link rel=canonical href=/page></head><body>x</body></html>", "<iframe>", 1, []string{"Canonical"}},
		"img after all":    {"<html><head>" + headMetadata + "<img src=x></head><body>x</body></html>", "<img>", 3, nil},
		"text":             {"<html><head>\n\n  Warning: include()\n" + headMetadata + "</head><body>x</body></html>", "текст «Warning: include()»", 3, all},
		"BOM inside":       {"<html><head>\ufeff" + headMetadata + "</head><body>x</body></html>", "невидимий символ BOM (U+FEFF)", 1, all},
		"nbsp":             {"<html><head>&nbsp;" + headMetadata + "</head><body>x</body></html>", "невидимий символ або нерозривний пробіл", 1, all},
		"before doctype":   {"Notice<!doctype html><html><head>" + headMetadata + "</head><body>x</body></html>", "текст «Notice»", 1, all},
		"unclosed head":    {"<html><p>x</p><link rel=canonical href=/page>", "<p>", 1, []string{"Canonical"}},
		"svg title is not": {"<html><head><title>Назва</title><svg><title>іконка</title></svg></head><body>x</body></html>", "<svg>", 1, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := parseHeadFixture(t, "https://site.test/page", test.html).Checks.HeadBreak
			if got == nil || got.Element != test.element || got.Line != test.line || !reflect.DeepEqual(got.Lost, test.lost) {
				t.Fatalf("отримано %+v, очікується %+v", got, test)
			}
		})
	}
}

func TestHealthyHeadIsNotBroken(t *testing.T) {
	for name, html := range map[string]string{
		"BOM at start":      "\ufeff<!doctype html><html><head>" + headMetadata + "</head><body><div>x</div></body></html>",
		"comments, scripts": "<!-- a --><html><head><!-- <div> --><script>document.write('<div>')</script><style>div{}</style><noscript><img src=x></noscript><template><div></div></template><base href=/>" + headMetadata + "</head><body>x</body></html>",
		"no head tags":      "<!doctype html>" + headMetadata + "<p>x</p><svg><title>іконка</title></svg>",
		"no closing head":   "<html><head>" + headMetadata + "<body><div>x</div><title>y</title></body></html>",
		"after head":        "<html><head>" + headMetadata + "</head><div>x</div><link rel=alternate hreflang=de href=/de></html>",
	} {
		t.Run(name, func(t *testing.T) {
			data := parseHeadFixture(t, "https://site.test/page", html)
			if data.Checks.HeadBreak != nil || data.Title != "Назва" || !data.IsSelfCanonical {
				t.Fatalf("хибний розрив: %+v title=%q", data.Checks.HeadBreak, data.Title)
			}
		})
	}
}

func TestCanonicalsCompareResolvedAddresses(t *testing.T) {
	for name, test := range map[string]struct {
		links  string
		count  int
		differ bool
		urls   []string
	}{
		"different": {`<link rel="canonical" href="https://site.test/page"><link rel="canonical" href="https://site.test/other">`, 2, true, []string{"https://site.test/page", "https://site.test/other"}},
		"same":      {`<link rel="canonical" href="https://site.test/page"><link rel="canonical" href="/page"><link rel="CANONICAL" href="HTTPS://SITE.TEST:443/page#a">`, 3, false, []string{"https://site.test/page"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := parseHeadFixture(t, "https://site.test/page", "<html><head><title>x</title>"+test.links+"</head><body>x</body></html>").Checks.Canonicals
			if got == nil || got.Count != test.count || got.Differ != test.differ || !reflect.DeepEqual(got.URLs, test.urls) {
				t.Fatalf("отримано %+v", got)
			}
		})
	}
	for _, html := range []string{`<head><link rel="canonical" href="/page"></head>`, `<head><link rel="canonical" href="/page"></head><body><link rel="canonical" href="/other">`, `<head><title>x</title></head>`} {
		if got := parseHeadFixture(t, "https://site.test/page", html).Checks.Canonicals; got != nil {
			t.Fatalf("%s: зайвий конфлікт %+v", html, got)
		}
	}
}

func TestSplitPagination(t *testing.T) {
	for address, want := range map[string]struct {
		page  int
		first string
	}{
		"https://s.test/catalog/page/2/":           {2, "https://s.test/catalog/"},
		"https://s.test/catalog/page-14":           {14, "https://s.test/catalog/"},
		"https://s.test/catalog/filter/page=3/":    {3, "https://s.test/catalog/"},
		"https://s.test/c80004/page=2/":            {2, "https://s.test/c80004/"},
		"https://s.test/catalog?sort=price&page=2": {2, "https://s.test/catalog?sort=price"},
		"https://s.test/catalog/?PAGEN_1=5":        {5, "https://s.test/catalog/"},
		"https://s.test/de/referenzen/pag_7":       {7, "https://s.test/de/referenzen/"},
		"https://s.test/blog/seite/3":              {3, "https://s.test/blog/"},
		"https://s.test/novice/stran-4/":           {4, "https://s.test/novice/"},
		"https://s.test/aktualnosci/strona/2":      {2, "https://s.test/aktualnosci/"},
		"https://s.test/?paged=1":                  {1, "https://s.test/"},
		"https://s.test/x?current_page=60&t=All":   {60, "https://s.test/x?t=All"},
		"https://s.test/x?pageNumber=2":            {2, "https://s.test/x"},
		"https://s.test/x?homepage=2":              {0, "https://s.test/x?homepage=2"},
		"https://s.test/landing-page/2-in-1":       {0, "https://s.test/landing-page/2-in-1"},
		"https://s.test/item?page_id=12":           {0, "https://s.test/item?page_id=12"},
		"https://s.test/product/2/":                {0, "https://s.test/product/2/"},
		"https://s.test/x?page=about":              {0, "https://s.test/x?page=about"},
	} {
		u, _ := url.Parse(address)
		if page, first := SplitPagination(u); page != want.page || first.String() != want.first {
			t.Errorf("%s: сторінка %d, перша %s", address, page, first)
		}
	}
}

func TestPaginationCanonicalToFirst(t *testing.T) {
	for _, test := range []struct {
		address, canonical string
		page               int
		first              bool
	}{
		{"https://s.test/catalog/page/2/", "/catalog/", 2, true},
		{"https://s.test/catalog/page/2/", "https://s.test/catalog", 2, true},
		{"https://s.test/catalog?page=2", "/catalog?page=1", 2, true},
		{"https://s.test/catalog?page=2", "/catalog?page=2", 2, false},
		{"https://s.test/catalog?page=3", "/catalog?page=2", 3, false},
		{"https://s.test/catalog?page=2", "/catalog/all", 2, false},
		{"https://s.test/catalog?page=2", "", 2, false},
		{"https://s.test/catalog?page=1", "/catalog", 0, false},
	} {
		link := ""
		if test.canonical != "" {
			link = `<link rel="canonical" href="` + test.canonical + `">`
		}
		got := parseHeadFixture(t, test.address, "<html><head><title>x</title>"+link+"</head><body>x</body></html>").Checks.Pagination
		if test.page == 0 {
			if got != nil {
				t.Errorf("%s: перша сторінка не є пагінацією: %+v", test.address, got)
			}
			continue
		}
		if got == nil || got.Page != test.page || got.CanonicalToFirst != test.first {
			t.Errorf("%s → %s: %+v", test.address, test.canonical, got)
		}
	}
}
