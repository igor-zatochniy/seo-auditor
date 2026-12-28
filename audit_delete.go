package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Каскад великого Site Crawl охоплює сотні тисяч посилань.
const auditDeleteTimeout = 2 * time.Minute

type auditDeleteBlock struct {
	Code    string
	Message string
}

func (b *auditDeleteBlock) Error() string { return b.Code }

var (
	errDeleteRunning    = &auditDeleteBlock{"audit_active", "Аудит ще виконується. Спочатку зупиніть його"}
	errDeletePending    = &auditDeleteBlock{"audit_in_use", "Аудит зараз використовує незавершене порівняння або GEO-перевірка. Спробуйте після її завершення"}
	errDeleteMonitoring = &auditDeleteBlock{"audit_monitored", "Це одна з двох останніх точок моніторингу: з нею порівнюється наступний плановий аудит. Її можна буде видалити після двох новіших планових аудитів"}
	errDeleteCompetitor = &auditDeleteBlock{"audit_competitor", "Це аудит конкурента у GEO-порівнянні. Він звільниться після видалення основного аудиту"}
)

type auditDeletePreview struct {
	Allowed       bool   `json:"allowed"`
	Reason        string `json:"reason,omitempty"`
	GEOReports    int    `json:"geo_reports"`
	SearchImports int    `json:"search_imports"`
	Scheduled     bool   `json:"scheduled"`

	block *auditDeleteBlock
}

const auditDeletePreviewSQL = `SELECT r.status='running',` + auditRunPendingWorkSQL + `,` + auditRunMonitoringPointSQL + `,` + auditRunCompetitorSQL + `,
 (SELECT COUNT(*) FROM geo_reports g WHERE g.source_run_id=r.id),
 (SELECT COUNT(*) FROM audit_search_imports i WHERE i.run_id=r.id),
 EXISTS (SELECT 1 FROM audit_schedule_runs s WHERE s.run_id=r.id)
 FROM audit_runs r WHERE r.id=$1`

func loadAuditDeletePreview(ctx context.Context, db reportQuerier, id string, lock bool) (auditDeletePreview, error) {
	query := auditDeletePreviewSQL
	if lock {
		query += ` FOR UPDATE OF r`
	}
	var preview auditDeletePreview
	var running, pending, monitoring, competitor bool
	if err := db.QueryRow(ctx, query, id).Scan(&running, &pending, &monitoring, &competitor, &preview.GEOReports, &preview.SearchImports, &preview.Scheduled); err != nil {
		return preview, err
	}
	switch {
	case running:
		preview.block = errDeleteRunning
	case pending:
		preview.block = errDeletePending
	case competitor:
		preview.block = errDeleteCompetitor
	case monitoring:
		preview.block = errDeleteMonitoring
	}
	preview.Allowed = preview.block == nil
	if preview.block != nil {
		preview.Reason = preview.block.Message
	}
	return preview, nil
}

// deleteAuditRun атомарно видаляє один завершений аудит із залежними даними.
func deleteAuditRun(ctx context.Context, pool *pgxpool.Pool, cfg Config, id string) error {
	// Після аварійного завершення запуск ще деякий час лишається running.
	if _, err := abandonStaleAuditRuns(ctx, pool, cfg); err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackSiteTransaction(tx, cfg)
	preview, err := loadAuditDeletePreview(ctx, tx, id, true)
	if err != nil {
		return err
	}
	if preview.block != nil {
		return preview.block
	}
	if _, err = tx.Exec(ctx, `DELETE FROM audit_runs WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// removeAuditReportFiles прибирає HTML-архіви видаленого аудиту. Назва містить
// лише початок ID, тому належність підтверджує повний ID у заголовку файлу.
func removeAuditReportFiles(directory, id string) error {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	suffix := "-" + id[:8] + ".html"
	var failed error
	for _, entry := range entries {
		name := entry.Name()
		archive := strings.HasPrefix(name, "seo-audit-") && strings.HasSuffix(name, suffix)
		if !entry.Type().IsRegular() || !archive && name != latestReportFilename {
			continue
		}
		path := filepath.Join(directory, name)
		owned, err := reportBelongsToRun(path, id)
		if err == nil && owned {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			failed = errors.Join(failed, fmt.Errorf("remove report %s: %w", name, err))
		}
	}
	return failed
}

func reportBelongsToRun(path, id string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	head, err := io.ReadAll(io.LimitReader(file, 4096))
	return bytes.Contains(head, []byte(id)), err
}

func isAuditDeletion(r *http.Request) bool {
	id, found := strings.CutPrefix(r.URL.Path, "/api/audits/")
	return r.Method == http.MethodDelete && found && !strings.Contains(id, "/")
}

// deleteRun не дає відновити аудит, доки триває його видалення.
func (m *AuditManager) deleteRun(ctx context.Context, id string) error {
	m.mu.Lock()
	if m.active[id] != nil || m.deleting[id] {
		m.mu.Unlock()
		return errDeleteRunning
	}
	if m.deleting == nil {
		m.deleting = make(map[string]bool)
	}
	m.deleting[id] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.deleting, id)
		m.mu.Unlock()
	}()
	return deleteAuditRun(ctx, m.pool, m.cfg, id)
}

func (s *webServer) auditDeletePreview(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	preview, err := loadAuditDeletePreview(r.Context(), s.pool, id, false)
	if err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, http.StatusOK, preview)
}

func (s *webServer) deleteAudit(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	id = strings.ToLower(id)
	err := s.manager.deleteRun(r.Context(), id)
	var block *auditDeleteBlock
	if errors.As(err, &block) {
		writeWebError(w, http.StatusConflict, block.Code, block.Message)
		return
	}
	if err != nil {
		webDBError(w, err)
		return
	}
	if err := removeAuditReportFiles(reportsDirectory, id); err != nil {
		slog.Warn("Аудит видалено, але HTML-архів залишився", "run_id", id, "error", err)
	}
	slog.Info("Аудит видалено з web", "run_id", id)
	writeWebJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
