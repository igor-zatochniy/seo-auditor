package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const parsedPagePredicate = "r.scan_status = 'completed' AND r.status_code = 200"
const noindexPredicate = "(COALESCE(r.meta_robots, '') || ',' || COALESCE(r.x_robots_tag, '')) ~* '(^|[[:space:],:;])(noindex|none)($|[[:space:],;])'"

// Fingerprints are NOT NULL; the materialized set is scoped to one run and reused across rows.
const uncheckedInternalTargetPredicate = `e.to_fingerprint NOT IN (SELECT fingerprint FROM known_http_targets)`

const soft404HeadingPattern = `^[[:space:][:punct:]]*(404|(404[[:space:][:punct:]]*)?(page not found|сторінку не знайдено|сторінка не знайдена|страница не найдена|página no encontrada|pagina no encontrada|nie znaleziono strony|pagină negăsită))[[:space:][:punct:]]*$`

const soft404Predicate = parsedPagePredicate + ` AND (COALESCE(r.title,'') ~* '` + soft404HeadingPattern + `' OR COALESCE(r.h1,'') ~* '` + soft404HeadingPattern + `')`

const breadcrumbPredicate = `(COALESCE(r.geo_signals->'schema_types','[]'::JSONB) ? 'BreadcrumbList' OR COALESCE(r.checks->'microdata','[]'::JSONB) ? 'BreadcrumbList' OR COALESCE(r.checks->'rdfa','[]'::JSONB) ? 'BreadcrumbList')`

var htmlReportFields = strings.Fields(`title title_char_count title_width_px title_status description description_char_count description_width_px description_status description_mobile_status serp_width_model serp_width_approximate h1 h1_count h2_to_h6_status canonical_url is_self_canonical meta_robots og_title og_description og_image twitter_card internal_links_count external_links_count links_count total_images images_missing_alt images_empty_alt own_words microdata rdfa has_json_ld structured_data has_viewport word_count`)

