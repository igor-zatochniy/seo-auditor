package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	auditRunStatusRunning             = "running"
	auditRunStatusCompleted           = "completed"
	auditRunStatusCompletedWithErrors = "completed_with_errors"
	auditRunStatusFailed              = "failed"
	auditRunStatusCanceled            = "canceled"
	auditRunStatusAbandoned           = "abandoned"

	auditTargetStatusPending   = "pending"
	auditTargetStatusRunning   = "running"
	auditTargetStatusCompleted = "completed"
	auditTargetStatusFailed    = "failed"
	auditTargetStatusCanceled  = "canceled"
	auditTargetStatusAbandoned = "abandoned"

	maxStaleRecoveryTargetBatchSize = 500
	maxStaleRecoveryDeadlineRetries = 2
)

type auditRunCompletion struct {
	Status         string
	TotalURLs      int64
	SuccessfulURLs int
	FailedURLs     int
}

// Після цього строку вихідні адреси зупиненого аудиту стираються, а
// відновити його вже не можна.
const canceledRunResumePeriod = 30 * 24 * time.Hour

func canceledRunResumableSQL(run string) string {
	return `(` + run + `.status='canceled' AND EXISTS(SELECT 1 FROM audit_run_targets ct
	 WHERE ct.run_id=` + run + `.id AND ct.status='canceled' AND ct.request_url<>''))`
}

func createAuditRun(ctx context.Context, dbPool *pgxpool.Pool, cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("audit run configuration is required")
	}

	var ownerGeneration int64
	var savedRendering bool
	readCtx, stopRead := context.WithTimeout(ctx, effectiveDBFetchTimeout(*cfg))
	readErr := dbPool.QueryRow(readCtx, "SELECT render_javascript FROM audit_runs WHERE id=$1", cfg.RunID).Scan(&savedRendering)
	stopRead()
	if readErr == nil {
		cfg.RenderJavaScript = savedRendering
	} else if !errors.Is(readErr, pgx.ErrNoRows) {
		return readErr
	}
	if err := validateRendering(*cfg); err != nil {
		return err
	}
	err := withDBMutationRetry(ctx, *cfg, "acquire_audit_run", func(queryCtx context.Context) error {
		scanErr := dbPool.QueryRow(
			queryCtx,
			`INSERT INTO audit_runs (
			     id, started_at, heartbeat_at, worker_instance_id, owner_generation, status, render_javascript
			 ) VALUES ($1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, $2, 1, $3, $6)
			 ON CONFLICT (id) DO UPDATE
			 SET finished_at = NULL,
			     heartbeat_at = CURRENT_TIMESTAMP,
			     worker_instance_id = EXCLUDED.worker_instance_id,
			     owner_generation = audit_runs.owner_generation + 1,
			     status = EXCLUDED.status
			 WHERE (audit_runs.status IN ($4, $5) OR `+canceledRunResumableSQL("audit_runs")+`)
			   AND NOT EXISTS(SELECT 1 FROM audit_schedule_runs sr WHERE sr.run_id=audit_runs.id)
			 RETURNING owner_generation`,
			cfg.RunID,
			effectiveWorkerInstanceID(*cfg),
			auditRunStatusRunning,
			auditRunStatusAbandoned,
			auditRunStatusFailed,
			cfg.RenderJavaScript,
		).Scan(&ownerGeneration)
		if scanErr == pgx.ErrNoRows {
			return fmt.Errorf("audit run %s already exists and is not resumable", cfg.RunID)
		}
		return scanErr
	})
	if err != nil {
		return fmt.Errorf("acquire audit run %s: %w", cfg.RunID, err)
	}
	cfg.OwnerGeneration = ownerGeneration

	if err := resetResumableAuditRunTargets(ctx, dbPool, *cfg); err != nil {
		return fmt.Errorf("reset audit run %s targets after acquisition: %w", cfg.RunID, err)
	}
	return nil
}

func resetResumableAuditRunTargets(ctx context.Context, dbPool *pgxpool.Pool, cfg Config) error {
	return drainIncompleteTargetBatches(
		ctx,
		cfg,
		"reset resumable audit targets",
		func() (int64, error) {
			var reset int64
			err := withDBMutationRetry(ctx, cfg, "reset_resumable_audit_target_batch", func(queryCtx context.Context) error {
				commandTag, err := dbPool.Exec(
					queryCtx,
					`WITH target_batch AS (
				     SELECT target.target_id
				     FROM audit_run_targets AS target
				     WHERE target.run_id = $1
				       AND (
				           target.status = $3
				           OR (
				               target.status = $4
				               AND target.request_url <> ''
				               AND target.request_url_cleared_at IS NULL
				           )
				       )
				     ORDER BY target.target_id
				     LIMIT $2
				     FOR UPDATE SKIP LOCKED
				 )
				 UPDATE audit_run_targets AS target
				 SET status = $5,
				     claimed_by = NULL,
				     claim_generation = NULL,
				     claimed_at = NULL,
				     started_at = NULL,
				     lease_until = NULL,
				     finished_at = NULL,
				     last_error = ''
				 FROM target_batch
				 WHERE target.run_id = $1
				   AND target.target_id = target_batch.target_id
				   AND EXISTS (
				       SELECT 1
				       FROM audit_runs AS run
				       WHERE run.id = $1
				         AND run.status = $6
				         AND run.worker_instance_id = $7
				         AND run.owner_generation = $8
				   )`,
					cfg.RunID,
					effectiveURLBatchSize(cfg),
					auditTargetStatusAbandoned,
					auditTargetStatusCanceled,
					auditTargetStatusPending,
					auditRunStatusRunning,
					effectiveWorkerInstanceID(cfg),
					effectiveOwnerGeneration(cfg),
				)
				if err != nil {
					return err
				}
				reset = commandTag.RowsAffected()
				return nil
			})
			if err != nil {
				return 0, err
			}
			return reset, nil
		},
		func() (bool, error) {
			return resumableAuditRunTargetsExist(ctx, dbPool, cfg)
		},
	)
}

