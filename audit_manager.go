package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errAuditBusy = errors.New("audit cannot start now")
var errAuditNotResumable = errors.New("audit is not resumable")

// errSiteBusy називає сайт, який уже перевіряє інший аудит.
type errSiteBusy struct{ host string }

func (e errSiteBusy) Error() string { return "site is already being audited: " + e.host }

// AuditManager веде всі аудити цієї програми. Різні сайти перевіряються одночасно, а один
// сайт — ні: два обходи разом навантажили б його вдвічі, і сайт почав би відмовляти обом.
type AuditManager struct {
	mu     sync.Mutex
	root   context.Context
	pool   *pgxpool.Pool
	cfg    Config
	active map[string]*activeAudit
	closed bool
	// done закривається, коли завершився останній з аудитів, що виконувалися.
	done     chan struct{}
	capacity *auditCapacity
	// deleting захищає від resume аудиту, який саме видаляється.
	deleting map[string]bool
	execute  func(context.Context, *pgxpool.Pool, Config, bool) int
	publish  func(context.Context, *pgxpool.Pool, Config, bool)
	// finished дізнається про кожен завершений аудит, щоб підготувати його підсумок.
	finished func(context.Context, string)
}

type activeAudit struct {
	cancel context.CancelFunc
	hosts  map[string]bool
	// throttled — сайт, через обмеження якого аудит іде повільніше.
	throttled atomic.Pointer[hostSlowdown]
	offline   atomic.Pointer[string]
}

func newAuditManager(ctx context.Context, pool *pgxpool.Pool, cfg Config) *AuditManager {
	return &AuditManager{root: ctx, pool: pool, cfg: cfg, active: make(map[string]*activeAudit), capacity: newAuditCapacity(cfg),
		execute: executeCapturedAuditRun, publish: publishAuditReportContext}
}

// checkLocked пояснює, чому аудит цих сайтів зараз не можна почати.
func (m *AuditManager) checkLocked(hosts map[string]bool) error {
	if m.closed || m.root.Err() != nil {
		return errAuditBusy
	}
	for _, audit := range m.active {
		for host := range hosts {
			if audit.hosts[host] {
				return errSiteBusy{host}
			}
		}
	}
	return nil
}

// checkIdleLocked стримує аудити, які програма починає сама. Після простою настає час одразу
// багатьох розкладів, тому вони йдуть по одному й не заважають тим, які запустила людина.
func (m *AuditManager) checkIdleLocked() error {
	if m.closed || m.root.Err() != nil || len(m.active) > 0 {
		return errAuditBusy
	}
	return nil
}

func (m *AuditManager) start(ctx context.Context, urls []string, resumeID string, siteOptions ...siteCrawlOptions) (string, error) {
	return m.startWithRendering(ctx, urls, resumeID, m.cfg.RenderJavaScript, siteOptions...)
}

func (m *AuditManager) startWithRendering(ctx context.Context, urls []string, resumeID string, renderJS bool, siteOptions ...siteCrawlOptions) (string, error) {
	return m.startWithSpeed(ctx, urls, resumeID, renderJS, m.cfg.CrawlSpeed, siteOptions...)
}

func (m *AuditManager) startWithSpeed(ctx context.Context, urls []string, resumeID string, renderJS bool, speed string, siteOptions ...siteCrawlOptions) (string, error) {
	ctx, cancelInit := context.WithCancel(ctx)
	stopInit := context.AfterFunc(m.root, cancelInit)
	defer stopInit()
	defer cancelInit()
	m.mu.Lock()
	defer m.mu.Unlock()
	hosts := auditHosts(urls...)
	if len(siteOptions) > 0 {
		hosts = auditHosts(siteOptions[0].RootURL)
	}
	if err := m.checkLocked(hosts); err != nil {
		return "", err
	}
	if m.deleting[resumeID] || m.active[resumeID] != nil {
		return "", errAuditBusy
	}
	cfg := m.cfg
	cfg.RenderJavaScript = renderJS
	cfg.CrawlSpeed = speed
	cfg.RunID = newWebRunID()
	if resumeID != "" {
		cfg.RunID = resumeID
		if _, err := abandonStaleAuditRuns(ctx, m.pool, cfg); err != nil {
			return "", err
		}
		run, err := loadWebRun(ctx, m.pool, cfg, resumeID)
		if err != nil {
			return "", err
		}
		if !run.Resumable {
			return "", errAuditNotResumable
		}
		cfg.RenderJavaScript = run.RenderJavaScript
		if _, err := loadSiteCrawl(ctx, m.pool, cfg); err != nil {
			return "", err
		}
		if hosts, err = loadAuditHosts(ctx, m.pool, resumeID); err != nil {
			return "", err
		}
		if err := m.checkLocked(hosts); err != nil {
			return "", err
		}
		if err := createAuditRun(ctx, m.pool, &cfg); err != nil {
			return "", err
		}
	} else if err := validateRendering(cfg); err != nil {
		return "", err
	} else if len(siteOptions) > 0 {
		if err := createSiteAuditRun(ctx, m.pool, &cfg, siteOptions[0]); err != nil {
			return "", err
		}
	} else if err := createExplicitAuditRun(ctx, m.pool, &cfg, urls); err != nil {
		return "", err
	}
	m.launchLocked(cfg, hosts)
	return cfg.RunID, nil
}

