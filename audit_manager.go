package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var errAuditBusy = errors.New("another audit is active")
var errAuditNotResumable = errors.New("audit is not resumable")

type AuditManager struct {
	mu     sync.Mutex
	root   context.Context
	pool   *pgxpool.Pool
	cfg    Config
	active string
	cancel context.CancelFunc
	closed bool
	done   chan struct{}
	// throttled — сайт, через обмеження якого активний аудит іде повільніше.
	throttled atomic.Pointer[hostSlowdown]
	offline   atomic.Pointer[string]
	// deleting захищає від resume аудиту, який саме видаляється.
	deleting map[string]bool
	execute  func(context.Context, *pgxpool.Pool, Config, bool) int
	publish  func(context.Context, *pgxpool.Pool, Config, bool)
	// finished дізнається про кожен завершений аудит, щоб підготувати його підсумок.
	finished func(context.Context, string)
}

func newAuditManager(ctx context.Context, pool *pgxpool.Pool, cfg Config) *AuditManager {
	return &AuditManager{root: ctx, pool: pool, cfg: cfg, execute: executeCapturedAuditRun, publish: publishAuditReportContext}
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
	if m.closed || m.root.Err() != nil || m.active != "" || m.deleting[resumeID] {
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
	m.launchLocked(cfg)
	return cfg.RunID, nil
}

// Викликається лише під m.mu після успішного commit запуску та його цілей.
func (m *AuditManager) launchLocked(cfg Config) {
	cfg = withCrawlSpeed(cfg)
	runCtx, cancel := context.WithCancel(m.root)
	m.throttled.Store(nil)
	m.offline.Store(nil)
	runCtx = withHostOutageObserver(runCtx, func(host string, active bool) {
		if active {
			m.offline.Store(&host)
		} else if current := m.offline.Load(); current != nil && *current == host {
			m.offline.Store(nil)
		}
	})
	runCtx = withHostPace(runCtx, func(host string, interval time.Duration, slowed bool) {
		if slowed {
			m.throttled.Store(&hostSlowdown{host: host, interval: interval})
		} else if current := m.throttled.Load(); current != nil && current.host == host {
			m.throttled.Store(nil)
		}
	})
	m.active, m.cancel, m.done = cfg.RunID, cancel, make(chan struct{})
	go func() {
		defer cancel()
		code := m.execute(runCtx, m.pool, cfg, false)
		if code == exitSuccess && runCtx.Err() == nil {
			m.publish(runCtx, m.pool, cfg, false)
		}
		slog.Info("Web-аудит завершився", "run_id", cfg.RunID, "exit_code", code)
		m.mu.Lock()
		m.active, m.cancel = "", nil
		close(m.done)
		m.mu.Unlock()
		if m.finished != nil && m.root.Err() == nil {
			m.finished(m.root, cfg.RunID)
		}
	}()
}

func (m *AuditManager) slowdown(id string) *hostSlowdown {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != id {
		return nil
	}
	return m.throttled.Load()
}

// offlineHost називає сайт, на відновлення зв'язку з яким чекає обхід.
func (m *AuditManager) offlineHost(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if host := m.offline.Load(); m.active == id && host != nil {
		return *host
	}
	return ""
}

func (m *AuditManager) cancelRun(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != id || m.cancel == nil {
		return false
	}
	m.cancel()
	return true
}

func (m *AuditManager) shutdown() {
	m.mu.Lock()
	m.closed = true
	done := m.done
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Unlock()
	if done != nil {
		<-done
	}
}