func resumableAuditRunTargetsExist(ctx context.Context, dbPool *pgxpool.Pool, cfg Config) (bool, error) {
	var runStatus string
	var workerInstanceID string
	var ownerGeneration int64
	var exists bool
	err := withDBReadRetry(ctx, cfg, "check_resumable_audit_targets", func(queryCtx context.Context) error {
		return dbPool.QueryRow(
			queryCtx,
			`SELECT run.status,
			        run.worker_instance_id,
			        run.owner_generation,
			        EXISTS (
			            SELECT 1
			            FROM audit_run_targets AS target
			            WHERE target.run_id = run.id
			              AND (
			                  target.status = $2
			                  OR (
			                      target.status = $3
			                      AND target.request_url <> ''
			                      AND target.request_url_cleared_at IS NULL
			                  )
			              )
			        )
			 FROM audit_runs AS run
			 WHERE run.id = $1`,
			cfg.RunID,
			auditTargetStatusAbandoned,
			auditTargetStatusCanceled,
		).Scan(&runStatus, &workerInstanceID, &ownerGeneration, &exists)
	})
	if err != nil {
		return false, err
	}
	if runStatus != auditRunStatusRunning ||
		workerInstanceID != effectiveWorkerInstanceID(cfg) ||
		ownerGeneration != effectiveOwnerGeneration(cfg) {
		return false, fmt.Errorf("audit run %s ownership was lost while resetting resumable targets", cfg.RunID)
	}
	return exists, nil
}

//lint:ignore U1000 Integration tests exercise the full terminal-state and URL-cleanup composition.
func completeAuditRun(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	runID string,
	completion auditRunCompletion,
	cfg Config,
) error {
	if err := persistAuditRunTerminalState(ctx, dbPool, runID, completion, cfg); err != nil {
		return err
	}
	if _, err := clearAuditRunTargetURLs(ctx, dbPool, runID, cfg); err != nil {
		return fmt.Errorf("clear retained URLs for audit run %s: %w", runID, err)
	}
	return nil
}

func persistAuditRunTerminalState(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	runID string,
	completion auditRunCompletion,
	cfg Config,
) error {
	if err := validateAuditRunCompletion(completion); err != nil {
		return err
	}

	if err := markIncompleteTargetsForRunCompletion(ctx, dbPool, runID, completion.Status, cfg); err != nil {
		return fmt.Errorf("prepare audit run %s completion: %w", runID, err)
	}
	if err := finalizeAuditRun(ctx, dbPool, runID, completion, cfg); err != nil {
		return fmt.Errorf("complete audit run %s: %w", runID, err)
	}
	return nil
}

func finalizeAuditRun(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	runID string,
	completion auditRunCompletion,
	cfg Config,
) error {
	blockingTargetStatuses := targetStatusesBlockingRunCompletion(completion.Status)
	return withDBMutationRetry(ctx, cfg, "complete_audit_run", func(queryCtx context.Context) error {
		commandTag, err := dbPool.Exec(
			queryCtx,
			`UPDATE audit_runs
			 SET finished_at = CURRENT_TIMESTAMP,
			     heartbeat_at = CURRENT_TIMESTAMP,
			     status = $2,
			     total_urls = $3,
			     successful_urls = $4,
			     failed_urls = $5
			 WHERE id = $1
			   AND status IN ($6, $2)
			   AND worker_instance_id = $7
			   AND owner_generation = $9
			   AND NOT EXISTS (
			       SELECT 1
			       FROM audit_run_targets AS target
			       WHERE target.run_id = audit_runs.id
			         AND target.status = ANY($8::TEXT[])
			   )`,
			runID,
			completion.Status,
			completion.TotalURLs,
			completion.SuccessfulURLs,
			completion.FailedURLs,
			auditRunStatusRunning,
			effectiveWorkerInstanceID(cfg),
			blockingTargetStatuses,
			effectiveOwnerGeneration(cfg),
		)
		if err != nil {
			return err
		}
		if commandTag.RowsAffected() != 1 {
			return fmt.Errorf("audit run %s does not exist, has a conflicting terminal status, or retains blocking target states", runID)
		}
		return nil
	})
}

