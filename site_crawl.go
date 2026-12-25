package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxSitePages        = 20000
	sitemapFrontierBase = 1000
	// Глибше десяти рівнів ховаються каталоги, де є лише посилання на наступну сторінку.
	maxSiteDepth = 100
)

type siteCrawlOptions struct {
	RootURL          string `json:"root_url"`
	MaxPages         int    `json:"max_pages"`
	MaxDepth         int    `json:"max_depth"`
	UseSitemaps      bool   `json:"use_sitemaps"`
	DiscoverRendered bool   `json:"discover_rendered_links"`
	// Exclude — фрагменти адрес, які не треба сканувати, наприклад /ru/ або ?.
	Exclude []string `json:"exclude,omitempty"`
	// SkipVariants пропускає однотипні сторінки з параметрами, якщо вибірка закрита від індексації.
	SkipVariants bool `json:"skip_variants,omitempty"`
	// CheckResources перевіряє картинки, файли та зовнішні посилання після обходу.
	CheckResources bool `json:"check_resources,omitempty"`
}

type siteCrawl struct {
	Origin              string
	MaxPages            int
	MaxDepth            int
	UseSitemaps         bool
	DiscoverRendered    bool
	Exclude             []string
	SkipVariants        bool
	CheckResources      bool
	ResourcesLimited    bool
	Template            []int64
	SitemapState        string
	CompetitorSelection *competitorDiscovery
	sitemapCandidates   []siteCandidate
}

func normalizeSiteURL(raw string, allowPrivate bool) (string, string, error) {
	if len(raw) > 2048 || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", "", fmt.Errorf("некоректна довжина або кодування URL")
	}
	normalized, err := normalizeTargetURL(raw, allowPrivate)
	if err != nil {
		return "", "", fmt.Errorf("потрібен дозволений HTTP(S) URL без credentials")
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return "", "", err
	}
	authority, err := crawler.NormalizeAuthority(u)
	if err != nil {
		return "", "", fmt.Errorf("некоректний hostname")
	}
	u.Host = authority
	u.Scheme = strings.ToLower(u.Scheme)
	u.Fragment, u.RawFragment = "", ""
	if u.Path == "" {
		u.Path = "/"
	}
	if len(u.String()) > 2048 {
		return "", "", fmt.Errorf("URL перевищує 2048 байтів")
	}
	return u.String(), u.Scheme + "://" + authority, nil
}

func validateSiteOptions(options *siteCrawlOptions, allowPrivate bool) error {
	if options.MaxPages < 1 || options.MaxPages > maxSitePages || options.MaxDepth < 0 || options.MaxDepth > maxSiteDepth {
		return fmt.Errorf("site crawl: 1–20000 сторінок, глибина 0–100")
	}
	root, _, err := normalizeSiteURL(options.RootURL, allowPrivate)
	if err != nil {
		return err
	}
	options.RootURL = root
	options.Exclude, err = normalizeExcludePatterns(options.Exclude)
	return err
}

func rollbackSiteTransaction(tx pgx.Tx, cfg Config) {
	ctx, cancel := context.WithTimeout(context.Background(), effectiveDBWriteTimeout(cfg))
	defer cancel()
	_ = tx.Rollback(ctx)
}

func createSiteAuditRun(ctx context.Context, pool *pgxpool.Pool, cfg *Config, options siteCrawlOptions) error {
	if err := validateSiteOptions(&options, cfg.AllowPrivateTargets); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.DBWriteTimeout)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackSiteTransaction(tx, *cfg)
	if err = insertSiteAuditRun(ctx, tx, *cfg, options); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	cfg.OwnerGeneration = 1
	return nil
}

