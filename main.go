package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/desktop"
	"github.com/igor-zatochniy/seo-auditor/internal/render"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	UserAgentStr = "Go-SEOParser-Bot/1.0"

	QueueBufferPerWorker = 2
	MaxRobotsRedirects   = 5
)

// serveConnections — найбільше з'єднань вебсервісу з PostgreSQL, менше за ліміт бази програми.
const serveConnections = 40

const (
	exitSuccess  = 0
	exitFatal    = 1
	exitCanceled = 130
)

const (
	scanStatusCompleted       = "completed"
	scanStatusRedirect        = "redirect"
	scanStatusBlockedByRobots = "blocked_by_robots"
	scanStatusFailed          = "failed"
	// scanStatusFile — робочий файл (Excel, PDF, зображення), а не сторінка HTML.
	scanStatusFile = "file"

	robotsOutcomeAllowed     = "allowed"
	robotsOutcomeDisallowed  = "disallowed"
	robotsOutcomeUnavailable = "unavailable"
	robotsOutcomeNotChecked  = "not_checked"

	errorCodeRobotsUnavailable     = "robots_unavailable"
	errorCodeRequestCreationFailed = "request_creation_failed"
	errorCodeRequestFailed         = "request_failed"
	errorCodeMissingContentType    = "missing_content_type"
	errorCodeResponseParseFailed   = "response_parse_failed"
	errorCodeInvalidTargetURL      = "invalid_target_url"
	errorCodeInternal              = "internal_error"
	errorCodeStorageRejected       = "storage_rejected"
	errorCodeRateLimited           = "rate_limited"
	errorCodeBotChallenge          = "bot_challenge"
)

func main() {
	os.Exit(run())
}

// defaultMode — режим без аргументів. Збірка програми для Windows замінює його на desktop.
var defaultMode = "run"

func run() int {
	mode := defaultMode
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "retention":
		return runRetentionCommand(os.Args[2:])
	case "desktop":
		return desktop.Run(func(ctx context.Context, log io.Writer, listen func() (net.Listener, error)) int {
			return runAuditor(ctx, "serve", log, listen)
		})
	case "quit":
		return desktop.Quit()
	case "run", "serve":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runAuditor(ctx, mode, os.Stdout, nil)
	}
	slog.Error("Невідомий режим; використовуйте run, serve або desktop")
	return exitFatal
}

