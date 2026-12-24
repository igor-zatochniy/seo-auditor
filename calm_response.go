package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	calmResponseSamples = 8
	calmResponseBudget  = 10 * time.Second
	calmBodyLimit       = 1 << 20
)

type calmResponsePage struct {
	targetID int64
	url      string
}

// measureCalmResponses ще раз вимірює найповільніші сторінки по одній, коли
// обхід уже завершено. Під час обходу сервер відповідав одразу на багато
// запитів аудитора, тому перший вимір завищений.
func measureCalmResponses(ctx context.Context, pool *pgxpool.Pool, cfg Config, client *http.Client) error {
	ctx, cancel := context.WithTimeout(ctx, calmResponseBudget)
	defer cancel()
	var pages []calmResponsePage
	err := withDBReadRetry(ctx, cfg, "read_slow_pages", func(qctx context.Context) error {
		pages = pages[:0]
		rows, err := pool.Query(qctx, `SELECT r.target_id,t.request_url FROM audit_results r JOIN audit_run_targets t USING(run_id,target_id)
			WHERE r.run_id=$1 AND r.scan_status='completed' AND r.status_code=200 AND t.request_url<>''
			 AND (r.geo_signals->'http'->>'response_ms')::BIGINT>$2 AND COALESCE((r.geo_signals->'http'->>'parallel')::INT,0)>$3
			 AND r.geo_signals->'http'->>'calm_ms' IS NULL
			ORDER BY (r.geo_signals->'http'->>'response_ms')::BIGINT DESC,r.target_id LIMIT $4`, cfg.RunID, slowResponseMS, calmParallelRequests, calmResponseSamples)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var page calmResponsePage
			if err = rows.Scan(&page.targetID, &page.url); err != nil {
				return err
			}
			pages = append(pages, page)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var ids, times []int64
	for _, page := range pages {
		ms, err := calmResponseTime(ctx, cfg, page.url, client)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			slog.Debug("Не вдалося повторно виміряти відповідь", "target_id", page.targetID, "error", sanitizeError(err))
			continue
		}
		if ms != nil {
			ids, times = append(ids, page.targetID), append(times, *ms)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// Готові виміри зберігаємо, навіть якщо час на решту вже вийшов.
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), effectiveDBWriteTimeout(cfg))
	defer stop()
	return withDBMutationRetry(saveCtx, cfg, "save_calm_responses", func(qctx context.Context) error {
		_, err := pool.Exec(qctx, `UPDATE audit_results r SET geo_signals=jsonb_set(r.geo_signals,'{http}',(r.geo_signals->'http')||jsonb_build_object('calm_ms',v.ms,'slow',v.ms>$4::BIGINT))
			FROM unnest($2::BIGINT[],$3::BIGINT[]) v(id,ms) WHERE r.run_id=$1 AND r.target_id=v.id`, cfg.RunID, ids, times, slowResponseMS)
		return err
	})
}

func calmResponseTime(ctx context.Context, cfg Config, address string, client *http.Client) (*int64, error) {
	reqCtx, cancel := withRequestBudget(ctx, cfg.HTTPTotalTimeout)
	defer cancel()
	reqCtx, observation := observeHTTP(reqCtx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgentStr)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// Дочитане тіло повертає з'єднання для наступного виміру.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, calmBodyLimit))
	if resp.StatusCode != http.StatusOK {
		return nil, nil
	}
	return observation(resp.StatusCode).ResponseMS, nil
}