var resultFilters = map[string]string{
	"possible_soft_404":    soft404Predicate,
	"unchecked_internal":   `sc.graph_ready AND EXISTS(SELECT 1 FROM audit_site_edges e WHERE e.run_id=$1 AND e.from_target_id=r.target_id AND e.is_internal AND e.kind='link' AND ` + uncheckedInternalTargetPredicate + `)`,
	"jsonld_issues":        "jsonb_array_length(COALESCE(r.structured_data->'issues','[]'::JSONB)) > 0",
	"rendering_issues":     "r.rendering->>'status' IN ('failed','partial')",
	"main_content_js_risk": "r.rendering->'main_content_dependency'->>'status' IN ('high','warning')",
	"javascript_changes":   "r.rendering->'delta' @> '{\"title\":true}' OR r.rendering->'delta' @> '{\"canonical\":true}' OR r.rendering->'delta' @> '{\"text\":true}' OR r.rendering->'delta' @> '{\"links\":true}' OR r.rendering->'delta' @> '{\"description\":true}' OR r.rendering->'delta' @> '{\"robots\":true}' OR r.rendering->'delta' @> '{\"h1\":true}' OR r.rendering->'delta' @> '{\"json_ld\":true}' OR r.rendering->'delta' @> '{\"hreflang\":true}'",
	"deep_pages":           "sc.graph_ready AND n.crawl_depth > 3",
	"orphan_candidates":    "sc.graph_ready AND n.orphan_candidate",
	"broken_internal":      "sc.graph_ready AND n.broken_internal_links > 0",
	"redirecting_internal": "sc.graph_ready AND n.redirecting_internal_links > 0",
	"googlebot_size_risk":  "r.googlebot_2mb_status = 'Googlebot cutoff risk'",
	"all":                  "TRUE", "errors": "r.scan_status = 'failed'", "4xx": "r.status_code BETWEEN 400 AND 499",
	"5xx": "r.status_code BETWEEN 500 AND 599", "redirects": "r.scan_status = 'redirect'",
	"robots_blocked": "r.scan_status = 'blocked_by_robots'",
	"title_missing":  "r.title_status = 'Missing'", "title_short": "r.title_status = 'Too Short'", "title_long": "r.title_status = 'Too Long'",
	"description_missing": "r.description_status = 'Missing'", "description_short": "r.description_status = 'Too Short'", "description_long": "r.description_status = 'Too Long'",
	"title_recommended":        parsedPagePredicate + " AND r.title_status='Recommended'",
	"title_borderline":         parsedPagePredicate + " AND r.title_status='Borderline'",
	"title_high_risk":          parsedPagePredicate + " AND r.title_status='High truncation risk'",
	"description_mobile_risk":  parsedPagePredicate + " AND r.description_mobile_status IN ('May truncate','Likely truncate')",
	"description_desktop_risk": parsedPagePredicate + " AND r.description_status='May truncate'",
	"h1_missing":               parsedPagePredicate + " AND r.h1_count = 0", "h1_multiple": parsedPagePredicate + " AND r.h1_count > 1",
	"canonical_missing": parsedPagePredicate + " AND COALESCE(r.canonical_url,'') = ''",
	"canonical_other":   parsedPagePredicate + " AND COALESCE(r.canonical_url,'') <> '' AND NOT r.is_self_canonical",
	"noindex":           noindexPredicate, "images_alt": parsedPagePredicate + " AND r.images_missing_alt > 0",
	"canonical_conflict": parsedPagePredicate + ` AND r.url_signals->'html'->>'valid'='true' AND EXISTS(SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.url_signals->'http')='array' THEN r.url_signals->'http' ELSE '[]'::JSONB END) h
		WHERE h->>'valid'='true' AND jsonb_typeof(h->'fingerprints')='array' AND jsonb_typeof(r.url_signals->'html'->'fingerprints')='array'
		 AND NOT (h->'fingerprints' ?| ARRAY(SELECT jsonb_array_elements_text(r.url_signals->'html'->'fingerprints'))))`,
	"thin_content":     fmt.Sprintf(issueIndexableScope, "r") + " AND r.html_size_complete AND COALESCE(" + issueOwnWords + ",r.word_count)<" + strconv.Itoa(thinContentWords),
	"slow_response":    parsedPagePredicate + " AND r.geo_signals->'http'->>'slow'='true'",
	"images_empty_alt": parsedPagePredicate + " AND (r.checks->>'images_empty_alt')::INT>0",
	"files":            "r.scan_status='file'",
	"json_ld_absent":   parsedPagePredicate + " AND NOT r.has_json_ld", "viewport_absent": parsedPagePredicate + " AND NOT r.has_viewport",
}

func init() {
	var parts []string
	for _, field := range truncationFields {
		parts = append(parts, "r."+field+"_truncated")
	}
	resultFilters["truncated"] = "(" + strings.Join(parts, " OR ") + ")"
}

type resultQuery struct {
	After          int64
	Limit          int
	Search, Filter string
}

func parseResultQuery(v url.Values) (resultQuery, error) {
	q := resultQuery{After: math.MinInt64, Limit: 50, Filter: v.Get("filter"), Search: strings.TrimSpace(v.Get("search"))}
	if q.Filter == "" {
		q.Filter = "all"
	}
	if _, ok := resultFilters[q.Filter]; !ok {
		return q, fmt.Errorf("невідомий фільтр")
	}
	if len(q.Search) > 512 {
		return q, fmt.Errorf("пошук перевищує 512 байтів")
	}
	if v.Get("sort") != "" && v.Get("sort") != "target_id" {
		return q, fmt.Errorf("дозволено сортування лише за target_id")
	}
	var err error
	if v.Get("after") != "" {
		q.After, err = strconv.ParseInt(v.Get("after"), 10, 64)
		if err != nil {
			return q, fmt.Errorf("некоректний cursor")
		}
	}
	if v.Get("limit") != "" {
		q.Limit, err = strconv.Atoi(v.Get("limit"))
		if err != nil || q.Limit < 1 || q.Limit > 200 {
			return q, fmt.Errorf("розмір сторінки: 1–200")
		}
	}
	return q, nil
}

