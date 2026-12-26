package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
	"github.com/jackc/pgx/v5"
)

// Перевірка має чотири стани. «Без проблем на перевірених сторінках» і «Недостатньо
// даних» не дають назвати сайт справним: у першому випадку обхід був неповним,
// у другому потрібних даних не було зовсім.
const (
	checkFailed       = "failed"
	checkPassed       = "passed"
	checkPartial      = "partial"
	checkInsufficient = "insufficient"
)

var checkStateLabels = []struct{ Key, Label string }{
	{checkFailed, "Є проблеми"}, {checkPassed, "Пройдено"}, {checkPartial, "Без проблем на перевірених сторінках"}, {checkInsufficient, "Недостатньо даних"},
}

// checkNeed — набір даних, без яких перевірка не може бути пройденою. Нульове
// значення означає розібрані HTML-сторінки: на них спирається більшість перевірок.
type checkNeed uint

const (
	needPages   checkNeed = 0
	needResults checkNeed = 1 << (iota - 1)
	needGraph
	needSitemap
	needResources
	needRendering
	// needMarkup — дані, яких не збирали попередні версії програми.
	needMarkup
	needUnknownURLs
	needHosts
	needSearch
	needMobile
	// ownScope — перевірка має власний обсяг, і неповний обхід сайту на неї не впливає.
	ownScope
)

type auditCheck struct {
	Key        string `json:"key"`
	Title      string `json:"title"`
	Priority   string `json:"priority"`
	State      string `json:"state"`
	StateLabel string `json:"state_label"`
	Count      int    `json:"count"`
	Summary    string `json:"summary,omitempty"`
	Detail     string `json:"detail"`
}

type auditCheckTotal struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// checkFacts описує, які дані зібрав саме цей аудит.
type checkFacts struct {
	Results, Pages int64
	Markup         int64
	Rendered       int64
	// RenderError — найчастіша причина, через яку сторінка не відкрилася в браузері.
	RenderError     string
	RenderRequested bool
	Site            bool
	GraphReady      bool
	SitemapState    string
	SitemapPages    int64
	ResourcesState  string
	Coverage        *reportCoverage
	SiteChecks      *siteChecks
	Traffic         trafficTotals
}

func loadCheckFacts(ctx context.Context, q reportQuerier, id string) (*checkFacts, error) {
	var f checkFacts
	err := q.QueryRow(ctx, `SELECT COUNT(r.target_id),COUNT(*) FILTER(WHERE `+parsedPagePredicate+`),
		COUNT(*) FILTER(WHERE `+parsedPagePredicate+` AND (r.checks->>'version')::INT>=`+strconv.Itoa(seo.ChecksVersion)+`),
		COUNT(*) FILTER(WHERE r.rendering->>'status' IN ('completed','partial')),
		COALESCE(MODE() WITHIN GROUP (ORDER BY LEFT(r.rendering->>'error',300)) FILTER(WHERE r.rendering->>'status'='failed'),''),
		(SELECT render_javascript FROM audit_runs WHERE id=$1) FROM audit_results r WHERE r.run_id=$1`, id).
		Scan(&f.Results, &f.Pages, &f.Markup, &f.Rendered, &f.RenderError, &f.RenderRequested)
	if err != nil {
		return nil, fmt.Errorf("read check facts: %w", err)
	}
	err = q.QueryRow(ctx, `SELECT s.graph_ready,s.sitemap_state,s.resources_state,
		(SELECT COUNT(*) FROM audit_site_nodes n WHERE n.run_id=s.run_id AND n.in_sitemap)
		FROM audit_site_crawls s WHERE s.run_id=$1`, id).Scan(&f.GraphReady, &f.SitemapState, &f.ResourcesState, &f.SitemapPages)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return &f, nil
	case err != nil:
		return nil, fmt.Errorf("read site check facts: %w", err)
	}
	f.Site = true
	if f.Traffic, err = loadTrafficTotals(ctx, q, id); err != nil {
		return nil, err
	}
	if f.SiteChecks, err = loadSiteChecks(ctx, q, id); err != nil {
		return nil, err
	}
	f.Coverage, err = loadReportCoverage(ctx, q, id)
	return &f, err
}

