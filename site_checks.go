package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// siteChecks — висновки про сайт загалом. Кожна перевірка зберігає свій ключ, тому
// її відсутність означає «не виконувалась», а не «проблем немає».
type siteChecks struct {
	SitemapVariants []sitemapVariant `json:"sitemap_variants,omitempty"`
	UnknownURLs     *unknownURLProbe `json:"unknown_urls,omitempty"`
	Hosts           *hostProbe       `json:"hosts,omitempty"`
	Mobile          *mobileProbe     `json:"mobile,omitempty"`
}

func saveSiteCheck(ctx context.Context, pool *pgxpool.Pool, cfg Config, key string, value any) error {
	raw, err := json.Marshal(map[string]any{key: value})
	if err != nil {
		return err
	}
	return withDBMutationRetry(ctx, cfg, "save_site_check", func(qctx context.Context) error {
		tag, err := pool.Exec(qctx, `UPDATE audit_site_crawls s SET site_checks=COALESCE(site_checks,'{}'::JSONB)||$2::JSONB
			WHERE run_id=$1 AND EXISTS(SELECT 1 FROM audit_runs r WHERE r.id=s.run_id AND r.status='running' AND r.worker_instance_id=$3 AND r.owner_generation=$4)`,
			cfg.RunID, string(raw), effectiveWorkerInstanceID(cfg), effectiveOwnerGeneration(cfg))
		if err == nil && tag.RowsAffected() != 1 {
			return fmt.Errorf("site ownership lost while saving a site check")
		}
		return err
	})
}

// loadSiteChecks повертає порожній набір для аудиту списку адрес.
func loadSiteChecks(ctx context.Context, q reportQuerier, id string) (*siteChecks, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT site_checks FROM audit_site_crawls WHERE run_id=$1`, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && raw == nil {
		return &siteChecks{}, nil
	}
	if err != nil {
		return nil, err
	}
	var checks siteChecks
	if err = json.Unmarshal(raw, &checks); err != nil {
		return nil, fmt.Errorf("decode site checks: %w", err)
	}
	return &checks, nil
}