func clearAuditRunTargetURLs(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	runID string,
	cfg Config,
) (int64, error) {
	if err := withDBMutationRetry(ctx, cfg, "clear_resource_urls", func(queryCtx context.Context) error {
		_, err := dbPool.Exec(queryCtx, `UPDATE audit_resources x SET request_url='' FROM audit_runs run WHERE x.run_id=$1 AND run.id=x.run_id
			AND run.status IN ('completed','completed_with_errors') AND x.request_url<>''`, runID)
		return err
	}); err != nil {
		return 0, err
	}
	var totalCleared int64
	for {
		var cleared int64
		err := withDBMutationRetry(ctx, cfg, "clear_audit_run_target_url_batch", func(queryCtx context.Context) error {
			commandTag, err := dbPool.Exec(
				queryCtx,
				`WITH target_batch AS (
				     SELECT target.target_id
				     FROM audit_run_targets AS target
				     JOIN audit_runs AS run ON run.id = target.run_id
				     WHERE target.run_id = $1
				       AND run.status IN ($3, $4, $5, $6)
				       AND target.request_url <> ''
				       -- Незавершені адреси зупиненого аудиту потрібні для відновлення.
				       AND target.status IN ($7, $8)
				     ORDER BY target.target_id
				     LIMIT $2
				     FOR UPDATE OF target SKIP LOCKED
				 )
				 UPDATE audit_run_targets AS target
				 SET request_url = '',
				     request_url_cleared_at = CURRENT_TIMESTAMP
				 FROM target_batch
				 WHERE target.run_id = $1
				   AND target.target_id = target_batch.target_id`,
				runID,
				effectiveURLBatchSize(cfg),
				auditRunStatusCompleted,
				auditRunStatusCompletedWithErrors,
				auditRunStatusFailed,
				auditRunStatusCanceled,
				auditTargetStatusCompleted,
				auditTargetStatusFailed,
			)
			if err != nil {
				return err
			}
			cleared = commandTag.RowsAffected()
			return nil
		})
		if err != nil {
			return totalCleared, err
		}
		totalCleared += cleared
		if cleared == 0 {
			return totalCleared, nil
		}
	}
}

func clearRetainedTerminalAuditRunTargetURLs(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	cfg Config,
) (int64, error) {
	// Черга однотипних адрес потрібна лише аудиту, який ще можна продовжити.
	if err := withDBMutationRetry(ctx, cfg, "clear_retained_variant_urls", func(queryCtx context.Context) error {
		_, err := dbPool.Exec(queryCtx, `DELETE FROM audit_site_variants v USING audit_runs run WHERE run.id=v.run_id
			AND (run.status IN ('completed','completed_with_errors') OR run.status='canceled' AND run.finished_at<CURRENT_TIMESTAMP-$1::INTERVAL)`, canceledRunResumePeriod.String())
		if err != nil {
			return err
		}
		_, err = dbPool.Exec(queryCtx, `UPDATE audit_resources x SET request_url='' FROM audit_runs run WHERE run.id=x.run_id AND x.request_url<>''
			AND (run.status IN ('completed','completed_with_errors') OR run.status='canceled' AND run.finished_at<CURRENT_TIMESTAMP-$1::INTERVAL)`, canceledRunResumePeriod.String())
		return err
	}); err != nil {
		return 0, err
	}
	var totalCleared int64
	for {
		var cleared int64
		err := withDBMutationRetry(ctx, cfg, "clear_retained_terminal_target_url_batch", func(queryCtx context.Context) error {
			commandTag, err := dbPool.Exec(
				queryCtx,
				`WITH target_batch AS (
				     SELECT target.run_id, target.target_id
				     FROM audit_run_targets AS target
				     JOIN audit_runs AS run ON run.id = target.run_id
				     WHERE run.status IN ($2, $3, $4, $5)
				       AND target.request_url <> ''
				       AND (target.status IN ($6, $7) OR target.status = $8 AND run.finished_at < CURRENT_TIMESTAMP - $9::INTERVAL)
				     ORDER BY target.run_id, target.target_id
				     LIMIT $1
				     FOR UPDATE OF target SKIP LOCKED
				 )
				 UPDATE audit_run_targets AS target
				 SET request_url = '',
				     request_url_cleared_at = CURRENT_TIMESTAMP
				 FROM target_batch
				 WHERE target.run_id = target_batch.run_id
				   AND target.target_id = target_batch.target_id`,
				effectiveURLBatchSize(cfg),
				auditRunStatusCompleted,
				auditRunStatusCompletedWithErrors,
				auditRunStatusFailed,
				auditRunStatusCanceled,
				auditTargetStatusCompleted,
				auditTargetStatusFailed,
				auditTargetStatusCanceled,
				canceledRunResumePeriod.String(),
			)
			if err != nil {
				return err
			}
			cleared = commandTag.RowsAffected()
			return nil
		})
		if err != nil {
			return totalCleared, err
		}
		totalCleared += cleared
		if cleared == 0 {
			return totalCleared, nil
		}
	}
}

func abandonStaleAuditRuns(ctx context.Context, dbPool *pgxpool.Pool, cfg Config) (int64, error) {
	staleThresholdMicros := effectiveStaleRunThreshold(cfg).Microseconds()
	var totalAbandonedRuns int64
	var contentionSince time.Time

	for {
		var abandonedRuns int64
		err := withDBMutationRetry(ctx, cfg, "abandon_stale_audit_run_batch", func(queryCtx context.Context) error {
			commandTag, err := dbPool.Exec(
				queryCtx,
				`WITH stale_run_batch AS (
				     SELECT id
				     FROM audit_runs
				     WHERE status = $3
				       AND heartbeat_at < CURRENT_TIMESTAMP - ($1 * INTERVAL '1 microsecond')
				     ORDER BY heartbeat_at, id
				     LIMIT $4
				     FOR UPDATE SKIP LOCKED
				 )
				 UPDATE audit_runs AS run
				 SET status = $2,
				     finished_at = CURRENT_TIMESTAMP
				 FROM stale_run_batch
				 WHERE run.id = stale_run_batch.id
				   AND run.status = $3
				   AND run.heartbeat_at < CURRENT_TIMESTAMP - ($1 * INTERVAL '1 microsecond')`,
				staleThresholdMicros,
				auditRunStatusAbandoned,
				auditRunStatusRunning,
				effectiveURLBatchSize(cfg),
			)
			if err != nil {
				return err
			}
			abandonedRuns = commandTag.RowsAffected()
			return nil
		})
		if err != nil {
			return totalAbandonedRuns, fmt.Errorf("abandon stale audit run batch: %w", err)
		}
		totalAbandonedRuns += abandonedRuns
		if abandonedRuns > 0 {
			contentionSince = time.Time{}
			continue
		}

		remaining, err := staleAuditRunsExist(ctx, dbPool, cfg)
		if err != nil {
			return totalAbandonedRuns, fmt.Errorf("check stale audit runs: %w", err)
		}
		if !remaining {
			break
		}
		if err := waitForStaleRecoveryContention(ctx, cfg, &contentionSince); err != nil {
			return totalAbandonedRuns, err
		}
	}

	if err := abandonIncompleteTargetsForRecoveredRuns(ctx, dbPool, cfg); err != nil {
		return totalAbandonedRuns, fmt.Errorf("abandon stale audit run targets: %w", err)
	}
	return totalAbandonedRuns, nil
}