func insertSiteAuditRun(ctx context.Context, tx pgx.Tx, cfg Config, options siteCrawlOptions) error {
	if options.DiscoverRendered && !cfg.RenderJavaScript {
		return fmt.Errorf("пошук DOM-посилань потребує увімкненого JavaScript")
	}
	_, origin, err := normalizeSiteURL(options.RootURL, cfg.AllowPrivateTargets)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_runs(id,started_at,heartbeat_at,worker_instance_id,owner_generation,status,targets_captured_at,total_urls,render_javascript)
		VALUES($1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,$2,1,'running',CURRENT_TIMESTAMP,1,$3)`, cfg.RunID, effectiveWorkerInstanceID(cfg), cfg.RenderJavaScript); err != nil {
		return err
	}
	state := "pending"
	if !options.UseSitemaps {
		state = "disabled"
	}
	resources := resourcesStateDisabled
	if options.CheckResources {
		resources = resourcesStatePending
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_site_crawls(run_id,origin,root_safe_url,key_check,max_pages,max_depth,use_sitemaps,sitemap_state,discover_rendered_links,exclude_patterns,skip_variants,check_resources,resources_state)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,COALESCE($10::TEXT[],'{}'),$11,$12,$13)`, cfg.RunID, origin, redactURL(options.RootURL), fingerprintURL(cfg.TargetFingerprintKey, "site-crawl:"+cfg.RunID), options.MaxPages, options.MaxDepth, options.UseSitemaps, state, options.DiscoverRendered, options.Exclude, options.SkipVariants, options.CheckResources, resources); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_run_targets(run_id,target_id,request_url) VALUES($1,1,$2)`, cfg.RunID, options.RootURL); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_crawl_inventory_state(run_id,captured) VALUES($1,TRUE)`, cfg.RunID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_site_nodes(run_id,target_id,url_fingerprint,safe_url,frontier_depth) VALUES($1,1,$2,$3,0)`, cfg.RunID, fingerprintURL(cfg.TargetFingerprintKey, options.RootURL), redactURL(options.RootURL)); err != nil {
		return err
	}
	return storeInventory(ctx, tx, cfg.RunID, []inventoryRecord{inventoryURL(cfg, options.RootURL, 0, 0)})
}

func loadSiteCrawl(ctx context.Context, pool *pgxpool.Pool, cfg Config) (*siteCrawl, error) {
	ctx, cancel := context.WithTimeout(ctx, cfg.DBFetchTimeout)
	defer cancel()
	var site siteCrawl
	var keyCheck []byte
	err := pool.QueryRow(ctx, `SELECT origin,max_pages,max_depth,use_sitemaps,sitemap_state,key_check,competitor_selection,discover_rendered_links,exclude_patterns,skip_variants,check_resources,template_blocks FROM audit_site_crawls WHERE run_id=$1`, cfg.RunID).
		Scan(&site.Origin, &site.MaxPages, &site.MaxDepth, &site.UseSitemaps, &site.SitemapState, &keyCheck, &site.CompetitorSelection, &site.DiscoverRendered, &site.Exclude, &site.SkipVariants, &site.CheckResources, &site.Template)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if site.DiscoverRendered && !cfg.RenderJavaScript {
		return nil, fmt.Errorf("DOM-обхід не сумісний із HTML-only запуском")
	}
	if !bytes.Equal(keyCheck, fingerprintURL(cfg.TargetFingerprintKey, "site-crawl:"+cfg.RunID)) {
		return nil, fmt.Errorf("site crawl requires the original fingerprint key to resume")
	}
	if site.CompetitorSelection != nil && (site.CompetitorSelection.Version != geoDiscoveryVersion || len(site.CompetitorSelection.Queries) == 0 || len(site.CompetitorSelection.Queries) > 1000 || site.MaxPages > 50) {
		return nil, fmt.Errorf("invalid competitor discovery snapshot")
	}
	return &site, nil
}

// A frontier advances only after its results and newly discovered targets commit.
func claimSiteTargetBatch(ctx context.Context, pool *pgxpool.Pool, cfg Config, limit int, sites ...*siteCrawl) ([]targetURLRecord, error) {
	for {
		var depth *int
		err := withDBReadRetry(ctx, cfg, "site_frontier", func(qctx context.Context) error {
			return pool.QueryRow(qctx, `SELECT (SELECT MIN(n.frontier_depth) FROM audit_site_nodes n JOIN audit_run_targets t USING(run_id,target_id)
				WHERE n.run_id=r.id AND t.status IN ('pending','running')) FROM audit_runs r
				WHERE r.id=$1 AND r.status='running' AND r.worker_instance_id=$2 AND r.owner_generation=$3`, cfg.RunID, effectiveWorkerInstanceID(cfg), effectiveOwnerGeneration(cfg)).Scan(&depth)
		})
		if err != nil {
			return nil, err
		}
		if depth == nil {
			if len(sites) > 0 && len(sites[0].sitemapCandidates) > 0 {
				if err := promoteSiteSitemapBatch(ctx, pool, cfg, sites[0]); err != nil {
					return nil, err
				}
				continue
			}
			if len(sites) > 0 {
				if promoted, err := promoteSiteVariants(ctx, pool, cfg, sites[0]); err != nil {
					return nil, err
				} else if promoted {
					continue
				}
			}
			return nil, nil
		}
		batch, err := claimTargetURLBatch(ctx, pool, cfg, limit, *depth)
		if err != nil || len(batch) > 0 {
			for i := range batch {
				batch[i].DiscoverLinks = true
			}
			return batch, err
		}
		// Сторінки sitemap не залежать одна від одної: чекати найповільнішу з
		// пачки означало б простій решти workers.
		if *depth >= sitemapFrontierBase && len(sites) > 0 && len(sites[0].sitemapCandidates) > 0 {
			if err := promoteSiteSitemapBatch(ctx, pool, cfg, sites[0]); err != nil {
				return nil, err
			}
			continue
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
