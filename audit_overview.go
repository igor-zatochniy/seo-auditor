package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// overviewVersion змінюється разом із формулою, перевірками або форматом підсумку.
	overviewVersion     = 4
	overviewRows        = 50 // прикладів на одну правку; решта є в експорті
	overviewKeys        = 5000
	overviewSections    = 9
	templateShare       = 0.5
	templatePages       = 8
	otherSectionName    = "Інше"
	overviewNotIndexing = `COALESCE(r.geo_signals->'search'->>'google_indexing','')='blocked'`
)

type overviewRow struct {
	Page  int64  `json:"page,omitempty"`
	URL   string `json:"url"`
	HTTP  string `json:"http,omitempty"`
	Found string `json:"found,omitempty"`
}

type overviewIssue struct {
	// ID відрізняє групи однієї перевірки з різною серйозністю: noindex і noindex-low.
	ID       string  `json:"id"`
	Key      string  `json:"key"`
	Priority string  `json:"priority"`
	Title    string  `json:"title"`
	Act      string  `json:"act"`
	Why      string  `json:"why"`
	Fix      string  `json:"fix"`
	Now      string  `json:"now,omitempty"`
	Want     string  `json:"want"`
	Who      string  `json:"who"`
	Summary  string  `json:"summary,omitempty"`
	Count    int     `json:"count"`
	Pages    int     `json:"pages"`
	Share    float64 `json:"share"`
	Points   float64 `json:"points"`
	// Once — досить однієї правки: у шаблоні або в налаштуваннях сервера.
	Once   string `json:"once,omitempty"`
	Review bool   `json:"review,omitempty"`
	// Local — проблему доводить сама сторінка, тож її можна перевірити окремо від сайту.
	Local bool          `json:"local,omitempty"`
	Rows  []overviewRow `json:"rows"`
	// Targets — сторінки на карті; Keys — ознаки рядків, які не є сторінками.
	Targets []int64  `json:"targets,omitempty"`
	Keys    []uint32 `json:"keys,omitempty"`
	// Outside — сторінки поза основними: вони розширюють знаменник частки.
	Outside int `json:"outside,omitempty"`
	// Kinds — скільки серед них ключових: головна, категорії, послуги.
	Kinds map[string]int `json:"kinds,omitempty"`
	// Hidden — через цю проблему Google не покаже сторінку взагалі.
	Hidden bool `json:"hidden,omitempty"`
	// Site — частку рахує не кількість сторінок, а сама перевірка.
	Site bool `json:"site,omitempty"`
	// Route і Snippet показують доказ так, як його бачать люди й боти.
	Route   *issueRoute   `json:"route,omitempty"`
	Snippet *issueSnippet `json:"snippet,omitempty"`
}

type overviewPage struct {
	ID   int64
	Path string
	Code int
	// Main — сторінка, яку Google може показати; від таких рахується частка.
	Main bool
	// Kind — ключова сторінка: головна, категорія або послуга. Решта без позначки.
	Kind string
}

// MarshalJSON стискає сторінку до [номер, адреса, код, основна, тип]: на великому
// сайті таких записів десятки тисяч, тому порожній тип не пишемо.
func (p overviewPage) MarshalJSON() ([]byte, error) {
	main := 0
	if p.Main {
		main = 1
	}
	if p.Kind != "" {
		return json.Marshal([5]any{p.ID, p.Path, p.Code, main, p.Kind})
	}
	return json.Marshal([4]any{p.ID, p.Path, p.Code, main})
}

func (p *overviewPage) UnmarshalJSON(raw []byte) error {
	main := 0
	if err := json.Unmarshal(raw, &[]any{&p.ID, &p.Path, &p.Code, &main, &p.Kind}); err != nil {
		return err
	}
	p.Main = main == 1
	return nil
}

type overviewSection struct {
	Name  string         `json:"name"`
	Pages []overviewPage `json:"pages"`
}

