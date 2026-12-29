package main

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Цінність сторінок рахує інша програма, наприклад SEO Revenue Tracker: скільки
// кожна сторінка приносить із Google за звичайний місяць. Знахідок і оцінки це не
// змінює, план лише отримує другий порядок: важливість × частка цінності.

const (
	valueMaxPages = 50000
	valueMaxBytes = 16 << 20
	valueMaxKey   = 2000

	valueMoney  = "money"
	valueClicks = "clicks"
)

type issueValue struct {
	// Value — скільки приносять за місяць сторінки з цією проблемою.
	Value  float64 `json:"value"`
	Points float64 `json:"points"`
	Place  int     `json:"place"`
}

type siteValues struct {
	Basis      string                `json:"basis"`
	Currency   string                `json:"currency,omitempty"`
	Total      float64               `json:"total"`
	Pages      int                   `json:"pages"`
	ImportedAt time.Time             `json:"imported_at"`
	Issues     map[string]issueValue `json:"issues"`
}

// Рядки цих перевірок називають посилання або картинку, а не сторінку, яку треба змінити.
var valueLinkIssues = []string{"broken_links", "redirect_links", "images_alt", "images_empty_alt"}

// Частку цих проблем рахує вся вибірка, але вони називають конкретні втрачені сторінки.
var valuePageIssues = []string{"traffic_loss", "redirect_chain"}

var currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

func valueHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// valueKey — та сама сторінка для аудиту й для імпорту: без протоколу, www і
// скісної риски в кінці. Секретні параметри приховано так само, як у базі.
func valueKey(raw string) string {
	raw = redactURL(raw)
	host := valueHost(raw)
	if host == "" {
		return ""
	}
	return host + trimPagePath(addressPath(raw))
}

func trimPagePath(path string) string {
	path, query, found := strings.Cut(path, "?")
	path = strings.TrimRight(path, "/")
	if found {
		path += "?" + query
	}
	return path
}

func (s *webServer) registerValues(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/audits/{id}/values", s.importValues)
	mux.HandleFunc("POST /api/audits/{id}/values/delete", s.deleteValues)
}

// importValues замінює цінність сторінок цього сайту. Повторний імпорт нічого не додає.
func (s *webServer) importValues(w http.ResponseWriter, r *http.Request) {
	id, origin, ok := s.coverageSite(w, r, false)
	if !ok {
		return
	}
	var body struct {
		Basis    string  `json:"basis"`
		Currency string  `json:"currency"`
		Total    float64 `json:"total"`
		Pages    []struct {
			URL   string  `json:"url"`
			Value float64 `json:"value"`
		} `json:"pages"`
	}
	if !decodeWebJSON(w, r, valueMaxBytes, &body) {
		return
	}
	switch {
	case body.Basis != valueMoney && body.Basis != valueClicks, body.Basis == valueMoney && !currencyPattern.MatchString(body.Currency), body.Basis == valueClicks && body.Currency != "":
		writeWebError(w, 400, "invalid_values", "Вкажіть basis: money із кодом валюти або clicks без валюти")
		return
	case len(body.Pages) == 0 || len(body.Pages) > valueMaxPages:
		writeWebError(w, 400, "invalid_values", "Потрібно від 1 до 50000 сторінок")
		return
	}
	site, values, skipped, sum := valueHost(origin), map[string]float64{}, 0, 0.0
	for _, page := range body.Pages {
		if math.IsNaN(page.Value) || math.IsInf(page.Value, 0) || page.Value < 0 {
			writeWebError(w, 400, "invalid_values", "Цінність сторінки — число від 0")
			return
		}
		key := valueKey(page.URL)
		host, _, _ := strings.Cut(key, "/")
		host, _, _ = strings.Cut(host, "?")
		if key == "" || len(key) > valueMaxKey || host != site && !strings.HasSuffix(host, "."+site) {
			skipped++
			continue
		}
		values[key] += page.Value
		sum += page.Value
	}
	// Загальна сума може бути більшою: у ній є й сторінки, яких не передали.
	total := cmp.Or(body.Total, sum)
	if len(values) == 0 || !(sum > 0) || math.IsInf(sum, 0) || total < sum*(1-1e-6) {
		writeWebError(w, 400, "invalid_values", "Немає жодної сторінки цього сайту з цінністю, або сума за сайтом менша за суму сторінок")
		return
	}
	ctx := r.Context()
	overview, err := s.loadOverview(ctx, id)
	if err != nil {
		webOverviewError(w, err)
		return
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		webDBError(w, err)
		return
	}
	defer rollbackSiteTransaction(tx, s.cfg)
	if _, err = tx.Exec(ctx, `INSERT INTO site_value_imports(site_key,basis,currency,total,pages) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT(site_key) DO UPDATE SET basis=EXCLUDED.basis,currency=EXCLUDED.currency,total=EXCLUDED.total,pages=EXCLUDED.pages,imported_at=CURRENT_TIMESTAMP`,
		overview.SiteKey, body.Basis, body.Currency, total, len(values)); err != nil {
		webDBError(w, err)
		return
	}
	if _, err = tx.Exec(ctx, `DELETE FROM site_page_values WHERE site_key=$1`, overview.SiteKey); err != nil {
		webDBError(w, err)
		return
	}
	rows := make([][]any, 0, len(values))
	for key, value := range values {
		rows = append(rows, []any{overview.SiteKey, key, value})
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"site_page_values"}, []string{"site_key", "page_key", "value"}, pgx.CopyFromRows(rows)); err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, map[string]any{"pages": len(values), "skipped": skipped})
}

