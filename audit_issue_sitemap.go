package main

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// sitemapVariant рахує адреси sitemap із чужим протоколом або www. Обхід їх не
// бере: він працює лише з основною версією сайту.
type sitemapVariant struct {
	Origin string `json:"origin"`
	Sample string `json:"sample"`
	Count  int    `json:"count"`
}

const maxSitemapVariants = 4

func countSitemapVariant(variants []sitemapVariant, site *siteCrawl, address, origin string) []sitemapVariant {
	from, err := url.Parse(address)
	if err != nil {
		return variants
	}
	to, err := url.Parse(site.Origin)
	if err != nil || !sameSiteOrigin(from, to) {
		return variants
	}
	for i := range variants {
		if variants[i].Origin == origin {
			variants[i].Count++
			return variants
		}
	}
	if len(variants) < maxSitemapVariants {
		variants = append(variants, sitemapVariant{Origin: origin, Sample: redactURL(address), Count: 1})
	}
	return variants
}

// Canonical лише з HTTP-заголовка сторінка теж виконує.
const canonicalElsewhereSQL = `(COALESCE(r.canonical_url,'')<>'' AND NOT r.is_self_canonical OR COALESCE(r.canonical_url,'')='' AND EXISTS(
	SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.url_signals->'http')='array' THEN r.url_signals->'http' ELSE '[]'::JSONB END) h
	WHERE h->>'valid'='true' AND h->>'self'='false'))`

const canonicalTargetSQL = `COALESCE(NULLIF(r.canonical_url,''),(SELECT h->>'url' FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.url_signals->'http')='array' THEN r.url_signals->'http' ELSE '[]'::JSONB END) h
	WHERE h->>'valid'='true' AND h->>'self'='false' LIMIT 1),'')`

const googlebotBlockedSQL = `COALESCE(r.geo_signals->'search'->>'googlebot_rules','')='blocked'`

// googlebotRuleSQL показує саме те правило robots.txt, яке закрило сторінку.
const googlebotRuleSQL = `COALESCE((SELECT NULLIF(p->>'directive','') FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.geo_signals->'search'->'ai_policies')='array' THEN r.geo_signals->'search'->'ai_policies' ELSE '[]'::JSONB END) p
	WHERE p->>'token'='Googlebot' LIMIT 1),'правило не збережено')`

const sitemapErrorWhere = `n.in_sitemap AND (r.scan_status='redirect' OR r.status_code BETWEEN 400 AND 599 OR ` + googlebotBlockedSQL + `
	OR ` + parsedPagePredicate + ` AND (r.geo_signals->'search'->>'google_indexing'='blocked' OR ` + canonicalElsewhereSQL + `))`

const sitemapErrorEvidence = `concat_ws(E'\n',
	CASE WHEN r.scan_status='redirect' THEN 'Перенаправляє ('||COALESCE(r.status_code::TEXT,'3xx')||') на '||COALESCE(NULLIF(r.redirect_url,''),'невідому адресу') END,
	CASE WHEN r.status_code BETWEEN 400 AND 499 THEN 'Сторінка не відкривається: HTTP '||r.status_code WHEN r.status_code BETWEEN 500 AND 599 THEN 'Помилка сервера: HTTP '||r.status_code END,
	CASE WHEN ` + googlebotBlockedSQL + ` THEN 'Закрита для Googlebot у robots.txt: '||` + googlebotRuleSQL + ` END,
	CASE WHEN ` + parsedPagePredicate + ` AND r.geo_signals->'search'->>'google_indexing'='blocked' THEN 'Закрита від індексації (noindex)' END,
	CASE WHEN ` + parsedPagePredicate + ` AND ` + canonicalElsewhereSQL + ` THEN 'Canonical веде на іншу адресу: '||` + canonicalTargetSQL + ` END)`

func sitemapIssueRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil {
		return err
	}
	var origin string
	if len(checks.SitemapVariants) > 0 {
		if err = q.QueryRow(ctx, `SELECT origin FROM audit_site_crawls WHERE run_id=$1`, id).Scan(&origin); err != nil {
			return err
		}
	}
	for _, variant := range checks.SitemapVariants {
		if err = visit(auditIssueRow{URL: variant.Sample, Evidence: fmt.Sprintf("Адрес у sitemap, що починаються з %s: %d.\nСайт працює на %s, тому пошуковик отримує не ті адреси.", variant.Origin, variant.Count, origin)}); err != nil {
			return err
		}
	}
	return visitIssueRows(ctx, q, id, auditIssue{Key: "sitemap_errors", Priority: issueCritical, where: sitemapErrorWhere, evidence: sitemapErrorEvidence,
		order: "COALESCE(r.status_code,0)>=400 DESC,r.scan_status='redirect' DESC,", skip: wrongCanonicalPages}, visit)
}

// sitemapIssueSummary рахує частку від справді перевірених адрес, а не від усього файлу.
func sitemapIssueSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	canonicals, err := wrongCanonicalPages(ctx, q, id)
	if err != nil {
		return "", err
	}
	var checked, wrong, known, elsewhere int
	if err := q.QueryRow(ctx, `SELECT COUNT(*) FILTER(WHERE r.status_code IS NOT NULL OR `+googlebotBlockedSQL+`),COUNT(*) FILTER(WHERE (`+sitemapErrorWhere+`) AND NOT r.target_id=ANY($2)),
		COUNT(*) FILTER(WHERE r.target_id=ANY($2)),
		GREATEST(COUNT(*),(SELECT COUNT(*) FROM audit_crawl_inventory i WHERE i.run_id=$1 AND (i.sources&2)>0))
		FROM audit_site_nodes n LEFT JOIN audit_results r ON r.run_id=n.run_id AND r.target_id=n.target_id WHERE n.run_id=$1 AND n.in_sitemap`, id, slices.AppendSeq([]int64{}, maps.Keys(canonicals))).Scan(&checked, &wrong, &elsewhere, &known); err != nil {
		return "", err
	}
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil {
		return "", err
	}
	var parts []string
	if checked > 0 {
		parts = append(parts, fmt.Sprintf("Помилкових адрес: %d із %d перевірених у sitemap (%s).", wrong, checked, percentLabel(wrong, checked)))
	}
	if elsewhere > 0 {
		parts = append(parts, fmt.Sprintf("Ще %s: сторінки потрібні, виправити треба canonical.", ukrainianCount(elsewhere, "адреса має canonical на іншу сторінку помилково", "адреси мають canonical на іншу сторінку помилково", "адрес мають canonical на іншу сторінку помилково")))
	}
	if known > checked {
		parts = append(parts, fmt.Sprintf("Ще не перевірено адрес sitemap: %d.", known-checked))
	}
	variants := 0
	for _, variant := range checks.SitemapVariants {
		variants += variant.Count
	}
	if variants > 0 {
		parts = append(parts, fmt.Sprintf("Адрес з іншим протоколом або www: %d.", variants))
	}
	return strings.Join(parts, " "), nil
}

func percentLabel(part, total int) string {
	if total == 0 {
		return "0%"
	}
	text := strings.TrimSuffix(fmt.Sprintf("%.1f", 100*float64(part)/float64(total)), ".0")
	return strings.Replace(text, ".", ",", 1) + "%"
}
