package main

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	planTodo       = "todo"
	planFixed      = "fixed"
	planLeft       = "left"
	planConfirmed  = "confirmed"
	planUnverified = "unverified"
	planIgnored    = "ignored"

	// Окремо перевіряємо лише невелику частину сайту: інакше швидше й точніше пройти його весь.
	quickCheckPages = 300
)

type planItem struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Note      string    `json:"note"`
	Pages     int       `json:"pages"`
	Left      int       `json:"left"`
	Reason    string    `json:"reason,omitempty"`
	TakenRun  *string   `json:"taken_run,omitempty"`
	TakenAt   time.Time `json:"taken_at"`
	ChangedAt time.Time `json:"changed_at"`
}

func (s *webServer) registerPlan(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sites", s.sites)
	mux.HandleFunc("GET /api/audits/{id}/overview", s.overview)
	mux.HandleFunc("GET /api/audits/{id}/live", s.live)
	mux.HandleFunc("GET /api/audits/{id}/live/links", s.liveLinks)
	mux.HandleFunc("GET /api/audits/{id}/compare", s.compare)
	mux.HandleFunc("POST /api/audits/{id}/plan", s.savePlan)
	mux.HandleFunc("POST /api/audits/{id}/recheck", s.recheckPlan)
	mux.HandleFunc("POST /api/audits/{id}/repeat", s.repeatAudit)
}

func logOverview(id string, overview *siteOverview, took time.Duration) {
	slog.Info("Підсумок аудиту готовий", "run_id", id, "pages", overview.Checked, "issues", len(overview.Issues), "ms", took.Milliseconds())
}

func webOverviewError(w http.ResponseWriter, err error) {
	if errors.Is(err, errAuditRunning) {
		writeWebError(w, 409, "audit_running", "Підсумок з'явиться після завершення аудиту")
		return
	}
	webDBError(w, err)
}

// afterAudit готує підсумок одразу після аудиту, щоб сторінка відкрилася без очікування.
func (s *webServer) afterAudit(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.ReportExportTimeout)
	defer cancel()
	if parent, err := s.finishRecheck(ctx, id); err != nil {
		slog.Error("Не вдалося підсумувати повторну перевірку", "run_id", id, "error", sanitizeError(err))
	} else if parent != "" {
		return
	}
	overview, err := s.loadOverview(ctx, id)
	if err == nil {
		err = s.markFresh(ctx, id, overview)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.Error("Не вдалося підготувати підсумок аудиту", "run_id", id, "error", sanitizeError(err))
	}
}

// fillOverviews рахує оцінку аудитів, зроблених попередньою версією програми:
// по два останні на сайт, щоб головна сторінка показала і стан, і зміну.
func (s *webServer) fillOverviews(ctx context.Context) {
	rows, err := s.pool.Query(ctx, `SELECT id,position=1 AND NOT compared FROM (SELECT r.id::TEXT id,r.started_at,o.fresh IS NOT NULL compared,ROW_NUMBER() OVER(PARTITION BY s.origin ORDER BY r.started_at DESC) position
		FROM audit_runs r JOIN audit_site_crawls s ON s.run_id=r.id LEFT JOIN audit_overviews o ON o.run_id=r.id WHERE r.status IN ('completed','completed_with_errors')) x
		WHERE position<=2 ORDER BY position,started_at DESC LIMIT 60`)
	if err != nil {
		return
	}
	var ids, unmarked []string
	var id string
	var mark bool
	if _, err = pgx.ForEachRow(rows, []any{&id, &mark}, func() error {
		ids = append(ids, id)
		if mark {
			unmarked = append(unmarked, id)
		}
		return nil
	}); err != nil {
		return
	}
	prepare := func(id string, mark bool) {
		ctx, cancel := context.WithTimeout(ctx, s.cfg.ReportExportTimeout)
		defer cancel()
		overview, err := s.loadOverview(ctx, id)
		if err == nil && mark {
			err = s.markFresh(ctx, id, overview)
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("Не вдалося підготувати підсумок старого аудиту", "run_id", id, "error", sanitizeError(err))
		}
	}
	for _, id := range ids {
		if ctx.Err() == nil {
			prepare(id, false)
		}
	}
	// Нове видно лише тоді, коли готові обидва підсумки: останній і попередній.
	for _, id := range unmarked {
		if ctx.Err() == nil {
			prepare(id, true)
		}
	}
}