// checkReportColumns — поля звіту, які зберігаються у складі JSON.
var checkReportColumns = map[string]string{
	"response_ms":      responseTimeSQL,
	"calm_response_ms": "(r.geo_signals->'http'->>'calm_ms')::BIGINT",
	"images_empty_alt": "(r.checks->>'images_empty_alt')::INT",
	"own_words":        issueOwnWords,
	"content_type":     "r.checks->>'content_type'",
	"microdata":        "(SELECT string_agg(v,', ') FROM jsonb_array_elements_text(r.checks->'microdata') v)",
	"rdfa":             "(SELECT string_agg(v,', ') FROM jsonb_array_elements_text(r.checks->'rdfa') v)",
	"security_headers": `(SELECT CASE WHEN COUNT(*) FILTER(WHERE v.value='true')=0 THEN 'немає' ELSE string_agg(CASE v.key WHEN 'hsts' THEN 'HSTS' WHEN 'csp' THEN 'CSP' WHEN 'nosniff' THEN 'nosniff' WHEN 'frame' THEN 'X-Frame-Options' ELSE 'Referrer-Policy' END,', ') FILTER(WHERE v.value='true') END
		FROM jsonb_each_text(r.checks->'security') v)`,
}

func reportSelectSQL(includeRendering ...bool) string {
	return reportSelectSQLWithConfidence(nil, includeRendering...)
}

func reportSelectSQLWithConfidence(knownPartial *bool, includeRendering ...bool) string {
	columns := make([]string, 0, len(reportFields))
	for _, field := range reportFields {
		switch field.Key {
		case "html_parsed":
			columns = append(columns, "COALESCE(("+parsedPagePredicate+"),FALSE) AS html_parsed")
			continue
		case "soft_404_status":
			columns = append(columns, "CASE WHEN NOT COALESCE(("+parsedPagePredicate+"),FALSE) THEN 'not_checked' WHEN "+soft404Predicate+" THEN 'possible' ELSE 'not_detected' END AS soft_404_status")
			continue
		case "unchecked_internal_links":
			columns = append(columns, `CASE WHEN sc.graph_ready THEN (SELECT COUNT(DISTINCT e.to_fingerprint) FROM audit_site_edges e WHERE e.run_id=$1 AND e.from_target_id=r.target_id AND e.is_internal AND e.kind='link' AND `+uncheckedInternalTargetPredicate+`) END AS unchecked_internal_links`)
			continue
		case "crawl_depth_provisional":
			columns = append(columns, "gc.partial AS crawl_depth_provisional")
			continue
		}
		if field.Key == "rendering" && len(includeRendering) > 0 && !includeRendering[0] {
			columns = append(columns, "NULL::JSONB AS rendering")
			continue
		}
		if expression := checkReportColumns[field.Key]; expression != "" {
			columns = append(columns, expression+" AS "+field.Key)
			continue
		}
		if field.Key == "rendering_status" {
			columns = append(columns, "CASE WHEN run.render_javascript THEN COALESCE(r.rendering->>'status','not_applicable') ELSE 'disabled' END AS rendering_status")
			continue
		}
		if field.Group == "Граф сайту" {
			if field.Key == "site_graph_ready" {
				columns = append(columns, "sc.graph_ready AS site_graph_ready")
			} else if field.Key == "in_sitemap" || field.Key == "links_truncated" {
				columns = append(columns, "n."+field.Key)
			} else {
				columns = append(columns, "CASE WHEN sc.graph_ready THEN n."+field.Key+" END AS "+field.Key)
			}
			continue
		}
		if field.Key == "title_status" || field.Key == "description_status" {
			columns = append(columns, "CASE WHEN r.serp_width_model='' AND r."+field.Key+" IN ('OK','Too Short','Too Long') THEN 'Legacy: ' || r."+field.Key+" ELSE r."+field.Key+" END AS "+field.Key)
			continue
		}
		prefix := "r."
		if field.Key == "attempts" || field.Key == "started_at" || field.Key == "finished_at" {
			prefix = "t."
		}
		columns = append(columns, prefix+field.Key)
	}
	confidenceSQL := siteGraphPartialSQL
	if knownPartial != nil {
		confidenceSQL = strconv.FormatBool(*knownPartial)
	}
	return `WITH known_http_targets AS MATERIALIZED (SELECT dst.url_fingerprint AS fingerprint FROM audit_site_nodes dst JOIN audit_results dr ON dr.run_id=$1 AND dr.target_id=dst.target_id WHERE dst.run_id=$1 AND dr.status_code IS NOT NULL), graph_confidence AS MATERIALIZED (SELECT s.run_id, (` + confidenceSQL + `) AS partial FROM audit_site_crawls s JOIN audit_runs ar ON ar.id=s.run_id WHERE s.run_id=$1) SELECT ` + strings.Join(columns, ",") + " FROM audit_results r JOIN audit_runs run ON run.id=r.run_id JOIN audit_run_targets t USING (run_id, target_id) LEFT JOIN audit_site_nodes n USING (run_id,target_id) LEFT JOIN audit_site_crawls sc ON sc.run_id=r.run_id LEFT JOIN graph_confidence gc ON gc.run_id=r.run_id"
}

