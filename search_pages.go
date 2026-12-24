package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

const (
	searchProbePages  = 200
	searchProbeBudget = 3 * time.Minute
)

// searchPageResult — що сайт відповідає на адресу з кліками, якої немає в обході.
type searchPageResult struct {
	State     string     `json:"state"`
	Route     []probeHop `json:"route,omitempty"`
	Noindex   bool       `json:"noindex,omitempty"`
	Googlebot string     `json:"googlebot,omitempty"`
	Rule      string     `json:"rule,omitempty"`
	Home      bool       `json:"home,omitempty"`
}

// searchPagesSQL об'єднує експорт «Сторінки» та щоденний імпорт запитів. Експорти
// можуть перекриватися за датами, тому беремо більше число, а не суму.
const searchPagesSQL = `SELECT fingerprint,MAX(safe_url) safe_url,MAX(clicks) clicks,MAX(impressions) impressions,MAX(collected_at) collected_at,(ARRAY_AGG(result) FILTER(WHERE result IS NOT NULL))[1] result FROM (
	SELECT fingerprint,safe_url,clicks,impressions,collected_at,result FROM audit_search_pages WHERE run_id=$1
	UNION ALL SELECT w.fingerprint,MAX(w.safe_url),SUM(w.clicks)::BIGINT,SUM(w.impressions)::BIGINT,MAX(i.created_at),NULL::JSONB
	 FROM audit_search_rows w JOIN audit_search_imports i ON i.id=w.import_id WHERE w.run_id=$1 GROUP BY w.fingerprint) x GROUP BY fingerprint`

// csvCount читає числа з експорту Google: «1234», «1 234» або «1,234».
func csvCount(raw string) (int64, error) {
	digits := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == ',' || r == '\'' {
			return -1
		}
		return r
	}, raw)
	value, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || value < 0 || value > 1e12 {
		return 0, fmt.Errorf("некоректне число %q", raw)
	}
	return value, nil
}