func loadPlan(ctx context.Context, q reportQuerier, site string) ([]planItem, error) {
	rows, err := q.Query(ctx, `SELECT issue_id,state,note,pages,left_pages,reason,taken_run_id::TEXT,taken_at,changed_at FROM site_plan_items WHERE site_key=$1 ORDER BY taken_at,issue_id`, site)
	if err != nil {
		return nil, err
	}
	items := []planItem{}
	var item planItem
	_, err = pgx.ForEachRow(rows, []any{&item.ID, &item.State, &item.Note, &item.Pages, &item.Left, &item.Reason, &item.TakenRun, &item.TakenAt, &item.ChangedAt}, func() error {
		items = append(items, item)
		item.TakenRun = nil
		return nil
	})
	return items, err
}

// confirmPlan звіряє план сайту з новим повним аудитом. Правка підтверджена
// лише тоді, коли перевірка справді відбулася і проблеми більше не знайшла.
func confirmPlan(ctx context.Context, tx pgx.Tx, run webRun, overview *siteOverview) error {
	if run.Status != auditRunStatusCompleted && run.Status != auditRunStatusCompletedWithErrors {
		return nil
	}
	// Підсумок старого аудиту можуть перебудувати пізніше: стан плану визначає лише останній.
	var newer bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM audit_overviews o JOIN audit_runs a ON a.id=o.run_id WHERE o.site_key=$1 AND a.started_at>$2 AND a.status IN ('completed','completed_with_errors'))`, overview.SiteKey, run.StartedAt).Scan(&newer); err != nil || newer {
		return err
	}
	items, err := loadPlan(ctx, tx, overview.SiteKey)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.State == planIgnored || !item.ChangedAt.Before(run.StartedAt) {
			continue
		}
		state, left, reason := overview.verdict(item)
		if err = updatePlanItem(ctx, tx, overview.SiteKey, item.ID, state, left, reason, run.ID); err != nil {
			return err
		}
	}
	return nil
}

func updatePlanItem(ctx context.Context, tx pgx.Tx, site, id, state string, left int, reason, run string) error {
	_, err := tx.Exec(ctx, `UPDATE site_plan_items SET state=$3,left_pages=$4,reason=$5,checked_run_id=$6 WHERE site_key=$1 AND issue_id=$2`, site, id, state, left, reason, run)
	return err
}

func (o *siteOverview) issue(id string) *overviewIssue {
	for i := range o.Issues {
		if o.Issues[i].ID == id {
			return &o.Issues[i]
		}
	}
	return nil
}

func (o *siteOverview) verdict(item planItem) (state string, left int, reason string) {
	if issue := o.issue(item.ID); issue != nil {
		left = max(issue.Pages, issue.Count)
		switch item.State {
		case planTodo, planUnverified:
			return planTodo, left, ""
		case planConfirmed:
			return planLeft, left, "Проблема повернулася"
		}
		return planLeft, left, ""
	}
	key, _, _ := strings.Cut(item.ID, "-")
	for _, check := range o.Unknown {
		if check.Key == key {
			return planUnverified, 0, check.Detail
		}
	}
	return planConfirmed, 0, ""
}

// pageTypes — типи ключових сторінок за номерами.
func (o *siteOverview) pageTypes() map[int64]string {
	kinds := map[int64]string{}
	for _, section := range o.Sections {
		for _, page := range section.Pages {
			if page.Kind != "" {
				kinds[page.ID] = page.Kind
			}
		}
	}
	return kinds
}

// mainPages — сторінки, від яких рахується частка, і всі відомі сторінки за номерами.
func (o *siteOverview) mainPages() (base map[int64]bool, paths map[int64]string) {
	base, paths = map[int64]bool{}, map[int64]string{}
	for _, section := range o.Sections {
		for _, page := range section.Pages {
			paths[page.ID] = page.Path
			if page.Main {
				base[page.ID] = true
			}
		}
	}
	return base, paths
}

type recheckResult struct {
	State  string        `json:"state"`
	Pages  []int64       `json:"pages,omitempty"`
	Rows   []overviewRow `json:"rows,omitempty"`
	Reason string        `json:"reason,omitempty"`
	// Snippet — вигляд у Google однієї зі сторінок, де проблема лишилася.
	Snippet *issueSnippet `json:"snippet,omitempty"`
}

// finishRecheck звіряє перевірені окремо сторінки з основним аудитом. Повертає
// основний аудит, якщо id — саме така перевірка.
func (s *webServer) finishRecheck(ctx context.Context, id string) (string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return "", err
	}
	defer rollbackSiteTransaction(tx, s.cfg)
	var parent, status string
	var issues []string
	var done bool
	err = tx.QueryRow(ctx, `SELECT c.parent_run_id::TEXT,c.issue_ids,c.result IS NOT NULL,r.status FROM audit_rechecks c JOIN audit_runs r ON r.id=c.run_id WHERE c.run_id=$1 FOR UPDATE OF c`, id).Scan(&parent, &issues, &done, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil || done || status == auditRunStatusRunning {
		return parent, err
	}
	overview, err := s.savedOverview(ctx, parent)
	if err != nil || overview == nil {
		return parent, err
	}
	results := map[string]recheckResult{}
	if status == auditRunStatusCompleted || status == auditRunStatusCompletedWithErrors {
		if results, err = compareRecheck(ctx, tx, id, parent, overview, issues); err != nil {
			return parent, err
		}
	} else {
		for _, issue := range issues {
			results[issue] = recheckResult{State: planUnverified, Reason: "Перевірку зупинено, її можна запустити ще раз."}
		}
	}
	raw, err := json.Marshal(results)
	if err != nil {
		return parent, err
	}
	if _, err = tx.Exec(ctx, `UPDATE audit_rechecks SET result=$2 WHERE run_id=$1`, id, raw); err != nil {
		return parent, err
	}
	for issue, result := range results {
		state, left := result.State, len(result.Pages)
		if state == planUnverified && overview.issue(issue) != nil {
			left = overview.issue(issue).Pages
		}
		if err = updatePlanItem(ctx, tx, overview.SiteKey, issue, state, left, result.Reason, id); err != nil {
			return parent, err
		}
	}
	if err = applyRechecks(ctx, tx, parent, overview); err != nil {
		return parent, err
	}
	total, serious := overview.problems()
	if _, err = tx.Exec(ctx, `UPDATE audit_overviews SET score=$2,problems=$3,serious=$4 WHERE run_id=$1`, parent, overview.Score, total, serious); err != nil {
		return parent, err
	}
	return parent, tx.Commit(ctx)
}

func compareRecheck(ctx context.Context, tx pgx.Tx, id, parent string, overview *siteOverview, issues []string) (map[string]recheckResult, error) {
	// Сторінку впізнаємо за відбитком адреси. Збій мережі нічого не доводить.
	rows, err := tx.Query(ctx, `SELECT c.target_id,p.target_id,c.scan_status='failed' FROM audit_results c JOIN audit_results p ON p.run_id=$2 AND p.target_fingerprint=c.target_fingerprint WHERE c.run_id=$1`, id, parent)
	if err != nil {
		return nil, err
	}
	origin, failed := map[int64]int64{}, map[int64]bool{}
	var checked, page int64
	var broken bool
	if _, err = pgx.ForEachRow(rows, []any{&checked, &page, &broken}, func() error {
		origin[checked] = page
		if broken {
			failed[page] = true
		}
		return nil
	}); err != nil {
		return nil, err
	}
	facts, err := loadCheckFacts(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	results := map[string]recheckResult{}
	for _, name := range issues {
		before := overview.issue(name)
		if before == nil {
			results[name] = recheckResult{State: planConfirmed}
			continue
		}
		at := slices.IndexFunc(auditIssues, func(issue auditIssue) bool { return issue.Key == before.Key })
		if at < 0 {
			continue
		}
		result := recheckResult{State: planConfirmed}
		if err = visitIssueRows(ctx, tx, id, auditIssues[at], func(row auditIssueRow) error {
			if page, known := origin[row.TargetID]; known && slices.Contains(before.Targets, page) && !slices.Contains(result.Pages, page) {
				result.State, result.Pages = planLeft, append(result.Pages, page)
				result.Rows = append(result.Rows, overviewRow{Page: page, URL: row.URL, HTTP: row.HTTP, Found: row.Evidence})
			}
			return nil
		}); err != nil {
			return nil, err
		}
		missed := 0
		for _, page := range before.Targets {
			if failed[page] && !slices.Contains(result.Pages, page) {
				missed++
			}
		}
		if reason := facts.missing(auditIssues[at].needs); result.State == planConfirmed && missed > 0 {
			result = recheckResult{State: planUnverified, Reason: "Не відкрилося сторінок: " + fmt.Sprint(missed) + ". Спробуйте ще раз."}
		} else if result.State == planConfirmed && reason != "" && facts.Pages > 0 {
			result = recheckResult{State: planUnverified, Reason: reason}
		}
		results[name] = result
	}
	var left []overviewIssue
	for name, result := range results {
		if result.State == planLeft {
			left = append(left, overviewIssue{ID: name, Key: overview.issue(name).Key, Count: len(result.Rows), Rows: result.Rows})
		}
	}
	if err = describeSnippets(ctx, tx, id, left); err != nil {
		return nil, err
	}
	for _, issue := range left {
		result := results[issue.ID]
		result.Snippet = issue.Snippet
		results[issue.ID] = result
	}
	return results, nil
}

// applyRechecks накладає на підсумок аудиту результати окремих перевірок і рахує
// оцінку заново тією самою формулою.
func applyRechecks(ctx context.Context, q reportQuerier, id string, overview *siteOverview) error {
	rows, err := q.Query(ctx, `SELECT result FROM audit_rechecks WHERE parent_run_id=$1 AND result IS NOT NULL ORDER BY created_at,run_id`, id)
	if err != nil {
		return err
	}
	patches, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil || len(patches) == 0 {
		return err
	}
	base, _ := overview.mainPages()
	kinds := overview.pageTypes()
	for _, raw := range patches {
		var results map[string]recheckResult
		if err = json.Unmarshal(raw, &results); err != nil {
			return fmt.Errorf("decode recheck: %w", err)
		}
		overview.Issues = slices.DeleteFunc(overview.Issues, func(issue overviewIssue) bool { return results[issue.ID].State == planConfirmed })
		for i := range overview.Issues {
			issue := &overview.Issues[i]
			result := results[issue.ID]
			if result.State != planLeft {
				continue
			}
			affected := map[int64]bool{}
			issue.Outside = 0
			for _, page := range result.Pages {
				affected[page] = true
				if !base[page] {
					issue.Outside++
				}
			}
			issue.Targets, issue.Rows, issue.Count, issue.Pages = result.Pages, result.Rows, len(result.Pages), len(result.Pages)
			issue.Share, issue.Kinds = pageShare(affected, base, kinds), countKinds(affected, kinds)
			issue.Points, issue.Once = issuePoints(issue.Key, issue.Priority, issue.Share), ""
			issue.Rows = issue.Rows[:min(len(issue.Rows), overviewRows)]
			if _, visible := snippetFields[issue.Key]; visible {
				issue.setSnippet(result.Snippet)
			} else if len(issue.Rows) > 0 {
				issue.Act = issueAdvices[issue.Key].action(issue.Count, issue.Rows[0].URL, issue.Review)
			}
			if issue.Route != nil && len(issue.Rows) > 0 {
				row := issue.Rows[0]
				issue.Route = describeRoute(issue.Key, auditIssueRow{TargetID: row.Page, URL: row.URL, HTTP: row.HTTP, Evidence: row.Found}, len(base))
			}
		}
	}
	overview.finish()
	return nil
}

// currentOverview — підсумок разом із повторними перевірками окремих сторінок.
func (s *webServer) currentOverview(ctx context.Context, id string) (*siteOverview, error) {
	overview, err := s.loadOverview(ctx, id)
	if err != nil {
		return nil, err
	}
	// Програму могли закрити до того, як вона підсумувала повторну перевірку.
	rows, err := s.pool.Query(ctx, `SELECT c.run_id::TEXT FROM audit_rechecks c JOIN audit_runs r ON r.id=c.run_id WHERE c.parent_run_id=$1 AND c.result IS NULL AND r.status<>'running' ORDER BY c.created_at`, id)
	if err != nil {
		return nil, err
	}
	pending, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, check := range pending {
		if _, err = s.finishRecheck(ctx, check); err != nil {
			return nil, err
		}
	}
	return overview, applyRechecks(ctx, s.pool, id, overview)
}

func (s *webServer) overview(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	run, err := loadWebRun(ctx, s.pool, s.cfg, id)
	if err != nil {
		webDBError(w, err)
		return
	}
	// Окрему перевірку показує сторінка основного аудиту.
	var parent *string
	if err = s.pool.QueryRow(ctx, `SELECT (SELECT parent_run_id::TEXT FROM audit_rechecks WHERE run_id=$1)`, id).Scan(&parent); err != nil {
		webDBError(w, err)
		return
	}
	if parent != nil {
		writeWebJSON(w, 200, map[string]any{"run": run, "parent": *parent})
		return
	}
	overview, err := s.currentOverview(ctx, id)
	if err != nil {
		webOverviewError(w, err)
		return
	}
	plan, err := loadPlan(ctx, s.pool, overview.SiteKey)
	if err != nil {
		webDBError(w, err)
		return
	}
	var checking, newer *string
	if err = s.pool.QueryRow(ctx, `SELECT (SELECT c.run_id::TEXT FROM audit_rechecks c JOIN audit_runs a ON a.id=c.run_id WHERE c.parent_run_id=$1 AND a.status='running' LIMIT 1),
		(SELECT o.run_id::TEXT FROM audit_overviews o JOIN audit_runs a ON a.id=o.run_id WHERE o.site_key=$2 AND a.started_at>(SELECT started_at FROM audit_runs WHERE id=$1)
		 AND a.status IN ('completed','completed_with_errors') ORDER BY a.started_at DESC LIMIT 1)`, id, overview.SiteKey).Scan(&checking, &newer); err != nil {
		webDBError(w, err)
		return
	}
	since, err := s.sincePrevious(ctx, id, overview)
	if err != nil {
		webDBError(w, err)
		return
	}
	values, err := loadValues(ctx, s.pool, id, overview)
	if err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, map[string]any{"run": run, "overview": overview, "plan": plan, "since": since, "checking": checking, "newer": newer, "weights": scoreWeights, "values": values})
}

func (s *webServer) savePlan(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	var body struct {
		Items []struct {
			ID    string  `json:"id"`
			State string  `json:"state"`
			Note  *string `json:"note"`
		} `json:"items"`
	}
	if !decodeWebJSON(w, r, 256<<10, &body) {
		return
	}
	if len(body.Items) == 0 || len(body.Items) > 100 {
		writeWebError(w, 400, "invalid_plan", "Виберіть від 1 до 100 правок")
		return
	}
	ctx := r.Context()
	overview, err := s.currentOverview(ctx, id)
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
	for _, item := range body.Items {
		issue := overview.issue(item.ID)
		if item.Note != nil && len([]rune(*item.Note)) > 1000 {
			writeWebError(w, 400, "invalid_note", "Нотатка — до 1000 символів")
			return
		}
		switch item.State {
		case "":
			if item.Note == nil {
				continue
			}
			_, err = tx.Exec(ctx, `UPDATE site_plan_items SET note=$3 WHERE site_key=$1 AND issue_id=$2`, overview.SiteKey, item.ID, *item.Note)
		case "none":
			_, err = tx.Exec(ctx, `DELETE FROM site_plan_items WHERE site_key=$1 AND issue_id=$2`, overview.SiteKey, item.ID)
		case planTodo, planFixed, planIgnored:
			if issue == nil {
				writeWebError(w, 409, "issue_gone", "Цієї проблеми в аудиті вже немає. Оновіть сторінку")
				return
			}
			_, err = tx.Exec(ctx, `INSERT INTO site_plan_items(site_key,issue_id,state,note,pages,taken_run_id) VALUES($1,$2,$3,COALESCE($4,''),$5,$6)
				ON CONFLICT(site_key,issue_id) DO UPDATE SET state=EXCLUDED.state,note=COALESCE($4,site_plan_items.note),reason='',changed_at=CURRENT_TIMESTAMP,
				 pages=CASE WHEN site_plan_items.state IN ('confirmed','ignored') THEN EXCLUDED.pages ELSE site_plan_items.pages END,
				 taken_run_id=CASE WHEN site_plan_items.state IN ('confirmed','ignored') THEN EXCLUDED.taken_run_id ELSE COALESCE(site_plan_items.taken_run_id,EXCLUDED.taken_run_id) END,
				 taken_at=CASE WHEN site_plan_items.state IN ('confirmed','ignored') THEN CURRENT_TIMESTAMP ELSE site_plan_items.taken_at END`,
				overview.SiteKey, item.ID, item.State, item.Note, max(issue.Pages, issue.Count), id)
		default:
			writeWebError(w, 400, "invalid_state", "Стан правки: todo, fixed, ignored або none")
			return
		}
		if err != nil {
			webDBError(w, err)
			return
		}
	}
	plan, err := loadPlan(ctx, tx, overview.SiteKey)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, map[string]any{"plan": plan})
}

var errHiddenAddress = errors.New("the stored address hides a part of the original one")

// originalURLs повертає адреси сторінок для нового запиту. У базі адреси зберігаються
// без секретних параметрів, тому кожну звіряємо з її відбитком.
func (s *webServer) originalURLs(ctx context.Context, id string, targets []int64) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT safe_url,target_fingerprint,fingerprint_key_id FROM audit_results WHERE run_id=$1 AND ($2::BIGINT[] IS NULL OR target_id=ANY($2)) ORDER BY target_id`, id, targets)
	if err != nil {
		return nil, err
	}
	currentKey := s.cfg.TargetFingerprintKeyID
	if currentKey == "" {
		currentKey = DefaultTargetFingerprintKeyID
	}
	var urls []string
	var safe, key string
	var fingerprint []byte
	_, err = pgx.ForEachRow(rows, []any{&safe, &fingerprint, &key}, func() error {
		if key != currentKey || !hmac.Equal(fingerprint, fingerprintURL(s.cfg.TargetFingerprintKey, safe)) {
			return errHiddenAddress
		}
		urls = append(urls, safe)
		return nil
	})
	return urls, err
}