func scanReportRecord(rows pgx.Rows) (reportRecord, error) {
	var raw []byte
	if err := rows.Scan(&raw); err != nil {
		return nil, err
	}
	var record reportRecord
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&record); err != nil {
		return nil, err
	}
	return sanitizeReportRecord(record), nil
}

// Defense in depth for imported data, including URLs embedded in metadata.
func sanitizeReportRecord(record reportRecord) reportRecord {
	if outcome, exists := record["robots_outcome"]; exists && outcome != robotsOutcomeAllowed && outcome != robotsOutcomeDisallowed {
		record["robots_allowed"] = nil
	}
	if parsed, exists := record["html_parsed"].(bool); exists && !parsed {
		for _, key := range htmlReportFields {
			record[key] = nil
		}
	}
	if v, ok := record["geo_signals"].(map[string]any); ok {
		sanitizeDiagnosticRecord(v)
	}
	if v, ok := record["rendering"].(map[string]any); ok {
		sanitizeRenderingRecord(v)
	}
	for key, value := range record {
		if text, ok := value.(string); ok {
			switch key {
			case "safe_url", "redirect_url", "canonical_url", "og_image":
				record[key] = redactURL(text)
			default:
				record[key] = redactText(text)
			}
		}
	}
	return record
}

type resultPage struct {
	Rows []reportRecord `json:"rows"`
	Next string         `json:"next"`
}

func loadResultPage(ctx context.Context, pool *pgxpool.Pool, id string, q resultQuery) (resultPage, error) {
	page := resultPage{Rows: make([]reportRecord, 0, q.Limit)}
	predicate, ok := resultFilters[q.Filter]
	if !ok {
		return page, fmt.Errorf("unknown filter")
	}
	rows, err := pool.Query(ctx, "SELECT row_to_json(p) FROM ("+reportSelectSQL(false)+
		" WHERE r.run_id=$1 AND r.target_id > $2 AND ($3='' OR position(lower($3) in lower(r.safe_url)) > 0) AND ("+predicate+") ORDER BY r.target_id LIMIT $4) p",
		id, q.After, q.Search, q.Limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Rows) == q.Limit {
			page.Next = fmt.Sprint(page.Rows[len(page.Rows)-1]["target_id"])
			break
		}
		record, err := scanReportRecord(rows)
		if err != nil {
			return page, err
		}
		page.Rows = append(page.Rows, record)
	}
	return page, rows.Err()
}