func (s *webServer) deleteValues(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.coverageSite(w, r, false)
	if !ok {
		return
	}
	overview, err := s.loadOverview(r.Context(), id)
	if err != nil {
		webOverviewError(w, err)
		return
	}
	if _, err = s.pool.Exec(r.Context(), `DELETE FROM site_value_imports WHERE site_key=$1`, overview.SiteKey); err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, map[string]any{"deleted": true})
}

// loadValues рахує цінність для кожної знахідки. Без імпорту повертає nil, і план лишається таким, як був.
func loadValues(ctx context.Context, q reportQuerier, id string, overview *siteOverview) (*siteValues, error) {
	result := &siteValues{Issues: map[string]issueValue{}}
	err := q.QueryRow(ctx, `SELECT basis,currency,total,pages,imported_at FROM site_value_imports WHERE site_key=$1`, overview.SiteKey).
		Scan(&result.Basis, &result.Currency, &result.Total, &result.Pages, &result.ImportedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT page_key,value FROM site_page_values WHERE site_key=$1`, overview.SiteKey)
	if err != nil {
		return nil, err
	}
	values := make(map[string]float64, result.Pages)
	var key string
	var value float64
	if _, err = pgx.ForEachRow(rows, []any{&key, &value}, func() error { values[key] = value; return nil }); err != nil {
		return nil, err
	}
	host, keys := valueHost(overview.Origin), map[int64]string{}
	for _, section := range overview.Sections {
		for _, page := range section.Pages {
			path := page.Path
			if strings.HasPrefix(path, "/") {
				path = host + path
			} // аудит кількох хостів зберігає хост разом з адресою
			keys[page.ID] = trimPagePath(strings.TrimPrefix(path, "www."))
		}
	}
	for i := range overview.Issues {
		issue := &overview.Issues[i]
		// Проблема всього сайту не має власних сторінок, тож зберігає звичайні бали.
		if issue.Site && !slices.Contains(valuePageIssues, issue.Key) {
			result.Issues[issue.ID] = issueValue{Points: issue.Points}
			continue
		}
		affected := map[string]bool{}
		for _, page := range issue.Targets {
			affected[keys[page]] = true
		}
		// Редиректів і закритих у robots.txt адрес на карті немає, вони є лише в рядках.
		if !slices.Contains(valueLinkIssues, issue.Key) {
			if err = visitValueRows(ctx, q, id, issue, func(raw string) { affected[valueKey(raw)] = true }); err != nil {
				return nil, err
			}
		}
		var entry issueValue
		for key := range affected {
			entry.Value += values[key]
		}
		entry.Points = issuePoints(issue.Key, issue.Priority, entry.Value/result.Total)
		result.Issues[issue.ID] = entry
	}
	result.rank(overview.Issues)
	return result, nil
}

// visitValueRows читає адреси знахідки. У підсумку лише перші рядки, решту
// беремо зі звіту, і лише коли сторінок на карті для цього замало.
func visitValueRows(ctx context.Context, q reportQuerier, id string, issue *overviewIssue, visit func(string)) error {
	if at := slices.IndexFunc(auditIssues, func(known auditIssue) bool { return known.Key == issue.Key }); at >= 0 && issue.Count > len(issue.Rows) && issue.Count > len(issue.Targets) {
		return visitIssueRows(ctx, q, id, auditIssues[at], func(row auditIssueRow) error {
			if row.Priority == issue.Priority {
				visit(row.URL)
			}
			return nil
		})
	}
	for _, row := range issue.Rows {
		visit(row.URL)
	}
	return nil
}

// rank ставить правки в порядок: спершу бали за цінністю, за рівних — важливість і звичайні бали.
func (v *siteValues) rank(issues []overviewIssue) {
	order := make([]*overviewIssue, len(issues))
	for i := range issues {
		order[i] = &issues[i]
	}
	slices.SortStableFunc(order, func(a, b *overviewIssue) int {
		return cmp.Or(cmp.Compare(v.Issues[b.ID].Points, v.Issues[a.ID].Points), cmp.Compare(scoreWeight(b.Key, b.Priority), scoreWeight(a.Key, a.Priority)), cmp.Compare(b.Points, a.Points))
	})
	for i, issue := range order {
		entry := v.Issues[issue.ID]
		entry.Place = i + 1
		v.Issues[issue.ID] = entry
	}
}