type siteOverview struct {
	SiteKey string   `json:"site_key"`
	Label   string   `json:"label"`
	Origin  string   `json:"origin,omitempty"`
	Score   *float64 `json:"score"`
	// Base — основні сторінки, від яких рахується частка.
	Base     int               `json:"base"`
	Checked  int               `json:"checked"`
	Issues   []overviewIssue   `json:"issues"`
	Sections []overviewSection `json:"sections"`
	States   []auditCheckTotal `json:"states"`
	Unknown  []auditCheck      `json:"unknown"`
	Partial  string            `json:"partial,omitempty"`
	// PageLimit — ліміт сторінок, через який обхід не дійшов до решти сайту.
	PageLimit int `json:"page_limit,omitempty"`
	// FilesPartial — картинки й чужі посилання перевірено не всі: вийшов час або крок пропущено.
	FilesPartial bool        `json:"files_partial,omitempty"`
	Notice       *siteNotice `json:"notice,omitempty"`
	// NotChecked — сторінки, які не вдалося перевірити з вини мережі або захисту сайту.
	NotChecked *overviewIssue `json:"not_checked,omitempty"`
}

// reachSQL повертає сторінки, на яких проблему видно, якщо рядок звіту описує не
// сторінку, а посилання або картинку.
var reachSQL = map[string]string{
	"broken_links": `SELECT DISTINCT e.from_target_id FROM audit_site_edges e JOIN audit_site_nodes n ON n.run_id=e.run_id AND n.url_fingerprint=e.to_fingerprint
		JOIN audit_results r ON r.run_id=n.run_id AND r.target_id=n.target_id
		WHERE e.run_id=$1 AND e.is_internal AND e.kind='link' AND r.status_code BETWEEN 400 AND 499 AND e.from_target_id<>r.target_id`,
	"redirect_links": `SELECT DISTINCT e.from_target_id FROM audit_site_edges e JOIN audit_site_nodes n ON n.run_id=e.run_id AND n.url_fingerprint=e.to_fingerprint
		JOIN audit_results r ON r.run_id=n.run_id AND r.target_id=n.target_id
		WHERE e.run_id=$1 AND e.is_internal AND e.kind='link' AND r.scan_status='redirect' AND e.from_target_id<>r.target_id`,
	"images_alt":       "SELECT r.target_id FROM audit_results r WHERE r.run_id=$1 AND " + issueIndexable + " AND r.images_missing_alt>0",
	"images_empty_alt": "SELECT r.target_id FROM audit_results r WHERE r.run_id=$1 AND " + issueIndexable + " AND COALESCE((r.checks->>'images_empty_alt')::INT,0)>0",
}

// siteOnlyIssues спираються на решту сайту, хоча описують окрему сторінку: спільні
// блоки шаблону або відповідь іншої адреси.
var siteOnlyIssues = []string{"thin_content", "canonical_broken", "orphan", "deep_page"}

type issueCollector struct {
	issue  overviewIssue
	pages  map[int64]bool
	mostly int // найбільше сторінок, яких стосується один рядок
	keys   map[uint32]bool
	first  auditIssueRow
}

var evidenceDigits = regexp.MustCompile(`\d+`)

// rowKey впізнає той самий рядок у різних аудитах. Числа в доказі, наприклад
// кількість посилань, змінюються щоразу, тому їх не враховує.
func rowKey(row auditIssueRow) uint32 {
	h := fnv.New32a()
	line, _, _ := strings.Cut(row.Evidence, "\n")
	line = evidenceDigits.ReplaceAllString(line, "#")
	_, _ = h.Write([]byte(row.URL + "\n" + line))
	return h.Sum32()
}

// loadOverviewPages читає сторінки аудиту. Редиректи, файли та закриті в
// robots.txt адреси — не сторінки сайту, тому на карту вони не потрапляють.
func loadOverviewPages(ctx context.Context, q reportQuerier, id string) ([]overviewPage, []string, error) {
	rows, err := q.Query(ctx, `SELECT r.target_id,r.safe_url,COALESCE(r.status_code,0),`+parsedPagePredicate+` AND NOT (`+overviewNotIndexing+`)
		FROM audit_results r WHERE r.run_id=$1 AND r.scan_status NOT IN ('redirect','file','blocked_by_robots') ORDER BY r.target_id`, id)
	if err != nil {
		return nil, nil, fmt.Errorf("read overview pages: %w", err)
	}
	var pages []overviewPage
	var urls []string
	var page overviewPage
	var address string
	_, err = pgx.ForEachRow(rows, []any{&page.ID, &address, &page.Code, &page.Main}, func() error {
		address = redactURL(address)
		page.Path = addressPath(address)
		pages, urls = append(pages, page), append(urls, address)
		return nil
	})
	return pages, urls, err
}

