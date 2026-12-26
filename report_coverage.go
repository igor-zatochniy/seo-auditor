package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Обхід неповний, лише коли аудитор не дійшов до сторінок сайту або сайт їх не
// показав. Видалені сторінки, файли, nofollow і заборони robots.txt — це
// результат перевірки, а не прогалина в ній.
const siteUnansweredSQL = `(SELECT COUNT(*) FROM audit_site_nodes sn JOIN audit_results sr USING(run_id,target_id)
 WHERE sn.run_id=s.run_id AND (sr.scan_status='failed' OR sr.status_code>=400 AND sr.status_code NOT IN (404,410)))`

// Сторінка без результату — та, до якої не дійшла черга: сайт тут ні до чого.
const siteUnvisitedSQL = `(SELECT COUNT(*) FROM audit_site_nodes sn WHERE sn.run_id=s.run_id
 AND NOT EXISTS(SELECT 1 FROM audit_results sr WHERE sr.run_id=sn.run_id AND sr.target_id=sn.target_id))`

const siteTruncatedSQL = `(SELECT COUNT(*) FROM audit_site_nodes sn WHERE sn.run_id=s.run_id AND sn.links_truncated)`

const siteDeferredSQL = `(s.limit_reached OR EXISTS(SELECT 1 FROM audit_crawl_inventory ci WHERE ci.run_id=s.run_id AND (ci.deferred&3)>0 AND (ci.deferred&24)=0
 AND COALESCE(ci.url_shape->>'resource_hint','')<>'true' AND NOT EXISTS(SELECT 1 FROM audit_site_nodes cn WHERE cn.run_id=ci.run_id AND cn.url_fingerprint=ci.fingerprint)))`

const siteExcludedSQL = `(SELECT COUNT(*) FROM audit_crawl_inventory ci WHERE ci.run_id=s.run_id AND (ci.deferred&8)>0
 AND NOT EXISTS(SELECT 1 FROM audit_site_nodes cn WHERE cn.run_id=ci.run_id AND cn.url_fingerprint=ci.fingerprint))`

const siteGraphPartialSQL = `NOT s.graph_ready OR s.sitemap_state IN ('pending','partial') OR ar.status NOT IN ('completed','completed_with_errors')
 OR ` + siteDeferredSQL + ` OR ` + siteTruncatedSQL + `>0 OR ` + siteUnansweredSQL + `>0 OR ` + siteUnvisitedSQL + `>0 OR ` + siteExcludedSQL + `>0`

type reportCoverage struct {
	Root     string `json:"root"`
	MaxPages int    `json:"max_pages"`
	MaxDepth int    `json:"max_depth"`
	Known    int64  `json:"known"`
	// Expected — сторінки, які обхід мав перевірити: без файлів, nofollow і винятків.
	Expected         int64   `json:"expected"`
	Checked          int64   `json:"checked"`
	SitemapKnown     int64   `json:"sitemap_known"`
	SitemapChecked   int64   `json:"sitemap_checked"`
	SitemapPercent   float64 `json:"sitemap_percent"`
	ResourceHints    int64   `json:"resource_hints"`
	UnsupportedTypes int64   `json:"unsupported_type"`
	Excluded         int64   `json:"excluded"`
	SkippedVariants  int64   `json:"skipped_variants"`
	SitemapState     string  `json:"sitemap_state"`
	Partial          bool    `json:"partial"`
	PageLimit        bool    `json:"page_limit"`
	GraphPartial     bool    `json:"graph_partial"`
	Warning          string  `json:"warning"`
	// Reasons коротко пояснює, чого саме бракує в неповному обході.
	Reasons []string `json:"reasons,omitempty"`
	// Missed — відомі сторінки без перевірки, коли іншого в обході не бракує;
	// Unanswered — ті з них, які не показав сам сайт.
	Missed     int64 `json:"-"`
	Unanswered int64 `json:"-"`
}

// nearlyComplete: одна сторінка з тисячі, яка не відповіла або не вмістилась у
// ліміт, не заважає висновку про решту сайту, якщо про неї сказано поруч.
func (c *reportCoverage) nearlyComplete() bool {
	return c.Missed > 0 && c.Missed*100 <= c.Expected
}

func (c *reportCoverage) missedNote() string {
	reason := "спрацював ліміт аудиту"
	if c.Missed == c.Unanswered {
		reason = "сайт їх не показав"
	}
	return fmt.Sprintf("Не перевірено сторінок: %d із %d, %s.", c.Missed, c.Expected, reason)
}