// runAuditor готує базу й виконує один режим. listen потрібен лише serve, якому порт уже відкрили.
func runAuditor(signalCtx context.Context, mode string, log io.Writer, listen func() (net.Listener, error)) (exitCode int) {
	bootstrapLogger := slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(bootstrapLogger)
	cfg, err := loadConfig()
	if err != nil {
		slog.Error("Некоректна конфігурація рантайму", "error", err)
		return exitFatal
	}
	logger := slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: cfg.LogLevel}))
	if mode == "run" {
		logger = logger.With("run_id", cfg.RunID)
	}
	slog.SetDefault(logger)

	slog.Info("Запускається етичний SEO-аудитор")

	slog.Info(
		"Конфігурацію рантайму ініціалізовано",
		"worker_instance_id",
		cfg.WorkerInstanceID,
		"workers",
		cfg.Workers,
		"http_attempt_timeout",
		cfg.HTTPAttemptTimeout.String(),
		"http_total_timeout",
		cfg.HTTPTotalTimeout.String(),
		"robots_attempt_timeout",
		cfg.RobotsAttemptTimeout.String(),
		"robots_total_timeout",
		cfg.RobotsTotalTimeout.String(),
		"db_migration_timeout",
		cfg.DBMigrationTimeout.String(),
		"stale_recovery_batch_timeout",
		cfg.StaleRecoveryBatchTimeout.String(),
		"report_export_timeout",
		cfg.ReportExportTimeout.String(),
		"audit_run_heartbeat",
		cfg.AuditRunHeartbeatInterval.String(),
		"heartbeat_failure_threshold",
		cfg.HeartbeatFailureThreshold,
		"stale_run_threshold",
		cfg.StaleRunThreshold.String(),
		"target_lease_duration",
		cfg.TargetLeaseDuration.String(),
		"shutdown_timeout",
		cfg.ShutdownTimeout.String(),
		"finalization_timeout",
		cfg.FinalizationTimeout.String(),
		"stop_grace_period",
		cfg.StopGracePeriod.String(),
		"per_host_interval",
		cfg.RateLimitInterval.String(),
		"max_concurrent_per_host",
		cfg.MaxConcurrentPerHost,
		"robots_cache_ttl",
		cfg.RobotsCacheTTL.String(),
		"max_html_body_bytes",
		cfg.MaxHTMLBodyBytes,
	)

	if cfg.EgressGuardRequired {
		if err := waitForEgressGuard(signalCtx, probeEgressGuard, egressGuardTimeout, egressProbeInterval); err != nil {
			slog.Error("Мережевий захист не активний; запуск зупинено до будь-яких запитів", "error", err)
			return exitFatal
		}
	}

	poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		slog.Error("Не вдалося розібрати рядок підключення до PostgreSQL", "error", err)
		return exitFatal
	}

	raiseMemoryLimit(cfg)
	poolConfig.MaxConns = int32(withCrawlSpeed(cfg).Workers + 2)
	if mode == "serve" {
		// Кілька аудитів зберігають сторінки одночасно, а з'єднання відкриваються лише за потреби.
		poolConfig.MaxConns = max(poolConfig.MaxConns+4, serveConnections)
	}
	poolConfig.MinConns = 2
	if poolConfig.MinConns > poolConfig.MaxConns {
		poolConfig.MinConns = poolConfig.MaxConns
	}
	poolConfig.MaxConnIdleTime = 15 * time.Minute
	poolConfig.MaxConnLifetime = 1 * time.Hour
	poolConfig.AfterConnect = disableJIT

	dbInitCtx, dbCancel := context.WithTimeout(signalCtx, cfg.DBConnectTimeout)
	dbPool, err := pgxpool.NewWithConfig(dbInitCtx, poolConfig)
	if err != nil {
		dbCancel()
		slog.Error("Не вдалося ініціалізувати пул підключень PostgreSQL", "error", err)
		return exitFatal
	}

	dbRetryPolicy := retryPolicy{maxRetries: cfg.DBMaxRetries, baseDelay: cfg.RetryBaseDelay, maxDelay: cfg.RetryMaxDelay}
	if err := retryDBOperation(dbInitCtx, "ping", dbRetryPolicy, func() error {
		return dbPool.Ping(dbInitCtx)
	}); err != nil {
		dbCancel()
		dbPool.Close()
		slog.Error("PostgreSQL недоступний під час перевірки підключення", "error", err)
		return exitFatal
	}
	dbCancel()

	dbMigrationCtx, dbMigrationCancel := context.WithTimeout(signalCtx, cfg.DBMigrationTimeout)
	if err := applySchemaMigrations(dbMigrationCtx, cfg); err != nil {
		dbMigrationCancel()
		dbPool.Close()
		slog.Error("Не вдалося застосувати міграції PostgreSQL", "error", err)
		return exitFatal
	}
	dbMigrationCancel()

	abandonedRuns, err := abandonStaleAuditRuns(signalCtx, dbPool, cfg)
	if err != nil {
		dbPool.Close()
		slog.Error("Не вдалося позначити застарілі запуски аудиту як abandoned", "error", err)
		return exitFatal
	}
	if abandonedRuns > 0 {
		slog.Warn("Застарілі running-запуски позначено як abandoned", "count", abandonedRuns)
	}
	clearedRetainedURLs, err := clearRetainedTerminalAuditRunTargetURLs(signalCtx, dbPool, cfg)
	if err != nil {
		dbPool.Close()
		slog.Error("Не вдалося очистити збережені URL завершених запусків", "error", err)
		return exitFatal
	}
	if clearedRetainedURLs > 0 {
		slog.Info("Очищено URL завершених запусків після перерваної фіналізації", "count", clearedRetainedURLs)
	}

	defer dbPool.Close()
	if mode == "serve" {
		return serveAuditor(signalCtx, dbPool, cfg, listen)
	}
	if err := createAuditRun(signalCtx, dbPool, &cfg); err != nil {
		slog.Error("Не вдалося зареєструвати запуск аудиту", "error", err)
		return exitFatal
	}
	slog.Info(
		"Підключення до PostgreSQL підтверджено, схема актуальна та запуск аудиту зареєстровано",
		"owner_generation",
		cfg.OwnerGeneration,
		"max_conns",
		poolConfig.MaxConns,
	)

	return executeCapturedAuditRun(signalCtx, dbPool, cfg, true)
}