var languageSegment = regexp.MustCompile(`^[a-z]{2}(-[a-z]{2,4})?$`)

// sectionName — перша частина адреси. Мовну версію доповнює наступною частиною,
// інакше весь сайт опинився б у двох розділах: /uk/ і /ru/.
func sectionName(raw string, severalHosts bool) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "/"
	}
	if severalHosts {
		return strings.TrimPrefix(u.Hostname(), "www.")
	}
	path, _, _ := strings.Cut(addressPath(raw), "?")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	nested := len(parts) > 1 || strings.HasSuffix(path, "/")
	switch {
	case parts[0] == "":
		return "/"
	case languageSegment.MatchString(strings.ToLower(parts[0])) && len(parts) > 1:
		if len(parts) > 2 || strings.HasSuffix(path, "/") {
			return "/" + parts[0] + "/" + parts[1] + "/"
		}
		return "/" + parts[0] + "/"
	case languageSegment.MatchString(strings.ToLower(parts[0])), nested:
		return "/" + parts[0] + "/"
	}
	return "/"
}

func groupOverviewPages(pages []overviewPage, urls []string) []overviewSection {
	hosts := map[string]bool{}
	for _, raw := range urls {
		if u, err := url.Parse(raw); err == nil {
			hosts[strings.TrimPrefix(u.Hostname(), "www.")] = true
		}
	}
	groups := map[string]*overviewSection{}
	var sections []*overviewSection
	for i, page := range pages {
		name := sectionName(urls[i], len(hosts) > 1)
		if groups[name] == nil {
			groups[name] = &overviewSection{Name: name}
			sections = append(sections, groups[name])
		}
		if len(hosts) > 1 {
			if u, err := url.Parse(urls[i]); err == nil {
				page.Path = u.Hostname() + page.Path
			}
		}
		groups[name].Pages = append(groups[name].Pages, page)
	}
	slices.SortStableFunc(sections, func(a, b *overviewSection) int { return cmp.Compare(len(b.Pages), len(a.Pages)) })
	result := make([]overviewSection, 0, min(len(sections), overviewSections))
	other := overviewSection{Name: otherSectionName}
	for i, section := range sections {
		if i < overviewSections-1 && (len(section.Pages) > 1 || len(sections) <= overviewSections) || len(sections) <= overviewSections {
			result = append(result, *section)
			continue
		}
		other.Pages = append(other.Pages, section.Pages...)
	}
	if len(other.Pages) > 0 {
		result = append(result, other)
	}
	return result
}

// overviewSite визначає, якому сайту належить аудит. Список адрес повторюють
// цілком, тому його ключ — самі адреси.
func overviewSite(ctx context.Context, q reportQuerier, id string) (key, label, origin string, err error) {
	err = q.QueryRow(ctx, `SELECT origin FROM audit_site_crawls WHERE run_id=$1`, id).Scan(&origin)
	if err == nil {
		label = siteLabel(origin)
		return "site:" + label, label, origin, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", err
	}
	var hash, first string
	var total int
	if err = q.QueryRow(ctx, `SELECT COALESCE(md5(string_agg(encode(r.target_fingerprint,'hex'),'' ORDER BY r.target_fingerprint)),''),
		COALESCE((array_agg(r.safe_url ORDER BY r.target_id))[1],''),COUNT(*) FROM audit_results r WHERE r.run_id=$1`, id).Scan(&hash, &first, &total); err != nil {
		return "", "", "", err
	}
	if total == 0 {
		return "list:" + id, "Список адрес", "", nil
	}
	first = redactURL(first)
	label = siteLabel(first)
	if total == 1 {
		if path := addressPath(first); path != "/" {
			label += path
		}
	} else {
		label += ", " + ukrainianCount(total, "адреса", "адреси", "адрес")
	}
	return "list:" + hash, label, "", nil
}

func siteLabel(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return origin
	}
	return strings.TrimPrefix(strings.ToLower(u.Host), "www.")
}

