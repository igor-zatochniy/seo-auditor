package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const auditCrawlTables = "audit_results,audit_run_targets,audit_site_nodes,audit_site_edges,audit_crawl_inventory"

// disableJIT прибирає компіляцію складних запитів звіту: вона триває довше за самі
// запити. Параметр не критичний, тому помилка важлива лише для обірваного з'єднання.
func disableJIT(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, "SET jit=off"); err != nil && conn.IsClosed() {
		return err
	}
	return nil
}

// refreshAuditStatistics оновлює статистику PostgreSQL для щойно заповнених таблиць.
// Autovacuum робить це із затримкою, а доти планувальник вважає, що в нового аудиту
// лише кілька рядків: звіт про тисячу сторінок будувався б хвилинами.
func refreshAuditStatistics(ctx context.Context, pool *pgxpool.Pool, cfg Config, tables string) {
	ctx, cancel := context.WithTimeout(ctx, cfg.FinalizationTimeout)
	defer cancel()
	if _, err := pool.Exec(ctx, "ANALYZE "+tables); err != nil && ctx.Err() == nil {
		slog.Warn("Не вдалося оновити статистику бази даних; звіт може будуватися довше", "error", sanitizeError(err))
	}
}