// recheckPlan перевіряє правки, позначені як виконані: лише змінені сторінки, якщо
// цього досить для висновку, інакше весь сайт.
func (s *webServer) recheckPlan(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	var body struct {
		Full bool `json:"full"`
	}
	if !decodeWebJSON(w, r, 1024, &body) {
		return
	}
	ctx := r.Context()
	overview, err := s.currentOverview(ctx, id)
	if err != nil {
		webOverviewError(w, err)
		return
	}
	plan, err := loadPlan(ctx, s.pool, overview.SiteKey)
	if err != nil {
		webDBError(w, err)
		return
	}
	var issues []string
	targets, local := map[int64]bool{}, true
	for _, item := range plan {
		if item.State != planFixed && item.State != planUnverified {
			continue
		}
		issues = append(issues, item.ID)
		issue := overview.issue(item.ID)
		if issue == nil || !issue.Local {
			local = false
			continue
		}
		for _, page := range issue.Targets {
			targets[page] = true
		}
	}
	if len(issues) == 0 {
		writeWebError(w, 409, "nothing_to_check", "Спершу позначте, що вже виправлено")
		return
	}
	if quick := local && !body.Full && len(targets) > 0 && len(targets) <= quickCheckPages && len(targets)*2 <= overview.Checked; quick {
		pages := make([]int64, 0, len(targets))
		for page := range targets {
			pages = append(pages, page)
		}
		urls, err := s.originalURLs(ctx, id, pages)
		if err != nil && !errors.Is(err, errHiddenAddress) {
			webDBError(w, err)
			return
		}
		if err == nil {
			run, err := s.manager.startWithRendering(ctx, urls, "", false)
			if err != nil {
				handleStartError(w, err)
				return
			}
			if _, err = s.pool.Exec(ctx, `INSERT INTO audit_rechecks(run_id,parent_run_id,issue_ids) VALUES($1,$2,$3)`, run, id, issues); err != nil {
				s.manager.cancelRun(run)
				webDBError(w, err)
				return
			}
			writeWebJSON(w, 202, map[string]any{"id": run, "quick": true, "pages": len(urls)})
			return
		}
	}
	s.startAgain(w, r, id, 0)
}

