package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	siteListRuns  = 500 // останні аудити, з яких складається перелік сайтів
	siteHistory   = 12  // точок на графіку оцінки
	liveTileLimit = 600 // сторінок на карті під час обходу
)

type siteRun struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Score    *float64  `json:"score"`
	Pages    int       `json:"pages"`
	Problems int       `json:"problems"`
	Serious  int       `json:"serious"`
	fresh    []string
}

type siteCard struct {
	Key    string         `json:"key"`
	Label  string         `json:"label"`
	Mode   string         `json:"mode"`
	Runs   int            `json:"runs"`
	Latest *siteRun       `json:"latest"`
	Active *siteRun       `json:"active,omitempty"`
	Scores []siteRun      `json:"scores"`
	Plan   map[string]int `json:"plan,omitempty"`
	// Fresh — останній аудит знайшов нове, і його ще не взяли в роботу.
	Fresh bool `json:"fresh,omitempty"`
}

// sites складає перелік сайтів з останніх аудитів. Оцінку бере готову: вона
// рахується після кожного аудиту, а не під час відкриття головної сторінки.
func (s *webServer) sites(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.pool.Query(ctx, `SELECT r.id::TEXT,r.status,r.started_at,r.total_urls,s.run_id IS NOT NULL,COALESCE(s.origin,''),o.site_key,COALESCE(o.label,''),o.score,COALESCE(o.pages,0),COALESCE(o.problems,0),COALESCE(o.serious,0),COALESCE(o.fresh,'{}'),
		CASE WHEN s.run_id IS NULL AND o.run_id IS NULL THEN COALESCE((SELECT x.safe_url FROM audit_results x WHERE x.run_id=r.id ORDER BY x.target_id LIMIT 1),'') ELSE '' END
		FROM audit_runs r LEFT JOIN audit_site_crawls s ON s.run_id=r.id LEFT JOIN audit_overviews o ON o.run_id=r.id
		WHERE NOT EXISTS(SELECT 1 FROM audit_rechecks c WHERE c.run_id=r.id) ORDER BY r.started_at DESC,r.id DESC LIMIT $1`, siteListRuns)
	if err != nil {
		webDBError(w, err)
		return
	}
	found, order := map[string]*siteCard{}, []*siteCard{}
	total := 0
	var run siteRun
	var urls int
	var site bool
	var origin, label, first string
	var key *string
	if _, err = pgx.ForEachRow(rows, []any{&run.ID, &run.Status, &run.At, &urls, &site, &origin, &key, &label, &run.Score, &run.Pages, &run.Problems, &run.Serious, &run.fresh, &first}, func() error {
		total++
		card := siteCard{Mode: "list", Label: label, Scores: []siteRun{}}
		switch {
		case key != nil:
			card.Key = *key
		case site:
			card.Key = "site:" + siteLabel(origin)
		default:
			card.Key, card.Label = "run:"+run.ID, siteLabel(redactURL(first))
			if urls > 1 {
				card.Label += ", " + ukrainianCount(urls, "адреса", "адреси", "адрес")
			}
		}
		if site {
			card.Mode, card.Label = "site", siteLabel(origin)
		}
		current := found[card.Key]
		if current == nil {
			current = &card
			found[card.Key] = current
			order = append(order, current)
		}
		saved := run
		run.Score, key = nil, nil
		current.Runs++
		switch saved.Status {
		case auditRunStatusCompleted, auditRunStatusCompletedWithErrors:
			if current.Latest == nil {
				current.Latest = &saved
			}
			if saved.Score != nil && len(current.Scores) < siteHistory {
				current.Scores = append(current.Scores, saved)
			}
		default:
			if current.Latest == nil && current.Active == nil {
				current.Active = &saved
			}
		}
		return nil
	}); err != nil {
		webDBError(w, err)
		return
	}
	for _, card := range order {
		slices.Reverse(card.Scores)
		card.Fresh = card.Latest != nil && len(card.Latest.fresh) > 0
	}
	rows, err = s.pool.Query(ctx, `SELECT site_key,issue_id,state,changed_at FROM site_plan_items`)
	if err != nil {
		webDBError(w, err)
		return
	}
	var issue, state string
	var changed time.Time
	if _, err = pgx.ForEachRow(rows, []any{&key, &issue, &state, &changed}, func() error {
		card := found[*key]
		if card == nil {
			return nil
		}
		if card.Plan == nil {
			card.Plan = map[string]int{}
		}
		card.Plan[state]++
		if card.Latest != nil && handled(state, changed, card.Latest.At) {
			card.Latest.fresh = slices.DeleteFunc(card.Latest.fresh, func(id string) bool { return id == issue })
			card.Fresh = len(card.Latest.fresh) > 0
		}
		return nil
	}); err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, map[string]any{"sites": order, "audits": total})
}