// Both entry points share ownership, heartbeat, persistence and shutdown semantics.
func executeCapturedAuditRun(signalCtx context.Context, dbPool *pgxpool.Pool, cfg Config, publish bool) (exitCode int) {
	if cfg.RenderJavaScript {
		cfg.Workers = 1
	}
	logger := slog.Default()
	if !publish {
		logger = logger.With("run_id", cfg.RunID)
	}
	runCompletion := auditRunCompletion{Status: auditRunStatusFailed}
	var site *siteCrawl
	workCtx, cancelWork := context.WithCancelCause(signalCtx)
	defer cancelWork(context.Canceled)
	heartbeatCtx, stopHeartbeat := context.WithCancel(context.Background())
	heartbeatDone := startAuditRunHeartbeat(heartbeatCtx, dbPool, cfg, func(err error) {
		logger.Error("Втрачено надійний heartbeat запуску; планування нових targets зупиняється", "error", err)
		cancelWork(err)
	})
	defer func() {
		if signalCtx.Err() == nil {
			if cause := context.Cause(workCtx); cause != nil && !errors.Is(cause, context.Canceled) {
				runCompletion.Status = auditRunStatusFailed
				exitCode = exitFatal
			}
		}

		finalizationCtx, cancelFinalization := context.WithTimeout(
			context.Background(),
			cfg.FinalizationTimeout,
		)
		defer cancelFinalization()
		if site != nil {
			if err := dbPool.QueryRow(finalizationCtx, `SELECT total_urls FROM audit_runs WHERE id=$1 AND owner_generation=$2`, cfg.RunID, effectiveOwnerGeneration(cfg)).Scan(&runCompletion.TotalURLs); err != nil {
				logger.Error("Не вдалося прочитати Site Crawl counters", "error", err)
				runCompletion.Status = auditRunStatusFailed
				exitCode = exitFatal
			}
		}
		// A captured web snapshot may be canceled before its first read.
		if runCompletion.TotalURLs == 0 {
			if err := dbPool.QueryRow(finalizationCtx,
				`SELECT total_urls, successful_urls, failed_urls FROM audit_runs WHERE id=$1 AND owner_generation=$2`,
				cfg.RunID, effectiveOwnerGeneration(cfg)).Scan(&runCompletion.TotalURLs, &runCompletion.SuccessfulURLs, &runCompletion.FailedURLs); err != nil {
				logger.Error("Не вдалося прочитати counters перед фіналізацією", "run_id", cfg.RunID, "error", err)
			}
		}

		if warning := siteStopWarning(context.Cause(workCtx)); site != nil && warning != "" {
			if err := markSiteStopped(finalizationCtx, dbPool, cfg, warning); err != nil {
				logger.Error("Не вдалося зберегти причину зупинки обходу", "error", sanitizeError(err))
			}
		}
		terminalErr := persistAuditRunTerminalState(
			finalizationCtx,
			dbPool,
			cfg.RunID,
			runCompletion,
			cfg,
		)
		stopHeartbeat()
		<-heartbeatDone
		if terminalErr != nil {
			logger.Error("Не вдалося записати terminal status запуску аудиту", "error", terminalErr)
			exitCode = exitFatal
			return
		}
		if _, err := clearAuditRunTargetURLs(finalizationCtx, dbPool, cfg.RunID, cfg); err != nil {
			logger.Error("Не вдалося очистити збережені URL завершеного запуску", "error", err)
			exitCode = exitFatal
		}
		if publish && signalCtx.Err() == nil {
			publishAuditReport(dbPool, cfg)
		} else if signalCtx.Err() != nil {
			logger.Info("HTML-звіт пропущено під час завершення за системним сигналом")
		}
	}()

	if cfg.RenderJavaScript {
		render.WarmUp(workCtx, cfg.RenderBrowserURL)
	}
	var err error
	site, err = loadSiteCrawl(workCtx, dbPool, cfg)
	if err != nil {
		if signalCtx.Err() != nil {
			runCompletion.Status = auditRunStatusCanceled
			return exitCanceled
		}
		logger.Error("Не вдалося прочитати параметри Site Crawl", "error", err)
		return exitFatal
	}
	if site != nil {
		if !cfg.AdaptiveConcurrency {
			cfg.Workers = min(cfg.Workers, 4)
		}
		cfg.DiscoverRenderedLinks = site.DiscoverRendered
	}
	targetSnapshot, err := captureAuditRunTargets(workCtx, dbPool, cfg)
	if err != nil {
		if signalCtx.Err() != nil {
			runCompletion.Status = auditRunStatusCanceled
			logger.Warn("Запуск скасовано до фіксації стабільного набору цілей", "error", signalCtx.Err())
			return exitCanceled
		}
		if cause := context.Cause(workCtx); cause != nil {
			logger.Error("Heartbeat завершився фатально до фіксації стабільного набору цілей", "error", cause)
			return exitFatal
		}
		logger.Error("Не вдалося зафіксувати стабільний набір цілей аудиту", "error", err)
		return exitFatal
	}
	if targetSnapshot.Total == 0 {
		logger.Warn("Стабільний набір цілей аудиту порожній")
		if signalCtx.Err() != nil {
			runCompletion.Status = auditRunStatusCanceled
			return exitCanceled
		}
		runCompletion.Status = auditRunStatusCompleted
		return exitSuccess
	}
	runCompletion.TotalURLs = targetSnapshot.Total
	runCompletion.SuccessfulURLs = int(targetSnapshot.Successful)
	runCompletion.FailedURLs = int(targetSnapshot.Failed)
	logger.Info(
		"Зафіксовано стабільний набір цілей аудиту",
		"high_watermark",
		targetSnapshot.HighWatermark,
		"total_urls",
		targetSnapshot.Total,
		"already_successful",
		targetSnapshot.Successful,
		"already_failed",
		targetSnapshot.Failed,
		"batch_size",
		cfg.URLBatchSize,
	)

	queueCapacity := cfg.Workers * QueueBufferPerWorker
	jobs := make(chan AuditTarget, queueCapacity)
	results := make(chan Result, queueCapacity)

	// Час однієї спроби обмежує retryRoundTripper: повільній сторінці він дає більше.
	pageCustomTransport := newHTTPTransport(cfg, cfg.HTTPTotalTimeout)
	robotsCustomTransport := newHTTPTransport(cfg, cfg.RobotsAttemptTimeout)
	hostPolicies := newHostPolicyManager(
		cfg.RateLimitInterval,
		cfg.MaxConcurrentPerHost,
		DefaultHostStateCacheSize,
		MaxRetryAfterDelay,
	)
	hostPolicies.adaptive = cfg.AdaptiveConcurrency
	hostPolicies.onPace, _ = signalCtx.Value(hostPaceKey{}).(func(string, time.Duration, bool))
	hostPolicies.known = loadHostPaces(workCtx, dbPool, cfg)
	defer rememberHostPaces(dbPool, cfg, hostPolicies)()
	pageRetryingTransport := &retryRoundTripper{
		base:     pageCustomTransport,
		policies: hostPolicies,
		policy: retryPolicy{
			maxRetries:     cfg.HTTPMaxRetries,
			attemptTimeout: cfg.HTTPAttemptTimeout,
			baseDelay:      cfg.RetryBaseDelay,
			maxDelay:       cfg.RetryMaxDelay,
		},
	}
	robotsRetryingTransport := &retryRoundTripper{
		base:     robotsCustomTransport,
		policies: hostPolicies,
		policy: retryPolicy{
			maxRetries:     cfg.HTTPMaxRetries,
			attemptTimeout: cfg.RobotsAttemptTimeout,
			baseDelay:      cfg.RetryBaseDelay,
			maxDelay:       cfg.RetryMaxDelay,
		},
	}
	robotsCache := newRobotsPolicyCache(cfg.RobotsCacheTTL, DefaultRobotsCacheMaxEntries)

	prefetch := &pagePrefetch{base: pageRetryingTransport}
	pageHTTPClient := &http.Client{
		Transport: prefetch,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	robotsHTTPClient := newRobotsHTTPClient(robotsRetryingTransport)
	defer pageCustomTransport.CloseIdleConnections()
	defer robotsCustomTransport.CloseIdleConnections()
	if site != nil {
		if err := followSiteRoot(workCtx, dbPool, cfg, site, pageHTTPClient, robotsHTTPClient, robotsCache, prefetch); err != nil {
			logger.Error("Не вдалося перевірити стартовий URL", "error", sanitizeError(err))
			if signalCtx.Err() != nil {
				runCompletion.Status = auditRunStatusCanceled
				return exitCanceled
			}
			return exitFatal
		}
		if err := initializeSiteSitemaps(workCtx, dbPool, cfg, site, pageHTTPClient, robotsHTTPClient, robotsCache); err != nil {
			logger.Error("Не вдалося завершити discovery sitemap", "error", sanitizeError(err))
			if signalCtx.Err() != nil {
				runCompletion.Status = auditRunStatusCanceled
				return exitCanceled
			}
			return exitFatal
		}
	}

	operationCtx, cancelOperations := context.WithCancel(context.WithoutCancel(workCtx))
	defer cancelOperations()
	reachability := newHostReachability(signalCtx, pageCustomTransport)
	reachability.onRecovered = hostPolicies.forgetOutage
	operationCtx = withHostReachability(operationCtx, reachability)
	if cfg.RenderJavaScript {
		operationCtx = withRenderFiles(operationCtx, newBrowserClient(cfg, *pageRetryingTransport))
	}
	processingDone := make(chan struct{})
	shutdownGuardDone := guardGracefulShutdown(
		workCtx,
		processingDone,
		cfg.ShutdownTimeout,
		cancelOperations,
	)

	var wg sync.WaitGroup
	var siteFailure func(error)
	if site != nil {
		siteFailure = func(err error) { cancelWork(err) }
	}
	for w := 1; w <= cfg.Workers; w++ {
		wg.Add(1)
		go worker(workCtx, operationCtx, w, jobs, results, pageHTTPClient, robotsHTTPClient, robotsCache, dbPool, cfg, &wg, siteFailure)
	}

	streamDone := make(chan urlStreamSummary, 1)
	streamFinished := make(chan struct{})
	go func() {
		defer close(jobs)
		defer close(streamFinished)
		streamDone <- streamTargetURLs(
			workCtx,
			cfg.URLBatchSize,
			cfg,
			jobs,
			results,
			func(ctx context.Context, limit int) ([]targetURLRecord, error) {
				if site != nil {
					return claimSiteTargetBatch(ctx, dbPool, cfg, limit, site)
				}
				return claimTargetURLBatch(ctx, dbPool, cfg, limit)
			},
		)
	}()

	go func() {
		closeResultsAfterProducers(&wg, streamFinished, results)
	}()

	logger.Info("Починається паралельна обробка URL та збереження результатів")
	var hooks resultPersistenceHooks
	var resourceChecks *resourceStage
	if site != nil {
		ownText := newOwnTextTracker(dbPool, cfg, site.Template)
		var resources *resourceCollector
		if site.CheckResources {
			if resourceChecks, err = startResourceStage(workCtx, dbPool, cfg, site, pageHTTPClient, robotsHTTPClient, robotsCache, reachability); err != nil {
				logger.Warn("Картинки, файли та зовнішні посилання не перевірятимуться", "error", sanitizeError(err))
			} else {
				defer resourceChecks.stop()
				resources = newResourceCollector(dbPool, cfg, site, resourceChecks)
			}
		}
		hooks = resultPersistenceHooks{
			prepare: ownText.prepare,
			saved: func(ctx context.Context, res Result) {
				ownText.saved(ctx, res)
				if resources != nil {
					resources.saved(ctx, res)
				}
			},
			finish: func(ctx context.Context) {
				ownText.apply(ctx)
				if resources != nil {
					resources.flush(ctx)
					site.ResourcesLimited = resources.limited
				}
			},
			before: func(ctx context.Context, tx pgx.Tx) error { return lockSiteOwner(ctx, tx, cfg) },
			after: func(ctx context.Context, tx pgx.Tx, res Result) error {
				return persistSiteDiscovery(ctx, tx, cfg, site, res)
			},
			onFailure: siteFailure,
		}
	}
	summary := saveResults(operationCtx, dbPool, results, cfg, hooks)
	streamSummary := <-streamDone
	close(processingDone)
	<-shutdownGuardDone
	if site != nil && workCtx.Err() == nil {
		current, err := summarizeAuditRunTargets(workCtx, dbPool, cfg)
		if err != nil {
			logger.Error("Не вдалося прочитати підсумок Site Crawl", "error", err)
			return exitFatal
		}
		targetSnapshot.Total = current.Total
		runCompletion.TotalURLs = current.Total
	}

	shutdownRequested := signalCtx.Err() != nil
	heartbeatFailure := signalCtx.Err() == nil && context.Cause(workCtx) != nil
	streamCanceledByLifecycle := workCtx.Err() != nil && errors.Is(streamSummary.Error, context.Canceled)
	previouslyProcessed := targetSnapshot.Successful + targetSnapshot.Failed
	unprocessedTargets := targetSnapshot.Total - previouslyProcessed - int64(streamSummary.Queued+streamSummary.Skipped)
	if unprocessedTargets < 0 {
		unprocessedTargets = 0
	}
	expectedResults := streamSummary.Queued + streamSummary.Skipped
	missingResults := expectedResults - summary.Received
	if missingResults < 0 {
		missingResults = 0
	}
	runCompletion.SuccessfulURLs = int(targetSnapshot.Successful) + summary.Successful
	runCompletion.FailedURLs = int(targetSnapshot.Failed) + summary.Failed + missingResults
	if streamSummary.Error != nil && !streamCanceledByLifecycle {
		runCompletion.FailedURLs += int(unprocessedTargets)
		logger.Error(
			"Потокове читання стабільного набору цілей завершилося помилкою",
			"error",
			streamSummary.Error,
			"queued_urls",
			streamSummary.Queued,
			"saved_results",
			summary.Saved,
		)
		return exitFatal
	}

	if streamSummary.Queued == 0 && previouslyProcessed < targetSnapshot.Total {
		logger.Warn("Стабільний набір цілей не містить валідних URL", "skipped_urls", streamSummary.Skipped)
	}
	if heartbeatFailure {
		runCompletion.Status = auditRunStatusFailed
		logger.Error(
			"Запуск завершується через помилку lifecycle (heartbeat або persistence)",
			"error",
			context.Cause(workCtx),
			"unprocessed_targets",
			unprocessedTargets,
			"saved_results",
			summary.Saved,
		)
		return exitFatal
	}
	if shutdownRequested {
		runCompletion.Status = auditRunStatusCanceled
		// Сторінки, до яких не дійшла черга, не є збоями: їх можна продовжити.
		runCompletion.FailedURLs -= missingResults
		logger.Warn(
			"Запуск аудиту скасовано до завершення стабільного набору цілей",
			"shutdown_requested",
			shutdownRequested,
			"unprocessed_targets",
			unprocessedTargets,
			"skipped_urls",
			streamSummary.Skipped,
			"failed_results",
			summary.Failed,
			"missing_results",
			missingResults,
			"saved_results",
			summary.Saved,
		)
		return exitCanceled
	}
	if summary.PersistenceFailures > 0 || missingResults > 0 {
		runCompletion.Status = auditRunStatusFailed
		logger.Error(
			"Запуск не може бути завершений через втрату результатів у persistence pipeline",
			"persistence_failures",
			summary.PersistenceFailures,
			"missing_results",
			missingResults,
			"saved_results",
			summary.Saved,
		)
		return exitFatal
	}
	if unprocessedTargets > 0 {
		runCompletion.FailedURLs += int(unprocessedTargets)
		runCompletion.Status = auditRunStatusFailed
		logger.Error(
			"Стабільний набір цілей оброблено не повністю",
			"unprocessed_targets",
			unprocessedTargets,
			"skipped_urls",
			streamSummary.Skipped,
			"failed_results",
			summary.Failed,
			"missing_results",
			missingResults,
			"saved_results",
			summary.Saved,
		)
		return exitFatal
	}
	refreshAuditStatistics(workCtx, dbPool, cfg, auditCrawlTables)
	if site != nil {
		graphCtx, cancelGraph := context.WithTimeout(workCtx, siteGraphBudget(cfg, runCompletion.TotalURLs))
		err := finalizeSiteGraph(graphCtx, dbPool, cfg)
		cancelGraph()
		if err != nil {
			logger.Error("Не вдалося завершити граф сайту", "error", sanitizeError(err))
			if signalCtx.Err() != nil {
				runCompletion.Status = auditRunStatusCanceled
				return exitCanceled
			}
			return exitFatal
		}
	}
	// Сторінки вже перевірено, тому подальші уточнення не змінюють підсумок аудиту.
	if err := measureCalmResponses(workCtx, dbPool, cfg, pageHTTPClient); err != nil && workCtx.Err() == nil {
		logger.Warn("Не вдалося повторно виміряти найповільніші сторінки", "error", sanitizeError(err))
	}
	if site != nil {
		prober := &siteProber{pool: dbPool, cfg: cfg, site: site, client: pageHTTPClient, robotsClient: robotsHTTPClient, cache: robotsCache}
		if err := runSiteProbes(workCtx, prober); err != nil && workCtx.Err() == nil {
			logger.Warn("Не вдалося виконати додаткові перевірки сайту", "error", sanitizeError(err))
		}
	}
	if resourceChecks != nil {
		hostPolicies.allowStaticPace(resourceChecks.checker.origin, staticFileInterval)
		if err := resourceChecks.finish(workCtx, site.ResourcesLimited); err != nil && workCtx.Err() == nil {
			logger.Warn("Не вдалося перевірити картинки, файли та зовнішні посилання", "error", sanitizeError(err))
		}
		refreshAuditStatistics(workCtx, dbPool, cfg, "audit_resources")
	}
	if targetSnapshot.Failed > 0 || streamSummary.Skipped > 0 || summary.Failed > 0 {
		runCompletion.Status = auditRunStatusCompletedWithErrors
		logger.Warn(
			"Аудит завершено з помилками окремих URL",
			"skipped_urls",
			streamSummary.Skipped,
			"failed_results",
			summary.Failed,
			"missing_results",
			missingResults,
			"saved_results",
			summary.Saved,
		)
		return exitSuccess
	}

	runCompletion.Status = auditRunStatusCompleted
	logger.Info(
		"Роботу парсера завершено",
		"queued_urls",
		streamSummary.Queued,
		"saved_results",
		summary.Saved,
	)
	return exitSuccess
}

func closeResultsAfterProducers(
	workers *sync.WaitGroup,
	streamFinished <-chan struct{},
	results chan Result,
) {
	workers.Wait()
	<-streamFinished
	close(results)
}

func guardGracefulShutdown(
	lifecycleCtx context.Context,
	processingDone <-chan struct{},
	timeout time.Duration,
	cancelOperations context.CancelFunc,
) <-chan struct{} {
	guardDone := make(chan struct{})
	go func() {
		defer close(guardDone)

		select {
		case <-processingDone:
			return
		case <-lifecycleCtx.Done():
			slog.Warn(
				"Lifecycle запуску зупиняє планування нових URL",
				"shutdown_timeout",
				timeout.String(),
			)
		}

		timer := time.NewTimer(timeout)
		defer timer.Stop()

		select {
		case <-processingDone:
			slog.Info("Поточні задачі та збереження результатів завершено в межах shutdown timeout")
		case <-timer.C:
			slog.Error("Вичерпано shutdown timeout, активні операції примусово скасовуються")
			cancelOperations()
		}
	}()

	return guardDone
}