// missing пояснює, чого бракує для висновку. Порожній рядок — даних достатньо.
func (f *checkFacts) missing(needs checkNeed) string {
	switch {
	case needs&(needGraph|needSitemap|needResources|needUnknownURLs|needHosts|needSearch|needMobile) != 0 && !f.Site:
		return "Потрібен обхід сайту: для списку адрес цих даних немає."
	case needs&needGraph != 0 && !f.GraphReady:
		return "Граф посилань не побудовано до кінця."
	case needs&needSitemap != 0 && f.SitemapState == "disabled":
		return "Пошук через sitemap вимкнено в параметрах аудиту."
	case needs&needSitemap != 0 && f.SitemapPages == 0:
		return "Sitemap не знайдено або він порожній."
	case needs&needSitemap != 0 && f.SitemapState != "done":
		return "Sitemap прочитано не повністю."
	case needs&(needSitemap|ownScope) == needSitemap|ownScope && f.Coverage != nil && f.Coverage.SitemapChecked*100 < f.Coverage.SitemapKnown*99:
		return fmt.Sprintf("Перевірено адрес sitemap: %d із %d.", f.Coverage.SitemapChecked, f.Coverage.SitemapKnown)
	case needs&needResources != 0 && f.ResourcesState == resourcesStateDisabled:
		return "Перевірку картинок, файлів і зовнішніх посилань вимкнено."
	case needs&needResources != 0 && f.ResourcesState != resourcesStateDone:
		return "Перевірено не всі картинки, файли та зовнішні посилання."
	case needs&needUnknownURLs != 0 && !f.SiteChecks.UnknownURLs.complete():
		return f.SiteChecks.UnknownURLs.missing()
	case needs&needHosts != 0 && !f.SiteChecks.Hosts.complete():
		return f.SiteChecks.Hosts.missing()
	case needs&needMobile != 0 && !f.SiteChecks.Mobile.complete():
		return f.SiteChecks.Mobile.missing()
	case needs&needSearch != 0 && f.Traffic.missing() != "":
		return f.Traffic.missing()
	case needs&needRendering != 0 && !f.RenderRequested:
		return "Аудит виконано без JavaScript."
	case needs&needRendering != 0 && f.Rendered < f.Pages:
		detail := fmt.Sprintf("JavaScript виконано на %d із %d сторінок.", f.Rendered, f.Pages)
		if f.RenderError != "" {
			detail += " Найчастіша причина: " + redactText(f.RenderError)
		}
		return detail
	case needs&needResults != 0 && f.Results == 0, needs&needResults == 0 && f.Pages == 0:
		return "Жодної сторінки не перевірено."
	case needs&needMarkup != 0 && f.Markup < f.Pages:
		return "Аудит виконано попередньою версією програми. Повторіть його, щоб отримати цю перевірку."
	}
	return ""
}

func describeCheck(ctx context.Context, q reportQuerier, id string, issue auditIssue, count int, facts *checkFacts) (auditCheck, error) {
	check := auditCheck{Key: issue.Key, Title: issue.Title, Priority: issue.Priority, Count: count, State: checkPassed}
	if issue.summary != nil {
		var err error
		if check.Summary, err = issue.summary(ctx, q, id); err != nil {
			return check, fmt.Errorf("summarize audit issue %s: %w", issue.Key, err)
		}
	}
	reason := facts.missing(issue.needs)
	switch {
	case count > 0:
		check.State, check.Detail = checkFailed, fmt.Sprintf("Випадків: %d.", count)
		if check.Summary != "" {
			check.Detail = check.Summary
		}
	case reason != "":
		check.State, check.Detail = checkInsufficient, reason
	case issue.needs&ownScope == 0 && facts.Coverage != nil && facts.Coverage.nearlyComplete():
		check.Detail = "Проблеми не знайдено. " + facts.Coverage.missedNote()
		if check.Summary != "" {
			check.Detail = check.Summary
		}
	case issue.needs&ownScope == 0 && facts.Coverage != nil && facts.Coverage.Partial:
		check.State = checkPartial
		check.Detail = "На перевірених сторінках проблеми немає, але сайт перевірено не повністю"
		if len(facts.Coverage.Reasons) > 0 {
			check.Detail += ": " + strings.Join(facts.Coverage.Reasons, "; ")
		}
		check.Detail += "."
	default:
		check.Detail = "Проблеми не знайдено."
		if check.Summary != "" {
			check.Detail = check.Summary
		}
	}
	for _, state := range checkStateLabels {
		if state.Key == check.State {
			check.StateLabel = state.Label
		}
	}
	return check, nil
}

func checkTotals(checks []auditCheck) []auditCheckTotal {
	totals := make([]auditCheckTotal, len(checkStateLabels))
	for i, state := range checkStateLabels {
		totals[i] = auditCheckTotal{Key: state.Key, Label: state.Label}
		for _, check := range checks {
			if check.State == state.Key {
				totals[i].Count++
			}
		}
	}
	return totals
}

// checks віддає стан кожної перевірки без переліку сторінок.
func (s *webServer) checks(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	tx, err := s.pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		webDBError(w, err)
		return
	}
	defer rollbackSiteTransaction(tx, s.cfg)
	run, err := scanWebRun(tx.QueryRow(r.Context(), "SELECT "+webRunColumns+" FROM audit_runs run WHERE run.id=$1", id, effectiveStaleRunThreshold(s.cfg).String()))
	if err != nil {
		webDBError(w, err)
		return
	}
	if run.Status == auditRunStatusRunning {
		writeWebError(w, 409, "audit_running", "Підсумок перевірок доступний після завершення аудиту")
		return
	}
	if !s.duplicateBusy.CompareAndSwap(false, true) {
		writeWebError(w, 429, "busy", "Аналіз цього аудиту вже виконується. Спробуйте ще раз")
		return
	}
	defer s.duplicateBusy.Store(false)
	report, err := loadIssuesReport(r.Context(), tx, run)
	if err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, map[string]any{"totals": report.States, "checks": report.Checks})
}