func buildOverview(ctx context.Context, q reportQuerier, run webRun) (*siteOverview, error) {
	overview := &siteOverview{Issues: []overviewIssue{}, Unknown: []auditCheck{}}
	var err error
	if overview.SiteKey, overview.Label, overview.Origin, err = overviewSite(ctx, q, run.ID); err != nil {
		return nil, fmt.Errorf("read overview site: %w", err)
	}
	if overview.Notice, err = loadSiteNotice(ctx, q, run.ID); err != nil {
		return nil, err
	}
	facts, err := loadCheckFacts(ctx, q, run.ID)
	if err != nil {
		return nil, err
	}
	pages, urls, err := loadOverviewPages(ctx, q, run.ID)
	if err != nil {
		return nil, err
	}
	types, err := loadPageKinds(ctx, q, run.ID)
	if err != nil {
		return nil, err
	}
	base, known := map[int64]bool{}, map[int64]bool{}
	for i := range pages {
		page := &pages[i]
		if kind := types.kinds[page.ID]; keyPage(kind) {
			page.Kind = kind
		}
		known[page.ID] = true
		if page.Main {
			base[page.ID] = true
		}
	}
	overview.Base, overview.Checked, overview.Sections = len(base), len(pages), groupOverviewPages(pages, urls)
	var checks []auditCheck
	for _, issue := range auditIssues {
		found, check, err := collectOverviewIssue(ctx, q, run.ID, issue, base, known, types.kinds, facts)
		if err != nil {
			return nil, err
		}
		if issue.Key == issueNotChecked {
			if len(found) > 0 {
				overview.NotChecked = &found[0]
			}
			continue
		}
		overview.Issues = append(overview.Issues, found...)
		checks = append(checks, check)
		if check.State == checkInsufficient || check.State == checkPartial {
			overview.Unknown = append(overview.Unknown, check)
		}
	}
	if err = describeSnippets(ctx, q, run.ID, overview.Issues); err != nil {
		return nil, err
	}
	overview.States, overview.FilesPartial = checkTotals(checks), facts.ResourcesState == resourcesStatePartial
	if c := facts.Coverage; c != nil && c.Partial && !c.nearlyComplete() {
		overview.Partial = "Перевірено не весь сайт"
		if c.PageLimit {
			overview.PageLimit = c.MaxPages
		}
		if len(c.Reasons) > 0 {
			overview.Partial += ": " + strings.Join(c.Reasons, "; ")
		}
		overview.Partial += "."
	}
	overview.finish()
	return overview, nil
}

// finish рахує оцінку й порядок правок. Його повторюють після часткової перевірки.
func (o *siteOverview) finish() {
	o.Score = siteScore(o.Base, o.Issues)
	rank := map[string]int{}
	for i, priority := range issuePriorities {
		rank[priority.Key] = i
	}
	// Важливість уже закладено в бали, тому вони й задають порядок роботи.
	slices.SortStableFunc(o.Issues, func(a, b overviewIssue) int {
		return cmp.Or(cmp.Compare(b.Points, a.Points), cmp.Compare(rank[a.Priority], rank[b.Priority]))
	})
}

func collectOverviewIssue(ctx context.Context, q reportQuerier, id string, issue auditIssue, base, known map[int64]bool, kinds map[int64]string, facts *checkFacts) ([]overviewIssue, auditCheck, error) {
	groups := map[string]*issueCollector{}
	count := 0
	err := visitIssueRows(ctx, q, id, issue, func(row auditIssueRow) error {
		group := groups[row.Priority]
		if group == nil {
			group = &issueCollector{pages: map[int64]bool{}, keys: map[uint32]bool{}, issue: overviewIssue{ID: issue.Key, Key: issue.Key,
				Priority: row.Priority, Title: issue.Title, Fix: issue.Fix, Review: issueNeedsReview(issue.Key, row.Priority)}}
			if row.Priority != issue.Priority {
				group.issue.ID += "-" + row.Priority
			}
			groups[row.Priority] = group
		}
		count++
		group.add(row)
		return nil
	})
	if err != nil {
		return nil, auditCheck{}, err
	}
	check, err := describeCheck(ctx, q, id, issue, count, facts)
	if err != nil {
		return nil, check, err
	}
	if sql := reachSQL[issue.Key]; sql != "" && len(groups) > 0 {
		rows, err := q.Query(ctx, sql, id)
		if err != nil {
			return nil, check, fmt.Errorf("read pages of %s: %w", issue.Key, err)
		}
		targets, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return nil, check, fmt.Errorf("read pages of %s: %w", issue.Key, err)
		}
		for _, group := range groups {
			for _, target := range targets {
				group.pages[target] = true
			}
		}
	}
	var result []overviewIssue
	for _, priority := range issuePriorities {
		if group := groups[priority.Key]; group != nil {
			result = append(result, group.finish(issue, count, base, known, kinds, facts, check.Summary))
		}
	}
	return result, check, nil
}

