package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// Ліміти сайтів змінюються, тому старий темп не використовуємо.
	hostPaceMaxAge       = 14 * 24 * time.Hour
	hostPaceSaveInterval = 5 * time.Minute
)

// limitedPaces повертає hosts, які обмежують темп, і безпечний інтервал для них.
// Нульовий інтервал означає, що раніше відомий ліміт зник.
func (m *hostPolicyManager) limitedPaces() map[string]time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	paces := map[string]time.Duration{}
	for host, state := range m.states {
		switch {
		case state.limited && state.interval > m.interval:
			if !state.paceKnown() {
				continue
			}
			// Пробний крок угору ще не доведено, тож беремо темп біля межі.
			paces[host] = min(max(state.interval, state.refusedPace*103/100), maxHostSlowInterval)
		case m.known[host] > 0 && !state.limited && state.interval <= m.interval:
			paces[host] = 0
		}
	}
	return paces
}

func loadHostPaces(ctx context.Context, pool *pgxpool.Pool, cfg Config) map[string]time.Duration {
	ctx, cancel := context.WithTimeout(ctx, effectiveDBFetchTimeout(cfg))
	defer cancel()
	known := map[string]time.Duration{}
	rows, err := pool.Query(ctx, `SELECT host,interval_ms FROM host_crawl_pace WHERE observed_at>CURRENT_TIMESTAMP-$1::INTERVAL
		ORDER BY observed_at DESC LIMIT $2`, hostPaceMaxAge.String(), DefaultHostStateCacheSize)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var host string
			var ms int64
			if err = rows.Scan(&host, &ms); err != nil {
				break
			}
			known[host] = time.Duration(ms) * time.Millisecond
		}
		if err == nil {
			err = rows.Err()
		}
	}
	if err != nil {
		// Без пам'яті темпу аудит лише довше шукатиме ліміт.
		slog.Warn("Не вдалося прочитати збережений темп сайтів", "error", sanitizeError(err))
	}
	return known
}

func saveHostPaces(ctx context.Context, pool *pgxpool.Pool, cfg Config, paces map[string]time.Duration) {
	for host, interval := range paces {
		err := withDBMutationRetry(ctx, cfg, "save_host_pace", func(qctx context.Context) error {
			if interval <= 0 {
				_, err := pool.Exec(qctx, `DELETE FROM host_crawl_pace WHERE host=$1`, host)
				return err
			}
			_, err := pool.Exec(qctx, `INSERT INTO host_crawl_pace(host,interval_ms) VALUES($1,$2)
				ON CONFLICT(host) DO UPDATE SET interval_ms=EXCLUDED.interval_ms,observed_at=CURRENT_TIMESTAMP`, host, max(interval.Milliseconds(), 1))
			return err
		})
		if err != nil {
			slog.Warn("Не вдалося зберегти темп сайту", "host", host, "error", sanitizeError(err))
			return
		}
	}
}

// rememberHostPaces зберігає темп під час обходу й наприкінці, щоб аварійна
// зупинка довгого аудиту не змусила наступний шукати ліміт заново.
func rememberHostPaces(pool *pgxpool.Pool, cfg Config, manager *hostPolicyManager) (stop func()) {
	done, finished := make(chan struct{}), make(chan struct{})
	save := func() {
		ctx, cancel := context.WithTimeout(context.Background(), effectiveDBWriteTimeout(cfg))
		defer cancel()
		saveHostPaces(ctx, pool, cfg, manager.limitedPaces())
	}
	go func() {
		defer close(finished)
		ticker := time.NewTicker(hostPaceSaveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				save()
				return
			case <-ticker.C:
				save()
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}
