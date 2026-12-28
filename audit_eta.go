package main

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	auditPaceWindow = 5 * time.Minute
	// Менше сторінок або часу дають випадковий прогноз.
	auditPaceMinPages    = 5
	auditPaceMinDuration = 20 * time.Second
	// Черга sitemap змінюється повільно, а запит до реєстру не миттєвий.
	sitemapQueueCacheTime = 15 * time.Second
)

// hostSlowdown описує темп, до якого обхід змусив сам сайт.
type hostSlowdown struct {
	host     string
	interval time.Duration
}

// sitemapQueueCache пам'ятає чергу кожного аудиту, що виконується.
type sitemapQueueCache struct {
	mu   sync.Mutex
	runs map[string]sitemapQueue
}

type sitemapQueue struct {
	at    time.Time
	pages int64
	total int64
}

// pending рахує сторінки sitemap, які ще не стали цілями аудиту: без них
// відсоток і прогноз показували б лише вже знайдену частину сайту.
func (c *sitemapQueueCache) pending(ctx context.Context, pool *pgxpool.Pool, runID string, total int64) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if known, ok := c.runs[runID]; ok && time.Since(known.at) < sitemapQueueCacheTime {
		// Сторінки, що відтоді стали цілями, вже враховано серед них.
		return max(known.pages-max(total-known.total, 0), 0), nil
	}
	var pages int64
	var ready bool
	err := pool.QueryRow(ctx, `SELECT s.sitemap_state<>'pending',CASE WHEN s.use_sitemaps AND s.competitor_selection IS NULL THEN
		(SELECT COUNT(*) FROM audit_crawl_inventory i WHERE i.run_id=s.run_id AND (i.sources&2)>0 AND (i.deferred&8)=0
		 AND NOT EXISTS(SELECT 1 FROM audit_site_nodes n WHERE n.run_id=i.run_id AND n.url_fingerprint=i.fingerprint)) ELSE 0 END
		+(SELECT COALESCE(SUM(LEAST(v.pages,$2)),0)::BIGINT FROM (SELECT COUNT(*) pages FROM audit_site_variants WHERE run_id=s.run_id GROUP BY variant) v)
		FROM audit_site_crawls s WHERE s.run_id=$1`, runID, variantSampleSize).Scan(&ready, &pages)
	if err != nil {
		return 0, err
	}
	if ready {
		maps.DeleteFunc(c.runs, func(_ string, known sitemapQueue) bool { return time.Since(known.at) >= sitemapQueueCacheTime })
		if c.runs == nil {
			c.runs = make(map[string]sitemapQueue)
		}
		c.runs[runID] = sitemapQueue{at: time.Now(), pages: pages, total: total}
	}
	return pages, nil
}

// addRunningEstimate доповнює progress активного аудиту темпом і прогнозом.
func addRunningEstimate(ctx context.Context, pool *pgxpool.Pool, queue *sitemapQueueCache, slowdown *hostSlowdown, p *webProgress) error {
	done := p.Counts["completed"] + p.Counts["failed"]
	remaining := p.Counts["pending"] + p.Counts["running"]
	if p.Run.Mode == "site" {
		var maxPages int64
		if err := pool.QueryRow(ctx, `SELECT max_pages FROM audit_site_crawls WHERE run_id=$1`, p.Run.ID).Scan(&maxPages); err != nil {
			return err
		}
		queued, err := queue.pending(ctx, pool, p.Run.ID, p.Run.Total)
		if err != nil {
			return err
		}
		remaining += min(queued, max(maxPages-p.Run.Total, 0))
	}
	p.Remaining = remaining
	if done+remaining > 0 {
		p.Percentage = 100 * float64(done) / float64(done+remaining)
	}
	if slowdown != nil {
		p.Throttled = slowdown.host
		if slowdown.interval <= 0 {
			// Темп перших секунд дав би нереальний прогноз.
			return nil
		}
		if p.Run.Mode == "site" {
			p.PagesPerMinute = float64(time.Minute) / float64(slowdown.interval)
		}
	}
	if p.PagesPerMinute == 0 {
		var pages int64
		var seconds float64
		if err := pool.QueryRow(ctx, `SELECT COUNT(*),COALESCE(EXTRACT(EPOCH FROM CURRENT_TIMESTAMP-MIN(finished_at)),0)::FLOAT8 FROM audit_run_targets
			WHERE run_id=$1 AND status IN ('completed','failed') AND finished_at>CURRENT_TIMESTAMP-$2::INTERVAL`, p.Run.ID, auditPaceWindow.String()).Scan(&pages, &seconds); err != nil {
			return err
		}
		if pages >= auditPaceMinPages && seconds >= auditPaceMinDuration.Seconds() {
			p.PagesPerMinute = float64(pages) * 60 / seconds
		}
	}
	if p.PagesPerMinute > 0 && remaining > 0 {
		p.RemainingSeconds = int64(float64(remaining) * 60 / p.PagesPerMinute)
	}
	return nil
}