func staleAuditRunsExist(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	cfg Config,
) (bool, error) {
	staleThresholdMicros := effectiveStaleRunThreshold(cfg).Microseconds()
	var exists bool
	err := withDBReadRetry(ctx, cfg, "check_stale_audit_runs", func(queryCtx context.Context) error {
		return dbPool.QueryRow(
			queryCtx,
			`SELECT EXISTS (
			     SELECT 1
			     FROM audit_runs
			     WHERE status = $2
			       AND heartbeat_at < CURRENT_TIMESTAMP - ($1 * INTERVAL '1 microsecond')
			 )`,
			staleThresholdMicros,
			auditRunStatusRunning,
		).Scan(&exists)
	})
	return exists, err
}

func abandonIncompleteTargetsForRecoveredRuns(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	cfg Config,
) error {
	var totalAbandonedTargets int64
	var cursorRunID string
	for {
		runID, found, err := nextStaleRecoveryRunID(ctx, dbPool, cfg, cursorRunID)
		if err != nil {
			return fmt.Errorf("select recovery run after %d recovered targets: %w", totalAbandonedTargets, err)
		}
		if !found {
			return nil
		}

		recoveredTargets, err := abandonIncompleteTargetsForRecoveredRun(ctx, dbPool, cfg, runID)
		totalAbandonedTargets += recoveredTargets
		if err != nil {
			return fmt.Errorf(
				"recover abandoned run %s after %d recovered targets: %w",
				runID,
				totalAbandonedTargets,
				err,
			)
		}
		cursorRunID = runID
	}
}

func nextStaleRecoveryRunID(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	cfg Config,
	cursorRunID string,
) (string, bool, error) {
	const queryPrefix = `SELECT target.run_id::TEXT
	     FROM audit_run_targets AS target
	     JOIN audit_runs AS run ON run.id = target.run_id
	     WHERE run.status = $1
	       AND target.status IN ('pending', 'running')`
	const queryAfterCursor = `
	       AND target.run_id > $2::UUID`
	const querySuffix = `
	     ORDER BY target.run_id
	     LIMIT 1`

	var runID string
	var found bool
	err := withDBReadRetry(ctx, cfg, "select_stale_recovery_run", func(queryCtx context.Context) error {
		query := queryPrefix + querySuffix
		arguments := []any{auditRunStatusAbandoned}
		if cursorRunID != "" {
			query = queryPrefix + queryAfterCursor + querySuffix
			arguments = append(arguments, cursorRunID)
		}
		scanErr := dbPool.QueryRow(queryCtx, query, arguments...).Scan(&runID)
		if scanErr == pgx.ErrNoRows {
			return nil
		}
		if scanErr != nil {
			return scanErr
		}
		found = true
		return nil
	})
	return runID, found, err
}

func abandonIncompleteTargetsForRecoveredRun(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	cfg Config,
	runID string,
) (int64, error) {
	highTargetID, found, err := staleRecoveryTargetHighWatermark(ctx, dbPool, cfg, runID)
	if err != nil || !found {
		return 0, err
	}

	const batchQueryPrefix = `WITH target_batch AS MATERIALIZED (
	     SELECT ctid, target_id
	     FROM audit_run_targets
	     WHERE run_id = $1
	       AND status IN ('pending', 'running')
	       AND target_id <= $6`
	const batchQueryAfterCursor = `
	       AND target_id > $7`
	const batchQuerySuffix = `
	     ORDER BY target_id
	     LIMIT $2
	     FOR UPDATE SKIP LOCKED
	 )
	 UPDATE audit_run_targets AS target
	 SET status = $3,
	     finished_at = COALESCE(target.finished_at, CURRENT_TIMESTAMP),
	     lease_until = NULL,
	     last_error = $4
	 FROM target_batch
	 WHERE target.ctid = target_batch.ctid
	   AND EXISTS (
	       SELECT 1
	       FROM audit_runs
	       WHERE id = $1
	         AND status = $5
	   )
	 RETURNING target.target_id`

	batchSize := effectiveStaleRecoveryTargetBatchSize(cfg)
	var totalAbandonedTargets int64
	var cursorTargetID int64
	hasCursor := false
	for {
		var abandonedTargets int64
		var batchLastTargetID int64
		err := withStaleRecoveryBatchMutationRetry(ctx, cfg, "abandon_stale_audit_target_batch", func(queryCtx context.Context) error {
			abandonedTargets = 0
			batchLastTargetID = 0

			query := batchQueryPrefix + batchQuerySuffix
			arguments := []any{
				runID,
				batchSize,
				auditTargetStatusAbandoned,
				"Audit run heartbeat expired before a clean shutdown.",
				auditRunStatusAbandoned,
				highTargetID,
			}
			if hasCursor {
				query = batchQueryPrefix + batchQueryAfterCursor + batchQuerySuffix
				arguments = append(arguments, cursorTargetID)
			}

			rows, err := dbPool.Query(queryCtx, query, arguments...)
			if err != nil {
				return err
			}
			defer rows.Close()

			for rows.Next() {
				var targetID int64
				if err := rows.Scan(&targetID); err != nil {
					return err
				}
				abandonedTargets++
				if abandonedTargets == 1 || targetID > batchLastTargetID {
					batchLastTargetID = targetID
				}
			}
			return rows.Err()
		})
		if err != nil {
			return totalAbandonedTargets, fmt.Errorf("after %d targets: %w", totalAbandonedTargets, err)
		}
		totalAbandonedTargets += abandonedTargets
		if abandonedTargets == 0 {
			return totalAbandonedTargets, nil
		}

		cursorTargetID = batchLastTargetID
		hasCursor = true
		if abandonedTargets < int64(batchSize) || cursorTargetID >= highTargetID {
			return totalAbandonedTargets, nil
		}
	}
}