func (s *webServer) repeatAudit(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	var body struct {
		MaxPages int `json:"max_pages"`
	}
	if !decodeWebJSON(w, r, 1024, &body) {
		return
	}
	s.startAgain(w, r, id, body.MaxPages)
}

// startAgain запускає такий самий аудит ще раз: той самий сайт і ті самі параметри.
// maxPages, якщо його задано, замінює ліміт сторінок, щоб дійти до решти сайту.
func (s *webServer) startAgain(w http.ResponseWriter, r *http.Request, id string, maxPages int) {
	ctx := r.Context()
	run, err := loadWebRun(ctx, s.pool, s.cfg, id)
	if err != nil {
		webDBError(w, err)
		return
	}
	render := run.RenderJavaScript && s.cfg.RenderBrowserURL != ""
	if run.Mode == "site" {
		var o siteCrawlOptions
		var origin string
		if err = s.pool.QueryRow(ctx, `SELECT origin,root_safe_url,max_pages,max_depth,use_sitemaps,discover_rendered_links,exclude_patterns,skip_variants,check_resources FROM audit_site_crawls WHERE run_id=$1`, id).
			Scan(&origin, &o.RootURL, &o.MaxPages, &o.MaxDepth, &o.UseSitemaps, &o.DiscoverRendered, &o.Exclude, &o.SkipVariants, &o.CheckResources); err != nil {
			webDBError(w, err)
			return
		}
		if u, err := url.Parse(o.RootURL); err != nil || u.RawQuery != "" {
			o.RootURL = origin + "/"
		}
		if maxPages != 0 {
			o.MaxPages = maxPages
		}
		o.DiscoverRendered = o.DiscoverRendered && render
		if err = validateSiteOptions(&o, s.cfg.AllowPrivateTargets); err != nil {
			writeWebError(w, 400, "invalid_site", err.Error())
			return
		}
		id, err = s.manager.startWithSpeed(ctx, nil, "", render, s.cfg.CrawlSpeed, o)
	} else {
		var urls []string
		if urls, err = s.originalURLs(ctx, id, nil); errors.Is(err, errHiddenAddress) {
			writeWebError(w, 409, "original_url_required", "У списку є адреси з прихованими параметрами. Вставте його ще раз на головній сторінці")
			return
		} else if err != nil {
			webDBError(w, err)
			return
		}
		id, err = s.manager.startWithRendering(ctx, urls, "", render)
	}
	if err != nil {
		handleStartError(w, err)
		return
	}
	writeWebJSON(w, 202, map[string]any{"id": id, "quick": false})
}