func storeSearchPages(ctx context.Context, tx pgx.Tx, runID string, records []inventoryRecord) error {
	var fingerprints [][]byte
	var urls []string
	var clicks, impressions []int64
	for _, record := range records {
		if record.Clicks == nil {
			continue
		}
		shown := *record.Clicks
		if record.Impressions != nil {
			shown = *record.Impressions
		}
		fingerprints, urls = append(fingerprints, record.Fingerprint), append(urls, record.URL)
		clicks, impressions = append(clicks, *record.Clicks), append(impressions, shown)
	}
	if len(fingerprints) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO audit_search_pages(run_id,fingerprint,safe_url,clicks,impressions)
		SELECT $1,v.fp,v.url,v.clicks,v.impressions FROM unnest($2::BYTEA[],$3::TEXT[],$4::BIGINT[],$5::BIGINT[]) v(fp,url,clicks,impressions)
		ON CONFLICT(run_id,fingerprint) DO UPDATE SET clicks=GREATEST(audit_search_pages.clicks,EXCLUDED.clicks),
		 impressions=GREATEST(audit_search_pages.impressions,EXCLUDED.impressions),collected_at=CURRENT_TIMESTAMP`, runID, fingerprints, urls, clicks, impressions)
	return err
}

// inheritSearchPages бере кліки з останнього аудиту цього ж сайту, щоб експорт
// Google не доводилось завантажувати щоразу.
func inheritSearchPages(ctx context.Context, prober *siteProber) error {
	pool, cfg := prober.pool, prober.cfg
	var source string
	var check []byte
	err := pool.QueryRow(ctx, `SELECT s.run_id::TEXT,s.key_check FROM audit_site_crawls s JOIN audit_runs a ON a.id=s.run_id
		WHERE s.origin=$2 AND s.run_id<>$1 AND NOT EXISTS(SELECT 1 FROM audit_search_pages own WHERE own.run_id=$1)
		 AND (EXISTS(SELECT 1 FROM audit_search_pages p WHERE p.run_id=s.run_id) OR EXISTS(SELECT 1 FROM audit_search_rows w WHERE w.run_id=s.run_id))
		ORDER BY a.started_at DESC LIMIT 1`, cfg.RunID, prober.site.Origin).Scan(&source, &check)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(check, fingerprintURL(cfg.TargetFingerprintKey, "site-crawl:"+source)) {
		slog.Info("Кліки з попереднього аудиту не перенесено: змінено ключ відбитків", "run_id", source)
		return nil
	}
	return withDBMutationRetry(ctx, cfg, "inherit_search_pages", func(qctx context.Context) error {
		_, err := pool.Exec(qctx, `INSERT INTO audit_search_pages(run_id,fingerprint,safe_url,clicks,impressions,collected_at)
			SELECT $2::UUID,p.fingerprint,p.safe_url,p.clicks,p.impressions,p.collected_at FROM (`+searchPagesSQL+`) p WHERE p.clicks>0 ON CONFLICT DO NOTHING`, source, cfg.RunID)
		return err
	})
}

// checkSearchPages відкриває сторінки з кліками, до яких обхід не дійшов.
func checkSearchPages(ctx context.Context, prober *siteProber) error {
	if err := inheritSearchPages(ctx, prober); err != nil {
		return err
	}
	rows, err := prober.pool.Query(ctx, `SELECT p.fingerprint,p.safe_url FROM audit_search_pages p WHERE p.run_id=$1 AND p.clicks>0 AND p.result IS NULL
		AND NOT EXISTS(SELECT 1 FROM audit_results r WHERE r.run_id=p.run_id AND r.target_fingerprint=p.fingerprint AND r.scan_status<>'failed')
		ORDER BY p.clicks DESC,p.fingerprint LIMIT $2`, prober.cfg.RunID, searchProbePages)
	if err != nil {
		return err
	}
	type page struct {
		fingerprint []byte
		url         string
	}
	var pages []page
	var next page
	if _, err = pgx.ForEachRow(rows, []any{&next.fingerprint, &next.url}, func() error {
		pages = append(pages, page{bytes.Clone(next.fingerprint), next.url})
		return nil
	}); err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, searchProbeBudget)
	defer cancel()
	for _, page := range pages {
		if probeCtx.Err() != nil {
			break
		}
		if !bytes.Equal(page.fingerprint, fingerprintURL(prober.cfg.TargetFingerprintKey, page.url)) {
			continue // адресу замасковано, тож справжньої вже немає
		}
		raw, err := json.Marshal(prober.searchPage(probeCtx, page.url))
		if err != nil {
			return err
		}
		if err = withDBMutationRetry(ctx, prober.cfg, "save_search_page", func(qctx context.Context) error {
			_, err := prober.pool.Exec(qctx, `UPDATE audit_search_pages SET result=$3::JSONB WHERE run_id=$1 AND fingerprint=$2`, prober.cfg.RunID, page.fingerprint, string(raw))
			return err
		}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (p *siteProber) searchPage(ctx context.Context, address string) searchPageResult {
	var result searchPageResult
	if _, controls, err := p.cache.inspectTarget(ctx, p.robotsClient, address, p.cfg.RobotsTotalTimeout); err == nil {
		result.Googlebot = controls.GooglebotRules
		for _, policy := range controls.AIPolicies {
			if policy.Token == "Googlebot" {
				result.Rule = redactText(policy.Directive)
			}
		}
	}
	response := p.fetch(ctx, address)
	result.State, result.Noindex = response.State, probeNoindex(response.Data)
	result.Home = len(response.Hops) > 1 && response.Final == p.site.Origin+"/"
	for _, hop := range response.Hops {
		result.Route = append(result.Route, probeHop{URL: redactURL(hop.URL), Status: hop.Status})
	}
	if response.State == probeExternal {
		result.Route = append(result.Route, probeHop{URL: redactURL(response.Final)})
	}
	return result
}