// loadAuditHosts знаходить сайти аудиту, який продовжують.
func loadAuditHosts(ctx context.Context, pool *pgxpool.Pool, runID string) (map[string]bool, error) {
	rows, err := pool.Query(ctx, `SELECT origin FROM audit_site_crawls WHERE run_id=$1
		UNION ALL SELECT request_url FROM audit_run_targets WHERE run_id=$1 AND request_url<>'' AND NOT EXISTS(SELECT 1 FROM audit_site_crawls WHERE run_id=$1)`, runID)
	if err != nil {
		return nil, err
	}
	addresses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	return auditHosts(addresses...), nil
}

// Викликається лише під m.mu після успішного commit запуску та його цілей.
func (m *AuditManager) launchLocked(cfg Config, hosts map[string]bool) {
	cfg = withCrawlSpeed(cfg)
	runCtx, cancel := context.WithCancel(withAuditCapacity(m.root, m.capacity))
	audit := &activeAudit{cancel: cancel, hosts: hosts}
	runCtx = withHostOutageObserver(runCtx, func(host string, active bool) {
		if active {
			audit.offline.Store(&host)
		} else if current := audit.offline.Load(); current != nil && *current == host {
			audit.offline.Store(nil)
		}
	})
	runCtx = withHostPace(runCtx, func(host string, interval time.Duration, slowed bool) {
		if slowed {
			audit.throttled.Store(&hostSlowdown{host: host, interval: interval})
		} else if current := audit.throttled.Load(); current != nil && current.host == host {
			audit.throttled.Store(nil)
		}
	})
	if len(m.active) == 0 {
		m.done = make(chan struct{})
	}
	m.active[cfg.RunID] = audit
	go func() {
		defer cancel()
		code := m.execute(runCtx, m.pool, cfg, false)
		if code == exitSuccess && runCtx.Err() == nil {
			// Звіти лежать в одній теці, тож записуються по черзі.
			m.capacity.reporting.Lock()
			m.publish(runCtx, m.pool, cfg, false)
			m.capacity.reporting.Unlock()
		}
		slog.Info("Web-аудит завершився", "run_id", cfg.RunID, "exit_code", code)
		m.mu.Lock()
		if delete(m.active, cfg.RunID); len(m.active) == 0 {
			close(m.done)
		}
		m.mu.Unlock()
		if m.finished != nil && m.root.Err() == nil {
			m.finished(m.root, cfg.RunID)
		}
	}()
}

func (m *AuditManager) slowdown(id string) *hostSlowdown {
	m.mu.Lock()
	defer m.mu.Unlock()
	if audit := m.active[id]; audit != nil {
		return audit.throttled.Load()
	}
	return nil
}

// offlineHost називає сайт, на відновлення зв'язку з яким чекає обхід.
func (m *AuditManager) offlineHost(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if audit := m.active[id]; audit != nil {
		if host := audit.offline.Load(); host != nil {
			return *host
		}
	}
	return ""
}

func (m *AuditManager) cancelRun(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	audit := m.active[id]
	if audit == nil {
		return false
	}
	audit.cancel()
	return true
}

func (m *AuditManager) shutdown() {
	m.mu.Lock()
	m.closed = true
	done := m.done
	for _, audit := range m.active {
		audit.cancel()
	}
	m.mu.Unlock()
	if done != nil {
		<-done
	}
}