// handled каже, чи людина вже вирішила, що робити з новою знахідкою аудиту audited.
// Рішення «не критично» зі старішого аудиту про нове ще нічого не каже.
func handled(state string, changed, audited time.Time) bool {
	return state != planConfirmed && (state != planIgnored || changed.After(audited))
}

// historyRun доповнює запис історії назвою сайту та оцінкою.
type historyRun struct {
	webRun
	Label string   `json:"label"`
	Score *float64 `json:"score"`
	// Recheck — повторна перевірка кількох сторінок, а не окремий аудит.
	Recheck bool `json:"recheck,omitempty"`
}

func describeHistory(ctx context.Context, q reportQuerier, runs []webRun) ([]historyRun, error) {
	ids, at := make([]string, len(runs)), make(map[string]int, len(runs))
	result := make([]historyRun, len(runs))
	for i, run := range runs {
		ids[i], at[run.ID], result[i].webRun = run.ID, i, run
	}
	rows, err := q.Query(ctx, `SELECT r.id::TEXT,COALESCE(s.origin,''),COALESCE(o.label,''),o.score,EXISTS(SELECT 1 FROM audit_rechecks c WHERE c.run_id=r.id),
		CASE WHEN s.run_id IS NULL AND o.run_id IS NULL THEN COALESCE((SELECT x.safe_url FROM audit_results x WHERE x.run_id=r.id ORDER BY x.target_id LIMIT 1),'') ELSE '' END
		FROM audit_runs r LEFT JOIN audit_site_crawls s ON s.run_id=r.id LEFT JOIN audit_overviews o ON o.run_id=r.id WHERE r.id=ANY($1::UUID[])`, ids)
	if err != nil {
		return nil, err
	}
	var id, origin, label, first string
	var score *float64
	var recheck bool
	_, err = pgx.ForEachRow(rows, []any{&id, &origin, &label, &score, &recheck, &first}, func() error {
		run := &result[at[id]]
		run.Label, run.Score, run.Recheck = label, score, recheck
		if origin != "" {
			run.Label = siteLabel(origin)
		} else if label == "" {
			run.Label = siteLabel(redactURL(first))
		}
		score = nil
		return nil
	})
	return result, err
}

// liveChecks — проблеми, які видно вже під час обходу: для них досить самої сторінки.
var liveChecks = []struct{ key, where string }{
	{"http_5xx", resultFilters["5xx"]}, {"http_4xx", resultFilters["4xx"]}, {"noindex", resultFilters["noindex"]},
	{"title_missing", issueIndexable + " AND " + resultFilters["title_missing"]}, {"viewport_missing", resultFilters["viewport_absent"]},
	{"slow_response", resultFilters["slow_response"]}, {"description_missing", issueIndexable + " AND " + resultFilters["description_missing"]},
	{"h1_missing", issueIndexable + " AND " + resultFilters["h1_missing"]}, {"images_alt", issueIndexable + " AND r.images_missing_alt>0"},
}

type liveFinding struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Priority string `json:"priority"`
	Count    int    `json:"count"`
}