func withStaleRecoveryBatchMutationRetry(
	ctx context.Context,
	cfg Config,
	operation string,
	fn func(context.Context) error,
) error {
	policy := retryPolicy{
		maxRetries: cfg.DBMaxRetries,
		baseDelay:  cfg.RetryBaseDelay,
		maxDelay:   cfg.RetryMaxDelay,
	}
	timeout := effectiveStaleRecoveryBatchTimeout(cfg)

	for timeoutAttempt := 0; ; timeoutAttempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		operationCtx, cancel := context.WithTimeout(ctx, timeout)
		err := retryDBMutation(operationCtx, operation, policy, func() error {
			return fn(operationCtx)
		})
		deadlineExpired := errors.Is(operationCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		if err == nil {
			return nil
		}
		if !deadlineExpired || timeoutAttempt >= maxStaleRecoveryDeadlineRetries {
			if deadlineExpired {
				return fmt.Errorf(
					"%s exceeded %s for %d consecutive attempts: %w",
					operation,
					timeout,
					timeoutAttempt+1,
					err,
				)
			}
			return err
		}

		delay := retryDelay(policy, timeoutAttempt)
		slog.Warn(
			"Повторюється ідемпотентний batch відновлення stale run після локального timeout",
			"operation", operation,
			"attempt", timeoutAttempt+1,
			"timeout", timeout.String(),
			"delay", delay.String(),
		)
		if err := waitForRetry(ctx, delay); err != nil {
			return err
		}
	}
}

func staleRecoveryTargetHighWatermark(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	cfg Config,
	runID string,
) (int64, bool, error) {
	var targetID int64
	var found bool
	err := withDBReadRetry(ctx, cfg, "read_stale_recovery_target_high_watermark", func(queryCtx context.Context) error {
		scanErr := dbPool.QueryRow(
			queryCtx,
			`SELECT target_id
			 FROM audit_run_targets
			 WHERE run_id = $1
			   AND status IN ('pending', 'running')
			 ORDER BY target_id DESC
			 LIMIT 1`,
			runID,
		).Scan(&targetID)
		if scanErr == pgx.ErrNoRows {
			return nil
		}
		if scanErr != nil {
			return scanErr
		}
		found = true
		return nil
	})
	return targetID, found, err
}

func waitForStaleRecoveryContention(ctx context.Context, cfg Config, contentionSince *time.Time) error {
	now := time.Now()
	if contentionSince.IsZero() {
		*contentionSince = now
	}
	contentionBudget := effectiveDBWriteTimeout(cfg)
	elapsed := now.Sub(*contentionSince)
	if elapsed >= contentionBudget {
		return fmt.Errorf("stale recovery made no progress for %s due to database lock contention", contentionBudget)
	}

	delay := cfg.RetryBaseDelay
	if delay <= 0 {
		delay = 10 * time.Millisecond
	}
	if delay > 100*time.Millisecond {
		delay = 100 * time.Millisecond
	}
	if remaining := contentionBudget - elapsed; delay > remaining {
		delay = remaining
	}
	return waitForRetry(ctx, delay)
}

func startAuditRunHeartbeat(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	cfg Config,
	onFailure func(error),
) <-chan struct{} {
	update := func() error {
		heartbeatCtx, cancel := context.WithTimeout(ctx, effectiveDBWriteTimeout(cfg))
		defer cancel()
		return updateAuditRunHeartbeat(heartbeatCtx, dbPool, cfg)
	}
	return startHeartbeatMonitor(
		ctx,
		effectiveAuditRunHeartbeat(cfg),
		effectiveHeartbeatFailureThreshold(cfg),
		update,
		onFailure,
	)
}

func startHeartbeatMonitor(
	ctx context.Context,
	interval time.Duration,
	failureThreshold int,
	update func() error,
	onFailure func(error),
) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		consecutiveFailures := 0

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := update()
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					consecutiveFailures++
					slog.Warn(
						"Не вдалося оновити heartbeat запуску аудиту",
						"consecutive_failures", consecutiveFailures,
						"failure_threshold", failureThreshold,
						"error", err,
					)
					if consecutiveFailures >= failureThreshold {
						fatalErr := fmt.Errorf(
							"audit run heartbeat failed %d consecutive times: %w",
							consecutiveFailures,
							err,
						)
						if onFailure != nil {
							onFailure(fatalErr)
						}
						return
					}
					continue
				}
				consecutiveFailures = 0
			}
		}
	}()
	return done
}