func (c *issueCollector) add(row auditIssueRow) {
	if c.issue.Count == 0 {
		c.first = row
	}
	c.issue.Count++
	if len(c.issue.Rows) < overviewRows {
		c.issue.Rows = append(c.issue.Rows, overviewRow{Page: row.TargetID, URL: row.URL, HTTP: row.HTTP, Found: row.Evidence})
	}
	if len(c.keys) < overviewKeys {
		c.keys[rowKey(row)] = true
	}
	switch {
	case len(row.Pages) > 0:
		for _, page := range row.Pages {
			c.pages[page] = true
		}
	case row.TargetID != 0 && row.Reach == 0:
		c.pages[row.TargetID] = true
	}
	c.mostly = max(c.mostly, row.Reach)
}

func (c *issueCollector) finish(issue auditIssue, total int, base, known map[int64]bool, kinds map[int64]string, facts *checkFacts, summary string) overviewIssue {
	result, advice := c.issue, issueAdvices[issue.Key]
	first := ""
	if len(result.Rows) > 0 {
		first = result.Rows[0].URL
	}
	result.Act, result.Why, result.Want, result.Who = advice.action(result.Count, first, result.Review), advice.Why, advice.Want, advice.Who
	result.Now, result.Summary = advice.Now, summary
	affected := map[int64]bool{}
	for page := range c.pages {
		if known[page] {
			affected[page] = true
			result.Targets = append(result.Targets, page)
			if !base[page] {
				result.Outside++
			}
		}
	}
	slices.Sort(result.Targets)
	result.Pages, result.Share = len(affected), pageShare(affected, base, kinds)
	group := float64(result.Count) / float64(max(1, total))
	switch issue.Key {
	case "sitemap_errors":
		result.Share, result.Site = float64(result.Count)/float64(max(1, facts.SitemapPages)), true
	case "unknown_url_ok", "host_variants":
		result.Share, result.Site = group, true
	case "security_headers":
		result.Share, result.Site = float64(result.Count)/float64(len(securityHeaderChecks)), true
	case "mobile_differs":
		if facts.SiteChecks != nil && facts.SiteChecks.Mobile != nil {
			result.Share, result.Site = float64(result.Count)/float64(max(1, facts.SiteChecks.Mobile.Compared)), true
		}
	case "traffic_loss":
		result.Share, result.Site = group*float64(facts.Traffic.lostClicks)/float64(max(1, facts.Traffic.clicks)), true
	case "redirect_chain":
		result.Share, result.Site = float64(result.Count)/float64(max(1, len(base)+result.Count)), true
	case "ai_search_blocked", "broken_resources", "broken_external":
		// Перелік сторінок файлу обмежено, а кількість відома точно. Файли можуть
		// стояти на тих самих сторінках, тому беремо найпоширеніший, а не суму.
		result.Pages = max(result.Pages, c.mostly)
		result.Share, result.Site = float64(result.Pages)/float64(max(1, len(base))), true
	}
	result.Share = min(1, result.Share)
	result.Points = issuePoints(issue.Key, result.Priority, result.Share)
	switch {
	case advice.Setting:
		result.Once = "setting"
	case advice.Template && (result.Site && result.Share >= templateShare || !result.Site && pageShare(affected, base, nil) >= templateShare) && result.Pages >= templatePages && (c.mostly == 0 || float64(c.mostly) >= templateShare*float64(len(base))):
		result.Once = "template"
	}
	// Окремо від сайту можна довести лише те, що видно на самій сторінці.
	result.Local = !slices.Contains(siteOnlyIssues, issue.Key) && issue.rows == nil && reachSQL[issue.Key] == "" && issue.needs&^(needResults|needMarkup) == 0 && result.Count == len(affected)
	if result.Count != result.Pages || result.Site || reachSQL[issue.Key] != "" {
		for key := range c.keys {
			result.Keys = append(result.Keys, key)
		}
		slices.Sort(result.Keys)
	}
	result.Route = describeRoute(issue.Key, c.first, len(base))
	result.Hidden = !result.Review && slices.Contains(hidingIssues, issue.Key)
	if !result.Site && reachSQL[issue.Key] == "" {
		result.Kinds = countKinds(affected, kinds)
	}
	return result
}