func loadReportCoverage(ctx context.Context, q reportQuerier, id string) (*reportCoverage, error) {
	var c reportCoverage
	var finished, pageLimit, legacy bool
	var overLimit, tooDeep, unvisited, truncated int64
	err := q.QueryRow(ctx, `WITH known AS (
 SELECT fingerprint,sources,deferred,url_shape FROM audit_crawl_inventory WHERE run_id=$1
 UNION ALL SELECT n.url_fingerprint,CASE WHEN n.in_sitemap THEN 2 ELSE 0 END,0,NULL::JSONB FROM audit_site_nodes n
 WHERE n.run_id=$1 AND NOT EXISTS(SELECT 1 FROM audit_crawl_inventory i WHERE i.run_id=n.run_id AND i.fingerprint=n.url_fingerprint)
 ), counts AS (SELECT COUNT(*) known,COUNT(*) FILTER(WHERE r.status_code IS NOT NULL) checked,
 COUNT(*) FILTER(WHERE n.target_id IS NOT NULL AND r.scan_status IS DISTINCT FROM 'blocked_by_robots' OR n.target_id IS NULL AND ((k.deferred&3)>0 OR (k.sources&2)>0) AND (k.deferred&24)=0 AND COALESCE(k.url_shape->>'resource_hint','')<>'true') expected,
 COUNT(*) FILTER(WHERE (k.sources&2)>0) sitemap_known,COUNT(*) FILTER(WHERE (k.sources&2)>0 AND r.status_code IS NOT NULL) sitemap_checked,
 COUNT(*) FILTER(WHERE n.target_id IS NULL AND (k.sources&2)=0 AND k.url_shape->>'resource_hint'='true') resource_hints,
 COUNT(*) FILTER(WHERE r.scan_status='file') unsupported_type,
 COUNT(*) FILTER(WHERE n.target_id IS NULL AND (k.deferred&8)>0) excluded,
 COUNT(*) FILTER(WHERE n.target_id IS NULL AND (k.deferred&16)>0) skipped_variants,
 COUNT(*) FILTER(WHERE n.target_id IS NULL AND (k.deferred&1)>0 AND (k.deferred&24)=0 AND COALESCE(k.url_shape->>'resource_hint','')<>'true') too_deep,
 COUNT(*) FILTER(WHERE n.target_id IS NULL AND (k.deferred&3)=2 AND (k.deferred&24)=0 AND COALESCE(k.url_shape->>'resource_hint','')<>'true') over_limit,COUNT(n.target_id) pages
 FROM known k LEFT JOIN audit_site_nodes n ON n.run_id=$1 AND n.url_fingerprint=k.fingerprint LEFT JOIN audit_results r ON r.run_id=n.run_id AND r.target_id=n.target_id)
 SELECT s.root_safe_url,s.max_pages,s.max_depth,c.known,c.expected,c.checked,c.sitemap_known,c.sitemap_checked,c.resource_hints,c.unsupported_type,c.excluded,c.skipped_variants,s.sitemap_state,
 (`+siteGraphPartialSQL+`),s.discovery_warning,
 ar.status IN ('completed','completed_with_errors') AND s.graph_ready,c.over_limit>0 OR s.limit_reached AND (c.too_deep=0 OR c.pages>=s.max_pages),c.over_limit,c.too_deep,`+siteUnansweredSQL+`,`+siteUnvisitedSQL+`,`+siteTruncatedSQL+`,
 NOT COALESCE(i.captured,FALSE) OR COALESCE(i.limited,FALSE)
 FROM audit_site_crawls s JOIN audit_runs ar ON ar.id=s.run_id CROSS JOIN counts c
 LEFT JOIN audit_crawl_inventory_state i ON i.run_id=s.run_id WHERE s.run_id=$1`, id).Scan(&c.Root, &c.MaxPages, &c.MaxDepth, &c.Known, &c.Expected, &c.Checked, &c.SitemapKnown, &c.SitemapChecked, &c.ResourceHints, &c.UnsupportedTypes, &c.Excluded, &c.SkippedVariants, &c.SitemapState, &c.GraphPartial, &c.Warning, &finished, &pageLimit, &overLimit, &tooDeep, &c.Unanswered, &unvisited, &truncated, &legacy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Root, c.Warning = redactURL(c.Root), redactText(c.Warning)
	c.Partial, c.PageLimit = c.GraphPartial || legacy, pageLimit
	for _, reason := range []struct {
		found bool
		text  string
	}{
		{!finished, "аудит не завершено"},
		{pageLimit, fmt.Sprintf("спрацював ліміт сторінок (%d)", c.MaxPages)},
		{tooDeep > 0, fmt.Sprintf("глибше %d-го рівня залишилися сторінки (знайдено %d), збільште глибину обходу", c.MaxDepth, tooDeep)},
		{unvisited > 0, fmt.Sprintf("ще не перевірено сторінок: %d", unvisited)},
		{c.Unanswered > 0, fmt.Sprintf("сторінок, які сайт не показав (немає відповіді, заборона доступу або помилка сервера): %d", c.Unanswered)},
		{c.Excluded > 0, fmt.Sprintf("за вашими винятками пропущено адрес: %d", c.Excluded)},
		// Коли адрес вистачає на весь ліміт, решту sitemap свідомо не читаємо: причина та сама.
		{(c.SitemapState == "partial" || c.SitemapState == "pending") && !pageLimit, "sitemap прочитано не повністю"},
		{truncated > 0, fmt.Sprintf("сторінок, де враховано не всі посилання: %d", truncated)},
		{legacy, "не всі знайдені адреси збережено"},
	} {
		if reason.found {
			c.Reasons = append(c.Reasons, reason.text)
		}
	}
	if finished && c.Excluded == 0 && c.SitemapState != "partial" && c.SitemapState != "pending" && truncated == 0 && !legacy {
		c.Missed = overLimit + tooDeep + unvisited + c.Unanswered
	}
	if c.SitemapKnown > 0 {
		c.SitemapPercent = 100 * float64(c.SitemapChecked) / float64(c.SitemapKnown)
	}
	return &c, nil
}
