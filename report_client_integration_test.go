//go:build integration

package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor/internal/geo"
	"github.com/jackc/pgx/v5"
)

func TestClientReportIsSignedAndStartsWithTheClosedCategory(t *testing.T) {
	site := auditTestSite(t, siteCrawlOptions{}, func(func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			words := "<p>" + strings.Repeat("світло метал "+r.URL.Path+" скло кабель ", 30) + "</p>"
			head := "<title>Сторінка " + r.URL.Path + "</title>"
			switch path := r.URL.Path; {
			case path == "/robots.txt":
				_, _ = w.Write([]byte("User-agent: PerplexityBot\nDisallow: /lampy/\n\nUser-agent: GPTBot\nDisallow: /\n"))
			case path == "/":
				htmlPage(w, head, `<h1>Магазин</h1><a href="/lampy/">Лампи</a><a href="/torshery/">Торшери</a>`+words)
			case path == "/lampy/", path == "/torshery/":
				if path == "/torshery/" {
					head += `<meta name="robots" content="noindex">`
				}
				var links string
				for _, name := range []string{"a", "b", "c", "d"} {
					links += `<a href="` + path + name + `">` + name + `</a>`
				}
				htmlPage(w, head, "<h1>Розділ "+path+"</h1>"+links+words)
			case strings.HasPrefix(path, "/lampy/"), strings.HasPrefix(path, "/torshery/"):
				htmlPage(w, head, "<h1>Товар "+path+"</h1><a href=\"/torshery/\">Торшери</a>"+words)
			default:
				http.NotFound(w, r)
			}
		}}
	})
	for _, bad := range []any{map[string]string{"name": strings.Repeat("я", 81)}, map[string]string{"contact": "a\nb"}} {
		if response := extensionAPI(t, site.app, http.MethodPost, "/api/report-author", bad); response.Code != http.StatusBadRequest {
			t.Fatalf("підпис %v: HTTP %d", bad, response.Code)
		}
	}
	// Без підпису звіт теж складається. Підпис один на базу, тому лишок попереднього тесту прибираємо.
	if _, err := site.app.pool.Exec(t.Context(), `DELETE FROM report_author`); err != nil {
		t.Fatal(err)
	}
	export := func(format string) (string, http.Header) {
		t.Helper()
		response := extensionAPI(t, site.app, http.MethodGet, "/api/audits/"+site.id+"/export/"+format, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d %s", format, response.Code, response.Body.String())
		}
		return response.Body.String(), response.Header()
	}
	if body, _ := export("pdf"); strings.Contains(body, "/URI (https://t.me/") {
		t.Fatal("у звіті є контакт, якого ніхто не вказував")
	}
	if response := extensionAPI(t, site.app, http.MethodPost, "/api/report-author", map[string]string{"name": " Олена <SEO> ", "contact": "@olena"}); response.Code != http.StatusOK {
		t.Fatalf("підпис: HTTP %d %s", response.Code, response.Body.String())
	}
	if response := extensionAPI(t, site.app, http.MethodGet, "/api/report-author", nil); !strings.Contains(response.Body.String(), "@olena") || strings.Contains(response.Body.String(), " Олена") {
		t.Fatalf("підпис не збережено: %s", response.Body.String())
	}
	body, header := export("pdf")
	if !bytes.HasPrefix([]byte(body), []byte("%PDF-")) || header.Get("Content-Type") != "application/pdf" || !strings.Contains(header.Get("Content-Disposition"), "seo-audit-site.test-") || !strings.Contains(body, "/URI (https://t.me/olena)") {
		t.Fatalf("PDF: %v", header)
	}
	body, header = export("pdf?lang=en")
	if !strings.Contains(body, "/Lang (en)") || !strings.Contains(header.Get("Content-Disposition"), "seo-audit-en-site.test-") {
		t.Fatalf("англійський PDF: %v", header)
	}
	if response := extensionAPI(t, site.app, http.MethodGet, "/api/audits/"+site.id+"/export/pdf?lang=de", nil); response.Code != http.StatusBadRequest {
		t.Fatalf("невідома мова: HTTP %d", response.Code)
	}
	for _, format := range []string{"issues-html", "html"} {
		page, _ := export(format)
		start := page[strings.Index(page, "<body>"):]
		start = start[:min(len(start), 1500)]
		for _, want := range []string{"<h1>site.test:" + site.port + "</h1>", "Олена &lt;SEO&gt; · @olena", "Google не покаже категорію /torshery/ у пошуку", "report-score"} {
			if !strings.Contains(start, want) {
				t.Errorf("%s: немає «%s» на початку: %s", format, want, start)
			}
		}
		if strings.Contains(start, site.id) || !strings.Contains(page, site.id) || strings.Contains(page, "truncat") {
			t.Errorf("%s: номер аудиту має стояти в кінці, а значення — українською", format)
		}
	}
	// Сторінка про AI-пошук: кого пускає robots.txt і на які запити немає сторінки.
	access := func() *aiAccess {
		t.Helper()
		var result *aiAccess
		if err := pgx.BeginFunc(t.Context(), site.app.pool, func(tx pgx.Tx) (err error) { result, err = loadAIAccess(t.Context(), tx, site.id); return err }); err != nil {
			t.Fatal(err)
		}
		return result
	}
	// Закрита від Google /torshery/ не рахується, тому сторінок 10: головна, /lampy/ і вісім товарів.
	before := access()
	if before == nil || before.Pages != 10 || len(before.Bots) != 4 || before.Bots[0].Open != 10 || before.Bots[1].Closed != 5 || before.Bots[1].Open != 5 || before.Bots[1].Sections[0].Text != "/lampy" || strings.Join(before.Training, ",") != "GPTBot" || before.Queries != nil {
		t.Fatalf("доступ ботів: %+v", before)
	}
	if _, err := site.app.createGEO(t.Context(), geo.Input{ID: newWebRunID(), SourceRunID: site.id, Domain: "site.test"}, []string{"розділ lampy", "доставка піци"}); err != nil {
		t.Fatal(err)
	}
	if queries := access().Queries; len(queries) != 2 || !strings.Contains(queries[0].Page, "/lampy/") || queries[1].Page != "" {
		t.Fatalf("запити: %+v", queries)
	}
	if body, _ = export("pdf"); !strings.HasPrefix(body, "%PDF-") {
		t.Fatal("звіт із запитами не склався")
	}
	// Першою в списку проблем стоїть та сама правка, що й у плані.
	page, _ := export("issues-html")
	if first := page[strings.Index(page, "<tbody>"):]; strings.Index(first, "#noindex") < 0 || strings.Index(first, "#noindex") > 300 {
		t.Errorf("порядок списку: %s", first[:min(len(first), 600)])
	}
}