var webRunColumns = `run.id::TEXT, CASE WHEN EXISTS(SELECT 1 FROM audit_site_crawls sc WHERE sc.run_id=run.id) THEN 'site' ELSE 'list' END, run.status, run.total_urls, run.successful_urls, run.failed_urls,
	run.started_at, run.finished_at,
	(run.targets_captured_at IS NOT NULL AND NOT EXISTS(SELECT 1 FROM audit_schedule_runs sr WHERE sr.run_id=run.id) AND (run.status IN ('failed','abandoned') OR ` + canceledRunResumableSQL("run") + ` OR
	 (run.status='running' AND run.heartbeat_at < CURRENT_TIMESTAMP - $2::INTERVAL))), run.render_javascript`

func scanWebRun(row pgx.Row) (webRun, error) {
	var run webRun
	err := row.Scan(&run.ID, &run.Mode, &run.Status, &run.Total, &run.Successful, &run.Failed, &run.StartedAt, &run.FinishedAt, &run.Resumable, &run.RenderJavaScript)
	return run, err
}
func loadWebRun(ctx context.Context, pool *pgxpool.Pool, cfg Config, id string) (webRun, error) {
	return scanWebRun(pool.QueryRow(ctx, "SELECT "+webRunColumns+" FROM audit_runs run WHERE run.id=$1", id, effectiveStaleRunThreshold(cfg).String()))
}

type historyCursor struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func decodeHistoryCursor(s string) (historyCursor, error) {
	var c historyCursor
	if len(s) > 256 {
		return c, fmt.Errorf("invalid cursor")
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(b, &c); err != nil || !runIDPattern.MatchString(c.ID) || c.At.IsZero() {
		return c, fmt.Errorf("invalid cursor")
	}
	return c, nil
}

type historyPage struct {
	Runs []webRun `json:"runs"`
	Next string   `json:"next"`
}

func loadRunHistory(ctx context.Context, pool *pgxpool.Pool, cfg Config, cursor string) (historyPage, error) {
	page := historyPage{Runs: []webRun{}}
	before := historyCursor{At: time.Now().Add(24 * time.Hour), ID: "ffffffff-ffff-ffff-ffff-ffffffffffff"}
	var err error
	if cursor != "" {
		before, err = decodeHistoryCursor(cursor)
		if err != nil {
			return page, err
		}
	}
	rows, err := pool.Query(ctx, "SELECT "+webRunColumns+" FROM audit_runs run WHERE (run.started_at,run.id)<($1,$3::UUID) ORDER BY run.started_at DESC,run.id DESC LIMIT 51", before.At, effectiveStaleRunThreshold(cfg).String(), before.ID)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Runs) == 50 {
			last := page.Runs[49]
			b, _ := json.Marshal(historyCursor{last.StartedAt, last.ID})
			page.Next = base64.RawURLEncoding.EncodeToString(b)
			break
		}
		run, err := scanWebRun(rows)
		if err != nil {
			return page, err
		}
		page.Runs = append(page.Runs, run)
	}
	return page, rows.Err()
}

func loadWebProgress(ctx context.Context, pool *pgxpool.Pool, cfg Config, id string) (webProgress, error) {
	p := webProgress{Counts: map[string]int64{"pending": 0, "running": 0, "completed": 0, "failed": 0, "canceled": 0, "abandoned": 0}}
	var err error
	p.Run, err = loadWebRun(ctx, pool, cfg, id)
	if err != nil {
		return p, err
	}
	rows, err := pool.Query(ctx, "SELECT status,COUNT(*) FROM audit_run_targets WHERE run_id=$1 GROUP BY status", id)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			return p, err
		}
		p.Counts[status] = n
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	rows.Close()
	if p.Run.Mode == "site" {
		if p.Notice, err = loadSiteNotice(ctx, pool, id); err != nil {
			return p, err
		}
	}
	if p.Run.Total > 0 {
		p.Percentage = 100 * float64(p.Counts["completed"]+p.Counts["failed"]) / float64(p.Run.Total)
	}
	return p, rows.Err()
}
