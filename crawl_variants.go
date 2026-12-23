package main

import (
	"context"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Сортування, фільтри й мітки створюють тисячі адрес однієї сторінки. Такі
// адреси обходяться останніми: спершу вибірка для кожного набору параметрів, а
// решта — лише якщо вибірка показала самостійні сторінки, а не закриті копії.
const (
	variantSampleSize  = 20
	variantBatchSize   = 100
	variantBatchLimit  = 200
	maxVariantKeys     = 16
	variantClosedParts = 20 // закритими мають бути щонайменше 19 із 20
)

var (
	variantKey   = regexp.MustCompile(`^[a-z0-9_.\-\[\]]{1,64}$`)
	variantIndex = regexp.MustCompile(`\[[0-9]+\]`)
)

// variantSignature повертає набір параметрів адреси або порожній рядок, якщо
// адреса має йти звичайною чергою. Самі значення параметрів сюди не потрапляють.
func variantSignature(site *siteCrawl, raw string) string {
	if !site.SkipVariants {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return ""
	}
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(values) == 0 || len(values) > maxVariantKeys {
		return ""
	}
	unique := map[string]bool{}
	pagination := true
	for key := range values {
		// filter[0] і filter[1] — той самий параметр.
		key = variantIndex.ReplaceAllString(strings.ToLower(key), "[]")
		if !variantKey.MatchString(key) {
			return ""
		}
		if key != "page" && key != "p" && key != "offset" && key != "start" {
			pagination = false
		}
		unique[key] = true
	}
	// Без повного sitemap пагінація може бути єдиним шляхом до товарів.
	if pagination && site.SitemapState != "done" {
		return ""
	}
	return strings.Join(slices.Sorted(maps.Keys(unique)), "&")
}

type variantRecord struct {
	fingerprint  []byte
	variant, url string
	depth        int
}

func storeVariants(ctx context.Context, tx pgx.Tx, runID string, records []variantRecord) error {
	if len(records) == 0 {
		return nil
	}
	var fingerprints [][]byte
	var variants, urls []string
	var depths []int32
	seen := map[string]bool{}
	for _, r := range records {
		if seen[string(r.fingerprint)] {
			continue
		}
		seen[string(r.fingerprint)] = true
		fingerprints = append(fingerprints, r.fingerprint)
		variants = append(variants, r.variant)
		urls = append(urls, r.url)
		depths = append(depths, int32(r.depth))
	}
	// Уже відкинуті варіанти не повертаються в чергу. Реєстр адрес обмежує й чергу.
	_, err := tx.Exec(ctx, `INSERT INTO audit_site_variants(run_id,url_fingerprint,variant,request_url,frontier_depth)
		SELECT $1,v.fp,v.variant,v.url,v.depth FROM unnest($2::BYTEA[],$3::TEXT[],$4::TEXT[],$5::INT[]) v(fp,variant,url,depth)
		JOIN audit_crawl_inventory i ON i.run_id=$1 AND i.fingerprint=v.fp AND (i.deferred&16)=0
		ON CONFLICT(run_id,url_fingerprint) DO UPDATE SET frontier_depth=LEAST(audit_site_variants.frontier_depth,EXCLUDED.frontier_depth)`,
		runID, fingerprints, variants, urls, depths)
	return err
}

// promoteSiteVariants переводить чергу варіантів у цілі, коли решту сайту вже
// обійдено. Повертає false, якщо черга порожня.
func promoteSiteVariants(ctx context.Context, pool *pgxpool.Pool, cfg Config, site *siteCrawl) (bool, error) {
	progressed := false
	err := withDBMutationRetry(ctx, cfg, "promote_site_variants", func(qctx context.Context) error {
		progressed = false
		tx, err := pool.Begin(qctx)
		if err != nil {
			return err
		}
		defer rollbackSiteTransaction(tx, cfg)
		if err = lockSiteOwner(qctx, tx, cfg); err != nil {
			return err
		}
		rows, err := tx.Query(qctx, `WITH waiting AS (SELECT variant,COUNT(*) pages FROM audit_site_variants WHERE run_id=$1 GROUP BY variant),
			tested AS (SELECT n.variant,COUNT(*) pages,COUNT(*) FILTER(WHERE r.status_code=200 AND (r.geo_signals->'search'->>'google_indexing'='blocked'
				OR r.canonical_url<>'' AND NOT r.canonical_url_truncated AND NOT r.is_self_canonical)) closed
				FROM audit_site_nodes n LEFT JOIN audit_results r USING(run_id,target_id) WHERE n.run_id=$1 AND n.variant IS NOT NULL GROUP BY n.variant)
			SELECT w.variant,w.pages,COALESCE(t.pages,0),COALESCE(t.closed,0) FROM waiting w LEFT JOIN tested t USING(variant) ORDER BY w.variant`, cfg.RunID)
		if err != nil {
			return err
		}
		type queue struct {
			Variant                string
			Waiting, Tested, Close int
		}
		queues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[queue])
		if err != nil || len(queues) == 0 {
			return err
		}
		progressed = true
		var closed []string
		var batch []siteCandidate
		var promoted [][]byte
		for _, q := range queues {
			if q.Tested >= variantSampleSize && q.Close*variantClosedParts >= q.Tested*(variantClosedParts-1) {
				closed = append(closed, q.Variant)
				slog.Info("Однотипні сторінки з параметрами пропущено", "parameters", q.Variant, "skipped", q.Waiting, "tested", q.Tested, "closed", q.Close)
				continue
			}
			limit := variantBatchSize
			if q.Tested < variantSampleSize {
				limit = variantSampleSize - q.Tested
			}
			if limit = min(limit, variantBatchLimit-len(batch)); limit <= 0 {
				continue
			}
			// Порядок HMAC випадковий щодо адрес, тож вибірка не зсунута до одного розділу.
			rows, err := tx.Query(qctx, `SELECT url_fingerprint,request_url,frontier_depth FROM audit_site_variants WHERE run_id=$1 AND variant=$2 ORDER BY url_fingerprint LIMIT $3`, cfg.RunID, q.Variant, limit)
			if err != nil {
				return err
			}
			var fp []byte
			var address string
			var depth int
			if _, err = pgx.ForEachRow(rows, []any{&fp, &address, &depth}, func() error {
				batch = append(batch, siteCandidate{url: address, depth: depth, variant: q.Variant})
				promoted = append(promoted, append([]byte(nil), fp...))
				return nil
			}); err != nil {
				return err
			}
		}
		if len(closed) > 0 {
			if _, err = tx.Exec(qctx, `WITH skipped AS (DELETE FROM audit_site_variants WHERE run_id=$1 AND variant=ANY($2::TEXT[]) RETURNING url_fingerprint)
				UPDATE audit_crawl_inventory i SET deferred=i.deferred|16 FROM skipped s WHERE i.run_id=$1 AND i.fingerprint=s.url_fingerprint`, cfg.RunID, closed); err != nil {
				return err
			}
		}
		if len(batch) > 0 {
			if err = addSiteTargets(qctx, tx, cfg, site, batch); err != nil {
				return err
			}
			if _, err = tx.Exec(qctx, `DELETE FROM audit_site_variants WHERE run_id=$1 AND url_fingerprint=ANY($2::BYTEA[])`, cfg.RunID, promoted); err != nil {
				return err
			}
		}
		return tx.Commit(qctx)
	})
	return progressed, err
}