func updateAuditRunHeartbeat(ctx context.Context, dbPool *pgxpool.Pool, cfg Config) error {
	err := retryDBOperation(
		ctx,
		"update_audit_run_heartbeat",
		retryPolicy{maxRetries: cfg.DBMaxRetries, baseDelay: cfg.RetryBaseDelay, maxDelay: cfg.RetryMaxDelay},
		func() error {
			tx, err := dbPool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				return err
			}
			defer func() {
				_ = tx.Rollback(ctx)
			}()

			commandTag, err := tx.Exec(
				ctx,
				`UPDATE audit_runs
				 SET heartbeat_at = CURRENT_TIMESTAMP
				 WHERE id = $1
				   AND status = $3
				   AND worker_instance_id = $2
				   AND owner_generation = $4`,
				cfg.RunID,
				effectiveWorkerInstanceID(cfg),
				auditRunStatusRunning,
				effectiveOwnerGeneration(cfg),
			)
			if err != nil {
				return err
			}
			if commandTag.RowsAffected() != 1 {
				return fmt.Errorf("running audit run %s does not exist", cfg.RunID)
			}

			if _, err := tx.Exec(
				ctx,
				`UPDATE audit_run_targets
				 SET lease_until = CURRENT_TIMESTAMP + ($3 * INTERVAL '1 millisecond')
				 WHERE run_id = $1
				   AND status = $4
				   AND claimed_by = $2
				   AND claim_generation = $5`,
				cfg.RunID,
				effectiveWorkerInstanceID(cfg),
				effectiveTargetLeaseDuration(cfg).Milliseconds(),
				auditTargetStatusRunning,
				effectiveOwnerGeneration(cfg),
			); err != nil {
				return err
			}

			return tx.Commit(ctx)
		},
	)
	if err != nil {
		return fmt.Errorf("update audit run heartbeat %s: %w", cfg.RunID, err)
	}
	return nil
}

func markAuditRunTargetStarted(ctx context.Context, dbPool *pgxpool.Pool, target AuditTarget, cfg Config) error {
	if dbPool == nil {
		return nil
	}
	dbWriteCtx, cancel := context.WithTimeout(ctx, effectiveDBWriteTimeout(cfg))
	defer cancel()

	err := retryDBMutation(
		dbWriteCtx,
		"mark_audit_run_target_started",
		retryPolicy{maxRetries: cfg.DBMaxRetries, baseDelay: cfg.RetryBaseDelay, maxDelay: cfg.RetryMaxDelay},
		func() error {
			commandTag, err := dbPool.Exec(
				dbWriteCtx,
				`UPDATE audit_run_targets
				 SET attempts = attempts + 1,
				     started_at = CURRENT_TIMESTAMP,
				     claimed_at = COALESCE(claimed_at, CURRENT_TIMESTAMP),
				     lease_until = CURRENT_TIMESTAMP + ($5 * INTERVAL '1 millisecond'),
				     finished_at = NULL,
				     last_error = ''
				 WHERE run_id = $1
				   AND target_id = $2
				   AND status = $3
				   AND claimed_by = $4
				   AND claim_generation = $7
				   AND EXISTS (
				       SELECT 1
				       FROM audit_runs
				       WHERE id = $1
				         AND status = $6
				         AND worker_instance_id = $4
				         AND owner_generation = $7
				   )`,
				cfg.RunID,
				target.TargetID,
				auditTargetStatusRunning,
				effectiveWorkerInstanceID(cfg),
				effectiveTargetLeaseDuration(cfg).Milliseconds(),
				auditRunStatusRunning,
				effectiveOwnerGeneration(cfg),
			)
			if err != nil {
				return err
			}
			if commandTag.RowsAffected() != 1 {
				return fmt.Errorf("target %d cannot be marked running for audit run %s", target.TargetID, cfg.RunID)
			}
			return nil
		},
	)
	if err != nil {
		return fmt.Errorf("mark audit target %d started: %w", target.TargetID, err)
	}
	return nil
}

func markAuditRunTargetFinished(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	targetID int64,
	workerInstanceID string,
	ownerGeneration int64,
	status string,
	lastError string,
) error {
	commandTag, err := tx.Exec(
		ctx,
		`UPDATE audit_run_targets
		 SET status = $3,
		     finished_at = CURRENT_TIMESTAMP,
		     lease_until = NULL,
		     last_error = $4
		 WHERE run_id = $1
		   AND target_id = $2
		   AND status = $5
		   AND claimed_by = $6
		   AND claim_generation = $8
		   AND EXISTS (
		       SELECT 1
		       FROM audit_runs
		       WHERE id = $1
		         AND status = $7
		         AND worker_instance_id = $6
		         AND owner_generation = $8
		   )`,
		runID,
		targetID,
		status,
		lastError,
		auditTargetStatusRunning,
		workerInstanceID,
		auditRunStatusRunning,
		ownerGeneration,
	)
	if err != nil {
		return err
	}
	if commandTag.RowsAffected() != 1 {
		return fmt.Errorf("target %d does not exist for audit run %s", targetID, runID)
	}
	return nil
}