// live описує аудит, що триває: перевірені сторінки кольором найгіршої знахідки
// та кількість знахідок. Повний підсумок рахується після завершення.
func (s *webServer) live(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tone, counts := "CASE", "COUNT(*)"
	byPriority := map[string]string{}
	findings := make([]liveFinding, len(liveChecks))
	describe := func(key string) liveFinding {
		at := slices.IndexFunc(auditIssues, func(issue auditIssue) bool { return issue.Key == key })
		return liveFinding{Key: key, Title: auditIssues[at].Title, Priority: auditIssues[at].Priority}
	}
	for i, check := range liveChecks {
		findings[i] = describe(check.key)
		counts += ",COUNT(*) FILTER(WHERE " + check.where + ")"
		if priority := findings[i].Priority; byPriority[priority] == "" {
			byPriority[priority] = check.where
		} else {
			byPriority[priority] += " OR " + check.where
		}
	}
	for i, priority := range issuePriorities {
		if where := byPriority[priority.Key]; where != "" {
			tone += " WHEN " + where + " THEN " + string(rune('0'+i))
		}
	}
	const from = ` FROM audit_results r WHERE r.run_id=$1 AND r.scan_status NOT IN ('redirect','file','blocked_by_robots')`
	checked := 0
	dest := []any{&checked}
	for i := range findings {
		dest = append(dest, &findings[i].Count)
	}
	if err := s.pool.QueryRow(ctx, "SELECT "+counts+from, id).Scan(dest...); err != nil {
		webDBError(w, err)
		return
	}
	rows, err := s.pool.Query(ctx, "SELECT "+tone+" ELSE 9 END"+from+" ORDER BY r.created_at,r.target_id LIMIT $2", id, liveTileLimit)
	if err != nil {
		webDBError(w, err)
		return
	}
	tiles, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		webDBError(w, err)
		return
	}
	// Назва сайту потрібна з першої секунди, коли підсумку ще немає.
	var origin, first string
	var total int
	var resources bool // чи буде після сторінок другий етап
	broken, foreign := describe("broken_resources"), describe("broken_external")
	if err = s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT origin FROM audit_site_crawls WHERE run_id=$1),''),
		COALESCE((SELECT request_url FROM audit_run_targets WHERE run_id=$1 ORDER BY target_id LIMIT 1),''),total_urls,
		COALESCE((SELECT check_resources FROM audit_site_crawls WHERE run_id=$1),FALSE),
		(SELECT COUNT(*) FROM audit_resources WHERE run_id=$1 AND state='broken' AND internal),
		(SELECT COUNT(*) FROM audit_resources WHERE run_id=$1 AND state='broken' AND NOT internal) FROM audit_runs WHERE id=$1`, id).
		Scan(&origin, &first, &total, &resources, &broken.Count, &foreign.Count); err != nil {
		webDBError(w, err)
		return
	}
	label := siteLabel(cmp.Or(origin, redactURL(first)))
	if origin == "" && total > 1 {
		label += ", " + ukrainianCount(total, "адреса", "адреси", "адрес")
	}
	findings = slices.DeleteFunc(append(findings, broken, foreign), func(f liveFinding) bool { return f.Count == 0 })
	writeWebJSON(w, 200, map[string]any{"label": label, "checked": checked, "tiles": tiles, "found": findings, "resources": resources})
}

type compareSide struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Score  *float64  `json:"score"`
	Total  int       `json:"total"`
	Pages  int       `json:"pages"`
	Before bool      `json:"before_fixes,omitempty"`
}

type compareIssue struct {
	ID       string  `json:"id"`
	Priority string  `json:"priority"`
	Title    string  `json:"title"`
	Act      string  `json:"act"`
	Before   int     `json:"before"`
	After    int     `json:"after"`
	Closed   int     `json:"closed"`
	Fresh    int     `json:"fresh"`
	Unseen   int     `json:"unseen"`
	Points   float64 `json:"points"`
}

type overviewDiff struct {
	Closed int            `json:"closed"`
	Fresh  int            `json:"fresh"`
	Unseen int            `json:"unseen"`
	Left   map[string]int `json:"left"`
	Issues []compareIssue `json:"issues"`
}

// diffOverviews порівнює два підсумки за адресами. Сторінку, якої новий аудит не
// бачив, не названо виправленою: про неї просто нічого не відомо.
func diffOverviews(before, after *siteOverview) overviewDiff {
	diff := overviewDiff{Left: map[string]int{}, Issues: []compareIssue{}}
	_, beforePaths := before.mainPages()
	_, afterPaths := after.mainPages()
	seen := map[string]bool{}
	for _, path := range afterPaths {
		seen[path] = true
	}
	unknown := map[string]bool{}
	for _, check := range after.Unknown {
		unknown[check.Key] = true
	}
	compared := func(id string) compareIssue {
		a, b := before.issue(id), after.issue(id)
		one := a
		if b != nil {
			one = b
		}
		item := compareIssue{ID: id, Priority: one.Priority, Title: one.Title, Act: one.Act}
		if a != nil {
			item.Before, item.Points, item.Act = a.Count, a.Points, a.Act
		}
		if b != nil {
			item.After, item.Points = b.Count, item.Points-b.Points
		}
		switch pages := (a == nil || len(a.Keys) == 0) && (b == nil || len(b.Keys) == 0); {
		case a != nil && b == nil && unknown[a.Key]:
			item.Unseen = a.Count
		case pages:
			had, has := map[string]bool{}, map[string]bool{}
			if a != nil {
				for _, page := range a.Targets {
					had[beforePaths[page]] = true
				}
			}
			if b != nil {
				for _, page := range b.Targets {
					has[afterPaths[page]] = true
				}
			}
			for path := range had {
				switch {
				case has[path]:
				case seen[path] || after.Partial == "":
					item.Closed++
				default:
					item.Unseen++
				}
			}
			for path := range has {
				if !had[path] {
					item.Fresh++
				}
			}
		default:
			had, has := map[uint32]bool{}, map[uint32]bool{}
			if a != nil {
				for _, key := range a.Keys {
					had[key] = true
				}
			}
			if b != nil {
				for _, key := range b.Keys {
					has[key] = true
					if !had[key] {
						item.Fresh++
					}
				}
			}
			for key := range had {
				if !has[key] {
					item.Closed++
				}
			}
			// Той самий доказ міг змінити лише числа, наприклад кількість сторінок.
			same := min(item.Closed, item.Fresh)
			item.Closed, item.Fresh = item.Closed-same, item.Fresh-same
		}
		return item
	}
	handled := map[string]bool{}
	for _, side := range []*siteOverview{after, before} {
		for _, issue := range side.Issues {
			if handled[issue.ID] || issue.Review {
				continue
			}
			handled[issue.ID] = true
			item := compared(issue.ID)
			diff.Closed, diff.Fresh, diff.Unseen = diff.Closed+item.Closed, diff.Fresh+item.Fresh, diff.Unseen+item.Unseen
			diff.Left[item.Priority] += item.After
			diff.Issues = append(diff.Issues, item)
		}
	}
	return diff
}

func (o *siteOverview) remarks() int {
	total := 0
	for _, issue := range o.Issues {
		if !issue.Review {
			total += issue.Count
		}
	}
	return total
}

func (s *webServer) compare(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	with := r.URL.Query().Get("with")
	if with != "" && !runIDPattern.MatchString(with) {
		writeWebError(w, 400, "invalid_run_id", "Некоректний ID аудиту")
		return
	}
	result, err := s.compareAudits(r.Context(), id, with)
	if err != nil {
		webOverviewError(w, err)
		return
	}
	writeWebJSON(w, 200, result)
}

func (s *webServer) compareAudits(ctx context.Context, id, with string) (map[string]any, error) {
	after, err := s.currentOverview(ctx, id)
	if err != nil {
		return nil, err
	}
	run, err := loadWebRun(ctx, s.pool, s.cfg, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT o.run_id::TEXT,a.started_at,o.score,o.pages FROM audit_overviews o JOIN audit_runs a ON a.id=o.run_id
		WHERE o.site_key=$1 AND a.started_at<$2 AND a.status IN ('completed','completed_with_errors') AND NOT EXISTS(SELECT 1 FROM audit_rechecks c WHERE c.run_id=a.id)
		ORDER BY a.started_at DESC LIMIT 30`, after.SiteKey, run.StartedAt)
	if err != nil {
		return nil, err
	}
	sides := []compareSide{}
	var side compareSide
	if _, err = pgx.ForEachRow(rows, []any{&side.ID, &side.At, &side.Score, &side.Pages}, func() error {
		sides = append(sides, side)
		side.Score = nil
		return nil
	}); err != nil {
		return nil, err
	}
	var rechecked bool
	var taken *string
	if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM audit_rechecks WHERE parent_run_id=$1 AND result IS NOT NULL),
		(SELECT p.taken_run_id::TEXT FROM site_plan_items p JOIN audit_runs a ON a.id=p.taken_run_id WHERE p.site_key=$2 AND p.state<>'ignored' ORDER BY a.started_at LIMIT 1)`, id, after.SiteKey).Scan(&rechecked, &taken); err != nil {
		return nil, err
	}
	raw, err := s.loadOverview(ctx, id)
	if err != nil {
		return nil, err
	}
	if rechecked {
		sides = slices.Insert(sides, 0, compareSide{ID: id, At: run.StartedAt, Score: raw.Score, Pages: raw.Checked, Before: true})
	}
	result := map[string]any{"candidates": sides, "before": nil,
		"after": compareSide{ID: id, At: run.StartedAt, Score: after.Score, Total: after.remarks(), Pages: after.Checked}}
	if len(sides) == 0 {
		return result, nil
	}
	// Без явного вибору порівнюємо з аудитом, з якого почався план.
	at := -1
	for _, wanted := range []*string{&with, taken} {
		if wanted != nil && *wanted != "" && at < 0 {
			at = slices.IndexFunc(sides, func(side compareSide) bool { return side.ID == *wanted })
		}
	}
	if with != "" && (at < 0 || sides[at].ID != with) {
		return nil, pgx.ErrNoRows
	}
	chosen := sides[max(0, at)]
	before := raw
	if chosen.ID != id {
		if before, err = s.loadOverview(ctx, chosen.ID); err != nil {
			if errors.Is(err, errAuditRunning) {
				return nil, pgx.ErrNoRows
			}
			return nil, err
		}
	}
	chosen.Score, chosen.Total = before.Score, before.remarks()
	result["before"], result["diff"] = chosen, diffOverviews(before, after)
	return result, nil
}
