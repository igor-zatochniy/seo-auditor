package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/igor-zatochniy/seo-auditor/internal/clientreport"
	"github.com/jackc/pgx/v5"
)

// Звіт для клієнта — PDF, який не соромно надіслати: оцінка, карта сайту, план правок
// мовою дії і контакт того, хто робив аудит.

const (
	maxAuthorName    = 80
	maxAuthorContact = 120
)

type reportAuthor struct {
	Name    string `json:"name"`
	Contact string `json:"contact"`
}

func (s *webServer) registerClientReport(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/report-author", s.readAuthor)
	mux.HandleFunc("POST /api/report-author", s.saveAuthor)
}

func loadAuthor(ctx context.Context, q reportQuerier) (reportAuthor, error) {
	var author reportAuthor
	err := q.QueryRow(ctx, `SELECT name,contact FROM report_author`).Scan(&author.Name, &author.Contact)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return author, err
}

func (s *webServer) readAuthor(w http.ResponseWriter, r *http.Request) {
	author, err := loadAuthor(r.Context(), s.pool)
	if err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, author)
}

func (s *webServer) saveAuthor(w http.ResponseWriter, r *http.Request) {
	var author reportAuthor
	if !decodeWebJSON(w, r, 4096, &author) {
		return
	}
	author.Name, author.Contact = strings.TrimSpace(author.Name), strings.TrimSpace(author.Contact)
	for _, field := range []struct {
		text  string
		limit int
	}{{author.Name, maxAuthorName}, {author.Contact, maxAuthorContact}} {
		if !utf8.ValidString(field.text) || utf8.RuneCountInString(field.text) > field.limit || strings.ContainsFunc(field.text, unicode.IsControl) {
			writeWebError(w, 400, "invalid_author", "Ім'я — до 80 символів, контакт — до 120, одним рядком")
			return
		}
	}
	if _, err := s.pool.Exec(r.Context(), `INSERT INTO report_author(name,contact) VALUES($1,$2) ON CONFLICT(only_one) DO UPDATE SET name=EXCLUDED.name,contact=EXCLUDED.contact,updated_at=CURRENT_TIMESTAMP`, author.Name, author.Contact); err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, author)
}

var ukrainianMonths = [...]string{"січня", "лютого", "березня", "квітня", "травня", "червня", "липня", "серпня", "вересня", "жовтня", "листопада", "грудня"}

func ukrainianDate(at time.Time) string {
	return strconv.Itoa(at.Day()) + " " + ukrainianMonths[at.Month()-1] + " " + strconv.Itoa(at.Year())
}

// reportPlan — усе, що показують звіти: підсумок, план без відкладеного й підпис.
type reportPlan struct {
	Overview *siteOverview
	Author   reportAuthor
	Site     string
	Date     string
	Fixes    []boardItem
	Reviews  []boardItem
	Starters int
	After    *float64
	Summary  string
	Values   *siteValues
}

func (s *webServer) loadReportPlan(ctx context.Context, id string) (*reportPlan, error) {
	overview, err := s.currentOverview(ctx, id)
	if err != nil {
		return nil, err
	}
	result := &reportPlan{Overview: overview, Site: displayHost(overview.Label)}
	var started time.Time
	if err = s.pool.QueryRow(ctx, `SELECT started_at FROM audit_runs WHERE id=$1`, id).Scan(&started); err != nil {
		return nil, err
	}
	result.Date = ukrainianDate(started.Local())
	if result.Author, err = loadAuthor(ctx, s.pool); err != nil {
		return nil, err
	}
	plan, err := loadPlan(ctx, s.pool, overview.SiteKey)
	if err != nil {
		return nil, err
	}
	ignored := map[string]bool{}
	for _, item := range plan {
		if item.State == planIgnored {
			ignored[item.ID] = true
		}
	}
	if result.Values, err = loadValues(ctx, s.pool, id, overview); err != nil {
		return nil, err
	}
	result.Fixes, result.Reviews, result.Starters = buildBoard(overview.Issues, ignored)
	result.After = overview.forecast(result.Fixes[:result.Starters])
	result.Summary = overview.conclusion(result.Fixes, result.Starters, result.After)
	return result, nil
}

