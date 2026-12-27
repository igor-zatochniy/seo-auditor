package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	comparableShare = 0.9 // менший попередній аудит не доводить, що проблема нова
	sinceExamples   = 50
	goneShare       = 0.5 // з такої частки зниклих сторінок правка — саме про них
)

// auditSince — що змінилося від попереднього аудиту того самого сайту.
type auditSince struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Score  *float64  `json:"score"`
	Closed int       `json:"closed"`
	// Fresh — серйозні проблеми з рядками, яких минулого разу не було: правка → скільки їх.
	Fresh map[string]int `json:"fresh"`
	Gone  *goneAddresses `json:"gone,omitempty"`
}

// goneAddresses — сторінки, які минулого разу відкривалися, а тепер відповідають
// помилкою. Одну причину видно в кількох перевірках, тому Issues зводить їх разом.
type goneAddresses struct {
	Count   int           `json:"count"`
	Rows    []overviewRow `json:"rows"`
	Issues  []string      `json:"issues"`
	Sitemap bool          `json:"sitemap,omitempty"`
	// Linked — скільки сторінок посилається на найпомітнішу з них.
	Linked int `json:"linked,omitempty"`
}

func (o *siteOverview) pagesByPath() map[string]overviewPage {
	pages := map[string]overviewPage{}
	for _, section := range o.Sections {
		for _, page := range section.Pages {
			pages[page.Path] = page
		}
	}
	return pages
}

func (o *siteOverview) unknown(key string) string {
	for _, check := range o.Unknown {
		if check.Key == key {
			return check.State
		}
	}
	return ""
}

func (i *overviewIssue) serious() bool {
	return !i.Review && (i.Priority == issueCritical || i.Priority == issueHigh)
}

// freshRows рахує рядки проблеми, яких не було в попередньому аудиті. Те, чого
// попередній аудит не перевіряв, новим не називаємо.
func freshRows(issue *overviewIssue, before, after *siteOverview, had map[string]overviewPage, paths map[int64]string) int {
	if before.unknown(issue.Key) == checkInsufficient {
		return 0
	}
	alike := float64(before.Checked) >= comparableShare*float64(after.Checked)
	same := func(yes func(*overviewIssue)) {
		for i := range before.Issues {
			if before.Issues[i].Key == issue.Key && before.Issues[i].serious() {
				yes(&before.Issues[i])
			}
		}
	}
	if len(issue.Keys) == 0 {
		known := map[string]bool{}
		_, beforePaths := before.mainPages()
		same(func(old *overviewIssue) {
			for _, page := range old.Targets {
				known[beforePaths[page]] = true
			}
		})
		fresh := 0
		for _, page := range issue.Targets {
			path := paths[page]
			if _, seen := had[path]; !known[path] && (seen || alike && before.Partial == "") {
				fresh++
			}
		}
		return fresh
	}
	if !alike || before.unknown(issue.Key) != "" || before.FilesPartial && strings.HasPrefix(issue.Key, "broken_") {
		return 0
	}
	known, fresh, closed := map[uint32]bool{}, 0, 0
	same(func(old *overviewIssue) {
		for _, key := range old.Keys {
			known[key] = true
		}
	})
	now := map[uint32]bool{}
	for _, key := range issue.Keys {
		now[key] = true
		if !known[key] {
			fresh++
		}
	}
	for key := range known {
		if !now[key] {
			closed++
		}
	}
	// Рядок із трохи іншим доказом — не нова проблема.
	return max(0, fresh-closed)
}

func compareWithPrevious(before, after *siteOverview) *auditSince {
	since := &auditSince{Score: before.Score, Closed: diffOverviews(before, after).Closed, Fresh: map[string]int{}}
	had := before.pagesByPath()
	_, paths := after.mainPages()
	for i := range after.Issues {
		if issue := &after.Issues[i]; issue.serious() {
			if n := freshRows(issue, before, after, had, paths); n > 0 {
				since.Fresh[issue.ID] = n
			}
		}
	}
	gone := &goneAddresses{Issues: []string{}}
	missing := map[int64]bool{}
	for _, section := range after.Sections {
		for _, page := range section.Pages {
			if old, seen := had[page.Path]; seen && old.Main && old.Code == 200 && page.Code >= 400 {
				missing[page.ID] = true
			}
		}
	}
	if gone.Count = len(missing); gone.Count == 0 {
		return since
	}
	listed := map[int64]bool{}
	for i := range after.Issues {
		issue := &after.Issues[i]
		if issue.Review || !slices.Contains([]string{"broken_links", "http_4xx", "http_5xx", "sitemap_errors", "traffic_loss"}, issue.Key) {
			continue
		}
		found := 0
		for _, row := range issue.Rows {
			if !missing[row.Page] {
				continue
			}
			found++
			if issue.Key == "broken_links" {
				gone.Linked = max(gone.Linked, evidenceNumber(row.Found, linkCount))
			}
			gone.Sitemap = gone.Sitemap || issue.Key == "sitemap_errors"
			if !listed[row.Page] && len(gone.Rows) < sinceExamples {
				listed[row.Page] = true
				gone.Rows = append(gone.Rows, overviewRow{Page: row.Page, URL: row.URL, HTTP: row.HTTP})
			}
		}
		if found > 0 && float64(found) >= goneShare*float64(len(issue.Rows)) {
			gone.Issues = append(gone.Issues, issue.ID)
		}
	}
	if len(gone.Issues) > 0 {
		since.Gone = gone
	}
	return since
}

// news — правки, за якими видно, що на сайті з'явилося нове.
func (s *auditSince) news() []string {
	ids := []string{}
	if s == nil {
		return ids
	}
	for id := range s.Fresh {
		ids = append(ids, id)
	}
	if s.Gone != nil {
		ids = append(ids, s.Gone.Issues...)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// sincePrevious порівнює підсумок із попереднім завершеним аудитом цього сайту.
func (s *webServer) sincePrevious(ctx context.Context, id string, overview *siteOverview) (*auditSince, error) {
	var previous string
	var at time.Time
	err := s.pool.QueryRow(ctx, `SELECT o.run_id::TEXT,a.started_at FROM audit_overviews o JOIN audit_runs a ON a.id=o.run_id
		WHERE o.site_key=$1 AND a.started_at<(SELECT started_at FROM audit_runs WHERE id=$2) AND a.status IN ('completed','completed_with_errors')
		 AND NOT EXISTS(SELECT 1 FROM audit_rechecks c WHERE c.run_id=a.id) ORDER BY a.started_at DESC LIMIT 1`, overview.SiteKey, id).Scan(&previous, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	before, err := s.currentOverview(ctx, previous)
	if err != nil {
		// Попередній аудит могли видалити або продовжити саме зараз.
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, errAuditRunning) {
			return nil, nil
		}
		return nil, err
	}
	since := compareWithPrevious(before, overview)
	since.ID, since.At = previous, at
	return since, nil
}

// markFresh запам'ятовує нове в аудиті, щоб перелік сайтів показав його без перерахунку.
func (s *webServer) markFresh(ctx context.Context, id string, overview *siteOverview) error {
	since, err := s.sincePrevious(ctx, id, overview)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE audit_overviews SET fresh=$2 WHERE run_id=$1`, id, since.news())
	return err
}