func markIncompleteTargetsForRunCompletion(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	runID string,
	runStatus string,
	cfg Config,
) error {
	switch runStatus {
	case auditRunStatusCanceled:
		return drainIncompleteTargetBatches(
			ctx,
			cfg,
			"cancel incomplete audit targets",
			func() (int64, error) {
				var updated int64
				err := withDBMutationRetry(ctx, cfg, "cancel_incomplete_audit_target_batch", func(queryCtx context.Context) error {
					commandTag, err := dbPool.Exec(
						queryCtx,
						`WITH target_batch AS (
					     SELECT target.target_id
					     FROM audit_run_targets AS target
					     WHERE target.run_id = $1
					       AND target.status IN ($3, $4, $5)
					     ORDER BY target.target_id
					     LIMIT $2
					     FOR UPDATE SKIP LOCKED
					 )
					 UPDATE audit_run_targets AS target
					 SET status = $6,
					     finished_at = CURRENT_TIMESTAMP,
					     lease_until = NULL,
					     last_error = CASE WHEN target.last_error = '' THEN $7 ELSE target.last_error END
					 FROM target_batch
					 WHERE target.run_id = $1
					   AND target.target_id = target_batch.target_id
					   AND EXISTS (
					       SELECT 1
					       FROM audit_runs AS run
					       WHERE run.id = $1
					         AND run.status = $8
					         AND run.worker_instance_id = $9
					         AND run.owner_generation = $10
					   )`,
						runID,
						effectiveURLBatchSize(cfg),
						auditTargetStatusPending,
						auditTargetStatusRunning,
						auditTargetStatusAbandoned,
						auditTargetStatusCanceled,
						"Audit run was canceled before all targets finished.",
						auditRunStatusRunning,
						effectiveWorkerInstanceID(cfg),
						effectiveOwnerGeneration(cfg),
					)
					if err != nil {
						return err
					}
					updated = commandTag.RowsAffected()
					return nil
				})
				if err != nil {
					return 0, err
				}
				return updated, nil
			},
			func() (bool, error) {
				return auditRunTargetsWithStatusesExist(
					ctx,
					dbPool,
					runID,
					[]string{auditTargetStatusPending, auditTargetStatusRunning, auditTargetStatusAbandoned},
					cfg,
				)
			},
		)
	case auditRunStatusFailed:
		return drainIncompleteTargetBatches(
			ctx,
			cfg,
			"release incomplete audit targets",
			func() (int64, error) {
				var updated int64
				err := withDBMutationRetry(ctx, cfg, "release_incomplete_audit_target_batch", func(queryCtx context.Context) error {
					commandTag, err := dbPool.Exec(
						queryCtx,
						`WITH target_batch AS (
					     SELECT target.target_id
					     FROM audit_run_targets AS target
					     WHERE target.run_id = $1
					       AND target.status IN ($3, $4)
					     ORDER BY target.target_id
					     LIMIT $2
					     FOR UPDATE SKIP LOCKED
					 )
					 UPDATE audit_run_targets AS target
					 SET status = $5,
					     claimed_by = NULL,
					     claim_generation = NULL,
					     claimed_at = NULL,
					     started_at = NULL,
					     lease_until = NULL,
					     finished_at = NULL,
					     last_error = CASE WHEN target.last_error = '' THEN $6 ELSE target.last_error END
					 FROM target_batch
					 WHERE target.run_id = $1
					   AND target.target_id = target_batch.target_id
					   AND EXISTS (
					       SELECT 1
					       FROM audit_runs AS run
					       WHERE run.id = $1
					         AND run.status = $7
					         AND run.worker_instance_id = $8
					         AND run.owner_generation = $9
					   )`,
						runID,
						effectiveURLBatchSize(cfg),
						auditTargetStatusRunning,
						auditTargetStatusAbandoned,
						auditTargetStatusPending,
						"Audit run failed before all targets finished; target is available for resume.",
						auditRunStatusRunning,
						effectiveWorkerInstanceID(cfg),
						effectiveOwnerGeneration(cfg),
					)
					if err != nil {
						return err
					}
					updated = commandTag.RowsAffected()
					return nil
				})
				if err != nil {
					return 0, err
				}
				return updated, nil
			},
			func() (bool, error) {
				return auditRunTargetsWithStatusesExist(
					ctx,
					dbPool,
					runID,
					[]string{auditTargetStatusRunning, auditTargetStatusAbandoned},
					cfg,
				)
			},
		)
	case auditRunStatusCompleted, auditRunStatusCompletedWithErrors:
		var incompleteTargetExists bool
		if err := withDBReadRetry(ctx, cfg, "check_incomplete_audit_targets", func(queryCtx context.Context) error {
			return dbPool.QueryRow(
				queryCtx,
				`SELECT EXISTS (
				     SELECT 1
				     FROM audit_run_targets
				     WHERE run_id = $1
				       AND status IN ($2, $3, $4, $5)
				 )`,
				runID,
				auditTargetStatusPending,
				auditTargetStatusRunning,
				auditTargetStatusCanceled,
				auditTargetStatusAbandoned,
			).Scan(&incompleteTargetExists)
		}); err != nil {
			return err
		}
		if incompleteTargetExists {
			return fmt.Errorf("audit run %s cannot complete with non-terminal targets", runID)
		}
		return nil
	default:
		return fmt.Errorf("unsupported audit run completion status %q", runStatus)
	}
}

func drainIncompleteTargetBatches(
	ctx context.Context,
	cfg Config,
	operation string,
	updateBatch func() (int64, error),
	remainingTargetsExist func() (bool, error),
) error {
	var contentionSince time.Time
	for {
		updated, err := updateBatch()
		if err != nil {
			return err
		}
		if updated > 0 {
			contentionSince = time.Time{}
			continue
		}

		remaining, err := remainingTargetsExist()
		if err != nil {
			return err
		}
		if !remaining {
			return nil
		}
		if err := waitForRunCompletionContention(ctx, cfg, operation, &contentionSince); err != nil {
			return err
		}
	}
}

