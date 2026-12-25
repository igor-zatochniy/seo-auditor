package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// Сторінки, уже названі повільними, перевіряються першими: один повільний
	// вимір може бути випадковим. Решту місць займають найповільніші з обходу.
	calmSuspectSamples  = 24
	calmResponseSamples = 8
	calmResponseBudget  = 20 * time.Second
	calmBodyLimit       = 1 << 20
)

type calmResponsePage struct {
	targetID int64
	url      string
}

// measureCalmResponses ще раз вимірює повільні сторінки, коли обхід уже
// завершено. Під час обходу сервер відповідав одразу на багато запитів
// аудитора, а кілька запитів одночасно його не навантажують.
func measureCalmResponses(ctx context.Context, pool *pgxpool.Pool, cfg Config, client *http.Client) error {
	ctx, cancel := context.WithTimeout(ctx, calmResponseBudget)
	defer cancel()
	var pages []calmResponsePage
	err := withDBReadRetry(ctx, cfg, "read_slow_pages", func(qctx context.Context) error {
		pages = pages[:0]
		rows, err := pool.Query(qctx, `WITH slow AS (
			 SELECT r.target_id,t.request_url,(r.geo_signals->'http'->>'response_ms')::BIGINT ms,COALESCE((r.geo_signals->'http'->>'parallel')::INT,0)<=$3 OR COALESCE((r.geo_signals->'http'->>'load_ms')::BIGINT,0)>$6 suspect
			 FROM audit_results r JOIN audit_run_targets t USING(run_id,target_id)
			 WHERE r.run_id=$1 AND r.scan_status='completed' AND r.status_code=200 AND t.request_url<>''
			  AND ((r.geo_signals->'http'->>'response_ms')::BIGINT>$2 OR (r.geo_signals->'http'->>'load_ms')::BIGINT>$6) AND r.geo_signals->'http'->>'calm_ms' IS NULL),
			ranked AS (SELECT *,ROW_NUMBER() OVER(PARTITION BY suspect ORDER BY ms DESC,target_id) position FROM slow)
			SELECT target_id,request_url FROM ranked WHERE position<=CASE WHEN suspect THEN $4::INT ELSE $5::INT END ORDER BY suspect DESC,position`,
			cfg.RunID, slowResponseMS, calmParallelRequests, calmSuspectSamples, calmResponseSamples, slowLoadMS)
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
	var mu sync.Mutex
	var ids, times, loads []int64
	queue := make(chan calmResponsePage, len(pages))
	for _, page := range pages {
		queue <- page
	}
	close(queue)
	var wg sync.WaitGroup
	for range min(calmParallelRequests, len(pages)) {
		wg.Go(func() {
			for page := range queue {
				ms, load, err := calmResponseTime(ctx, cfg, page.url, client)
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					slog.Debug("Не вдалося повторно виміряти відповідь", "target_id", page.targetID, "error", sanitizeError(err))
					continue
				}
				if ms != nil && load != nil {
					mu.Lock()
					ids, times, loads = append(ids, page.targetID), append(times, *ms), append(loads, *load)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if len(ids) == 0 {
		return nil
	}
	// Готові виміри зберігаємо, навіть якщо час на решту вже вийшов.
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), effectiveDBWriteTimeout(cfg))
	defer stop()
	return withDBMutationRetry(saveCtx, cfg, "save_calm_responses", func(qctx context.Context) error {
		_, err := pool.Exec(qctx, `UPDATE audit_results r SET geo_signals=jsonb_set(r.geo_signals,'{http}',(r.geo_signals->'http')||jsonb_build_object('calm_ms',v.ms,'calm_load_ms',v.load,'slow',v.ms>$4::BIGINT OR v.load>$6::BIGINT))
			FROM unnest($2::BIGINT[],$3::BIGINT[],$5::BIGINT[]) v(id,ms,load) WHERE r.run_id=$1 AND r.target_id=v.id`, cfg.RunID, ids, times, slowResponseMS, loads, slowLoadMS)
		return err
	})
}

func calmResponseTime(ctx context.Context, cfg Config, address string, client *http.Client) (response, load *int64, err error) {
	reqCtx, cancel := withRequestBudget(ctx, cfg.HTTPTotalTimeout)
	defer cancel()
	reqCtx, observation := observeHTTP(withPageReload(reqCtx, pageReload{timeout: cfg.HTTPTotalTimeout}))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, address, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", UserAgentStr)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	// Дочитане тіло повертає з'єднання для наступного виміру.
	if _, err = io.Copy(io.Discard, io.LimitReader(resp.Body, calmBodyLimit)); err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, nil
	}
	return observation(resp.StatusCode).ResponseMS, httpTimingFrom(reqCtx).loaded(), nil
}