// overviewInputs каже, з яких даних зроблено підсумок. Імпорт трафіку або
// продовження зупиненого аудиту змінюють відповідь, і підсумок будується знову.
func overviewInputs(ctx context.Context, q reportQuerier, id string) (string, error) {
	var status, inputs string
	err := q.QueryRow(ctx, `SELECT r.status,concat_ws('|',$2::TEXT,r.status,r.total_urls,r.successful_urls,r.failed_urls,EXTRACT(EPOCH FROM r.finished_at)::TEXT,
		(SELECT COUNT(*) FROM audit_search_imports i WHERE i.run_id=r.id),(SELECT COALESCE(SUM(p.clicks),0) FROM audit_search_pages p WHERE p.run_id=r.id))
		FROM audit_runs r WHERE r.id=$1`, id, fmt.Sprint(overviewVersion)).Scan(&status, &inputs)
	if err == nil && status == auditRunStatusRunning {
		return "", errAuditRunning
	}
	return inputs, err
}

var errAuditRunning = errors.New("audit is running")

// loadOverview віддає збережений підсумок або будує його. Одночасно працює лише
// одна побудова: вона читає всі сторінки й порівнює їхні тексти.
func (s *webServer) loadOverview(ctx context.Context, id string) (*siteOverview, error) {
	overview, err := s.savedOverview(ctx, id)
	if err != nil || overview != nil {
		return overview, err
	}
	s.overviewBuild.Lock()
	defer s.overviewBuild.Unlock()
	if overview, err = s.savedOverview(ctx, id); err != nil || overview != nil {
		return overview, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer rollbackSiteTransaction(tx, s.cfg)
	inputs, err := overviewInputs(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	run, err := scanWebRun(tx.QueryRow(ctx, "SELECT "+webRunColumns+" FROM audit_runs run WHERE run.id=$1", id, effectiveStaleRunThreshold(s.cfg).String()))
	if err != nil {
		return nil, err
	}
	started := time.Now()
	if overview, err = buildOverview(ctx, tx, run); err != nil {
		return nil, err
	}
	if err = saveOverview(ctx, tx, id, inputs, overview); err != nil {
		return nil, err
	}
	if err = confirmPlan(ctx, tx, run, overview); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	logOverview(id, overview, time.Since(started))
	return overview, nil
}

func (s *webServer) savedOverview(ctx context.Context, id string) (*siteOverview, error) {
	inputs, err := overviewInputs(ctx, s.pool, id)
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = s.pool.QueryRow(ctx, `SELECT body FROM audit_overviews WHERE run_id=$1 AND inputs=$2`, id, inputs).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var overview siteOverview
	if err = json.Unmarshal(raw, &overview); err != nil {
		return nil, fmt.Errorf("decode overview: %w", err)
	}
	return &overview, nil
}

func (o *siteOverview) problems() (total, serious int) {
	for _, issue := range o.Issues {
		if issue.Review {
			continue
		}
		total++
		if issue.Priority == issueCritical || issue.Priority == issueHigh {
			serious++
		}
	}
	return total, serious
}

func saveOverview(ctx context.Context, tx pgx.Tx, id, inputs string, overview *siteOverview) error {
	raw, err := json.Marshal(overview)
	if err != nil {
		return err
	}
	total, serious := overview.problems()
	_, err = tx.Exec(ctx, `INSERT INTO audit_overviews(run_id,site_key,label,inputs,score,pages,problems,serious,body) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT(run_id) DO UPDATE SET site_key=EXCLUDED.site_key,label=EXCLUDED.label,inputs=EXCLUDED.inputs,score=EXCLUDED.score,pages=EXCLUDED.pages,
		 problems=EXCLUDED.problems,serious=EXCLUDED.serious,body=EXCLUDED.body,built_at=CURRENT_TIMESTAMP`,
		id, overview.SiteKey, overview.Label, inputs, overview.Score, overview.Checked, total, serious, raw)
	if err != nil {
		return fmt.Errorf("save overview: %w", err)
	}
	return nil
}