// worth — скільки приносять сторінки цієї правки, якщо людина імпортувала цінність.
func (p *reportPlan) worth(item *boardItem) string {
	if p.Values == nil {
		return ""
	}
	value := 0.0
	for _, id := range item.IDs {
		value += p.Values.Issues[id].Value
	}
	if value < 1 {
		return ""
	}
	whole := int(math.Round(value))
	if p.Values.Basis == valueClicks {
		return clientreport.Count(whole, "клік", "кліки", "кліків") + " на місяць"
	}
	return clientreport.Number(whole) + " " + p.Values.Currency + " на місяць"
}

func (p *reportPlan) pdf() ([]byte, error) {
	report := clientreport.Report{Site: p.Site, Date: p.Date, Author: p.Author.Name, Contact: p.Author.Contact, Summary: p.Summary, Note: p.Overview.reportNote(),
		Score: p.Overview.Score, After: p.After, Pages: p.Overview.Checked, Starters: p.Starters}
	for _, list := range []struct {
		from []boardItem
		to   *[]clientreport.Fix
	}{{p.Fixes, &report.Fixes}, {p.Reviews, &report.Reviews}} {
		for i := range list.from {
			*list.to = append(*list.to, list.from[i].clientFix(p.worth(&list.from[i])))
		}
	}
	report.Tiles, report.Legend = p.Overview.reportTiles(p.Fixes)
	return report.PDF()
}

func (s *webServer) exportPDF(w http.ResponseWriter, r *http.Request, run webRun) {
	plan, err := s.loadReportPlan(r.Context(), run.ID)
	if err != nil {
		webOverviewError(w, err)
		return
	}
	content, err := plan.pdf()
	if err != nil {
		slog.Error("Не вдалося скласти звіт для клієнта", "run_id", run.ID, "error", sanitizeError(err))
		writeWebError(w, 500, "report_failed", "Не вдалося скласти звіт")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Length", fmt.Sprint(len(content)))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": exportName("seo-audit", plan.Overview.Origin, run.StartedAt.Local(), "pdf")}))
	_, _ = w.Write(content)
}

// reportHeadTemplate — однаковий початок HTML-звітів: сайт, дата, оцінка й висновок.
// Технічний номер аудиту стоїть у кінці, бо потрібен лише для пошуку в програмі.
func reportHeadTemplate() *template.Template {
	return template.Must(template.New("head").Funcs(template.FuncMap{"whole": func(score *float64) int { return clientreport.Whole(*score) },
		"pages": func(n int) string {
			return clientreport.Count(n, "сторінку", "сторінки", "сторінок")
		}, "fixes": func(n int) string { return clientreport.Count(n, "правки", "правок", "правок") }}).
		Parse(`<header class="report-head"><p class="muted">SEO-аудит · {{.Date}}</p><h1>{{.Site}}</h1><p class="muted">Перевірено {{pages .Overview.Checked}}{{with .Author.Name}} · {{.}}{{end}}{{with .Author.Contact}} · {{.}}{{end}}</p>
{{with .Overview.Score}}<p class="report-score"><strong>{{whole .}}</strong>{{if $.Rises}}<span aria-hidden="true">→</span><strong class="after">{{whole $.After}}</strong><span>після {{fixes $.Starters}}</span>{{else}}<span>зі 100</span>{{end}}</p>{{end}}
<p class="report-summary">{{.Summary}}</p></header>{{define "head-style"}}.report-head{margin:0 0 24px}.report-head h1{margin:2px 0 4px;font-size:30px;line-height:1.2}.report-head .muted{margin:0;color:#5d6b73}.report-score{display:flex;align-items:baseline;gap:12px;margin:14px 0 4px;color:#5d6b73}.report-score strong{font-size:56px;line-height:1;font-weight:600;color:#222b31}.report-score .after{font-size:38px;color:#256bbb}.report-summary{margin:8px 0 0;font-size:17px;font-weight:600}{{end}}`))
}

var reportFootTemplate = template.Must(template.New("foot").Parse(`<p class="muted"><small>Оцінку рахує програма SEO Auditor, це не оцінка Google. Номер аудиту в програмі: {{.ID}}.</small></p></main></body></html>`))

// Rises — чи є що обіцяти: після правок оцінка помітно вища.
func (p *reportPlan) Rises() bool {
	return p.Starters > 0 && p.After != nil && clientreport.Whole(*p.After) > clientreport.Whole(*p.Overview.Score)
}