func auditRunTargetsWithStatusesExist(
	ctx context.Context,
	dbPool *pgxpool.Pool,
	runID string,
	statuses []string,
	cfg Config,
) (bool, error) {
	var exists bool
	err := withDBReadRetry(ctx, cfg, "check_incomplete_audit_targets_for_completion", func(queryCtx context.Context) error {
		return dbPool.QueryRow(
			queryCtx,
			`SELECT EXISTS (
			     SELECT 1
			     FROM audit_run_targets
			     WHERE run_id = $1
			       AND status = ANY($2::TEXT[])
			 )`,
			runID,
			statuses,
		).Scan(&exists)
	})
	return exists, err
}

func waitForRunCompletionContention(
	ctx context.Context,
	cfg Config,
	operation string,
	contentionSince *time.Time,
) error {
	now := time.Now()
	if contentionSince.IsZero() {
		*contentionSince = now
	}
	contentionBudget := 2 * effectiveDBWriteTimeout(cfg)
	elapsed := now.Sub(*contentionSince)
	if elapsed >= contentionBudget {
		return fmt.Errorf("%s made no progress for %s due to database lock contention", operation, contentionBudget)
	}

	delay := cfg.RetryBaseDelay
	if delay <= 0 {
		delay = 10 * time.Millisecond
	}
	if delay > 100*time.Millisecond {
		delay = 100 * time.Millisecond
	}
	if remaining := contentionBudget - elapsed; delay > remaining {
		delay = remaining
	}
	return waitForRetry(ctx, delay)
}

func targetStatusesBlockingRunCompletion(runStatus string) []string {
	switch runStatus {
	case auditRunStatusCanceled:
		return []string{auditTargetStatusPending, auditTargetStatusRunning, auditTargetStatusAbandoned}
	case auditRunStatusFailed:
		return []string{auditTargetStatusRunning, auditTargetStatusAbandoned}
	case auditRunStatusCompleted, auditRunStatusCompletedWithErrors:
		return []string{
			auditTargetStatusPending,
			auditTargetStatusRunning,
			auditTargetStatusCanceled,
			auditTargetStatusAbandoned,
		}
	default:
		return []string{auditTargetStatusPending, auditTargetStatusRunning, auditTargetStatusAbandoned}
	}
}

func finalAuditTargetStatus(data SEOData, resultFailed bool) string {
	if resultFailed || data.ScanStatus == scanStatusFailed {
		return auditTargetStatusFailed
	}
	return auditTargetStatusCompleted
}

func effectiveWorkerInstanceID(cfg Config) string {
	if cfg.WorkerInstanceID != "" {
		return cfg.WorkerInstanceID
	}
	return "local-worker"
}

func effectiveOwnerGeneration(cfg Config) int64 {
	if cfg.OwnerGeneration > 0 {
		return cfg.OwnerGeneration
	}
	return 1
}

func effectiveAuditRunHeartbeat(cfg Config) time.Duration {
	if cfg.AuditRunHeartbeatInterval > 0 {
		return cfg.AuditRunHeartbeatInterval
	}
	return DefaultAuditRunHeartbeatInterval
}

func effectiveHeartbeatFailureThreshold(cfg Config) int {
	if cfg.HeartbeatFailureThreshold > 0 {
		return cfg.HeartbeatFailureThreshold
	}
	return DefaultHeartbeatFailureThreshold
}

func effectiveStaleRunThreshold(cfg Config) time.Duration {
	if cfg.StaleRunThreshold > 0 {
		return cfg.StaleRunThreshold
	}
	return DefaultStaleRunThreshold
}

func effectiveTargetLeaseDuration(cfg Config) time.Duration {
	if cfg.TargetLeaseDuration > 0 {
		return cfg.TargetLeaseDuration
	}
	return DefaultTargetLeaseDuration
}

func effectiveDBWriteTimeout(cfg Config) time.Duration {
	if cfg.DBWriteTimeout > 0 {
		return cfg.DBWriteTimeout
	}
	return DefaultDBWriteTimeout
}

func effectiveStaleRecoveryBatchTimeout(cfg Config) time.Duration {
	if cfg.StaleRecoveryBatchTimeout > 0 {
		return cfg.StaleRecoveryBatchTimeout
	}
	return DefaultStaleRecoveryBatchTimeout
}

func effectiveStaleRecoveryTargetBatchSize(cfg Config) int {
	batchSize := effectiveURLBatchSize(cfg)
	if batchSize > maxStaleRecoveryTargetBatchSize {
		return maxStaleRecoveryTargetBatchSize
	}
	return batchSize
}

func validateAuditRunCompletion(completion auditRunCompletion) error {
	switch completion.Status {
	case auditRunStatusCompleted, auditRunStatusCompletedWithErrors, auditRunStatusFailed, auditRunStatusCanceled:
	default:
		return fmt.Errorf("unsupported audit run status %q", completion.Status)
	}
	if completion.TotalURLs < 0 || completion.SuccessfulURLs < 0 || completion.FailedURLs < 0 {
		return fmt.Errorf("audit run counters must not be negative")
	}
	if int64(completion.SuccessfulURLs+completion.FailedURLs) > completion.TotalURLs {
		return fmt.Errorf("processed audit run counters exceed total URLs")
	}
	return nil
}
