package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type resultPersistenceHooks struct {
	// prepare доповнює дані сторінки до запису, saved отримує результат після нього.
	prepare   func(*SEOData)
	before    func(context.Context, pgx.Tx) error
	after     func(context.Context, pgx.Tx, Result) error
	saved     func(context.Context, Result)
	onFailure func(error)
	// finish викликається один раз, коли всі результати вже записано.
	finish func(context.Context)
}

// Клас 22 — некоректні значення: транзакцію відкочено, повтор із тими самими даними не допоможе.
func isRejectedDataError(err error) bool {
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && strings.HasPrefix(pgError.Code, "22")
}

func saveResults(ctx context.Context, dbPool *pgxpool.Pool, results <-chan Result, cfg Config, hooks ...resultPersistenceHooks) ResultSummary {
	var hook resultPersistenceHooks
	if len(hooks) > 0 {
		hook = hooks[0]
	}
	query := `
		INSERT INTO audit_results (
			run_id, target_id, safe_url, target_fingerprint, fingerprint_key_id, status_code, scan_status, error_code, error_message,
			is_redirect, redirect_url, title, title_status, description, description_status,
			h1, h1_count, h2_to_h6_status, og_title, og_description, og_image, twitter_card,
			internal_links_count, external_links_count, links_count, canonical_url, is_self_canonical,
			meta_robots, x_robots_tag, robots_allowed, robots_outcome, has_json_ld, has_viewport,
			total_images, images_missing_alt, word_count, duration_ms,
			safe_url_truncated, safe_url_original_length,
			redirect_url_truncated, redirect_url_original_length,
			title_truncated, title_original_length,
			h1_truncated, h1_original_length,
			og_title_truncated, og_title_original_length,
			og_image_truncated, og_image_original_length,
			twitter_card_truncated, twitter_card_original_length,
			canonical_url_truncated, canonical_url_original_length,
			meta_robots_truncated, meta_robots_original_length,
			x_robots_tag_truncated, x_robots_tag_original_length,
			title_char_count, title_width_px, description_char_count, description_width_px,
			description_mobile_status, serp_width_model, serp_width_approximate,
			html_raw_bytes, html_size_complete, googlebot_2mb_status, geo_signals, rendering, international, content_signature, structured_data, http_response_status, reused_from_run_id, url_signals, checks
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41, $42, $43, $44, $45, $46, $47, $48, $49, $50, $51, $52, $53, $54, $55, $56, $57, $58, $59, $60, $61, $62, $63, $64, $65, $66, $67, $68, $69, $70, $71, $72, $73, NULLIF($74,'')::UUID, $75, $76)
		ON CONFLICT (run_id, target_id) DO UPDATE SET
			url_signals = EXCLUDED.url_signals,
			checks = EXCLUDED.checks,
			safe_url = EXCLUDED.safe_url,
			target_fingerprint = EXCLUDED.target_fingerprint,
			fingerprint_key_id = EXCLUDED.fingerprint_key_id,
			status_code = EXCLUDED.status_code,
			scan_status = EXCLUDED.scan_status,
			error_code = EXCLUDED.error_code,
			error_message = EXCLUDED.error_message,
			is_redirect = EXCLUDED.is_redirect,
			redirect_url = EXCLUDED.redirect_url,
			title = EXCLUDED.title,
			title_status = EXCLUDED.title_status,
			description = EXCLUDED.description,
			description_status = EXCLUDED.description_status,
			title_char_count = EXCLUDED.title_char_count,
			title_width_px = EXCLUDED.title_width_px,
			description_char_count = EXCLUDED.description_char_count,
			description_width_px = EXCLUDED.description_width_px,
			description_mobile_status = EXCLUDED.description_mobile_status,
			serp_width_model = EXCLUDED.serp_width_model,
			serp_width_approximate = EXCLUDED.serp_width_approximate,
			html_raw_bytes = EXCLUDED.html_raw_bytes,
			html_size_complete = EXCLUDED.html_size_complete,
			googlebot_2mb_status = EXCLUDED.googlebot_2mb_status,
			geo_signals = EXCLUDED.geo_signals,
			rendering = EXCLUDED.rendering,
			international = EXCLUDED.international,
			content_signature = EXCLUDED.content_signature,
			structured_data = EXCLUDED.structured_data,
			http_response_status = EXCLUDED.http_response_status,
			reused_from_run_id = EXCLUDED.reused_from_run_id,
			h1 = EXCLUDED.h1,
			h1_count = EXCLUDED.h1_count,
			h2_to_h6_status = EXCLUDED.h2_to_h6_status,
			og_title = EXCLUDED.og_title,
			og_description = EXCLUDED.og_description,
			og_image = EXCLUDED.og_image,
			twitter_card = EXCLUDED.twitter_card,
			internal_links_count = EXCLUDED.internal_links_count,
			external_links_count = EXCLUDED.external_links_count,
			links_count = EXCLUDED.links_count,
			canonical_url = EXCLUDED.canonical_url,
			is_self_canonical = EXCLUDED.is_self_canonical,
			meta_robots = EXCLUDED.meta_robots,
			x_robots_tag = EXCLUDED.x_robots_tag,
			robots_allowed = EXCLUDED.robots_allowed,
			robots_outcome = EXCLUDED.robots_outcome,
			has_json_ld = EXCLUDED.has_json_ld,
			has_viewport = EXCLUDED.has_viewport,
			total_images = EXCLUDED.total_images,
			images_missing_alt = EXCLUDED.images_missing_alt,
			word_count = EXCLUDED.word_count,
			duration_ms = EXCLUDED.duration_ms,
			safe_url_truncated = EXCLUDED.safe_url_truncated,
			safe_url_original_length = EXCLUDED.safe_url_original_length,
			redirect_url_truncated = EXCLUDED.redirect_url_truncated,
			redirect_url_original_length = EXCLUDED.redirect_url_original_length,
			title_truncated = EXCLUDED.title_truncated,
			title_original_length = EXCLUDED.title_original_length,
			h1_truncated = EXCLUDED.h1_truncated,
			h1_original_length = EXCLUDED.h1_original_length,
			og_title_truncated = EXCLUDED.og_title_truncated,
			og_title_original_length = EXCLUDED.og_title_original_length,
			og_image_truncated = EXCLUDED.og_image_truncated,
			og_image_original_length = EXCLUDED.og_image_original_length,
			twitter_card_truncated = EXCLUDED.twitter_card_truncated,
			twitter_card_original_length = EXCLUDED.twitter_card_original_length,
			canonical_url_truncated = EXCLUDED.canonical_url_truncated,
			canonical_url_original_length = EXCLUDED.canonical_url_original_length,
			meta_robots_truncated = EXCLUDED.meta_robots_truncated,
			meta_robots_original_length = EXCLUDED.meta_robots_original_length,
			x_robots_tag_truncated = EXCLUDED.x_robots_tag_truncated,
			x_robots_tag_original_length = EXCLUDED.x_robots_tag_original_length,
			created_at = CURRENT_TIMESTAMP;`

	summary := ResultSummary{}
	for res := range results {
		summary.Received++
		d := res.Data
		d.URLSignals = secureURLSignals(d, cfg)
		canonical := d.CanonicalURL
		if d.CanonicalURLTruncated {
			canonical = ""
		}
		if !(cfg.ConditionalRequests && d.HTTPResponseStatus != nil && *d.HTTPResponseStatus == 304 && d.ReusedFromRunID != "") {
			d.International = secureInternationalEvidence(d.International, canonical, res.Target, cfg)
		}
		target := res.Target
		if target.TargetID == 0 {
			slog.Error("Результат SEO-аудиту не має зв'язку зі snapshot target", "url", redactURL(d.URL))
			summary.Failed++
			summary.PersistenceFailures++
			continue
		}
		if target.SafeURL == "" || len(target.Fingerprint) == 0 {
			target = newAuditTarget(targetURLRecord{ID: target.TargetID, URL: d.URL}, d.URL, cfg.TargetFingerprintKey)
		}
		resultFailed := res.Error != nil || d.ScanStatus == scanStatusFailed
		if resultFailed {
			if d.ScanStatus == "" {
				d.ScanStatus = scanStatusFailed
			}
			if d.ErrorCode == "" {
				d.ErrorCode = errorCodeInternal
			}
			if d.ErrorMessage == "" && res.Error != nil {
				d.ErrorMessage = sanitizeError(res.Error)
			}
			d = sanitizeSEODataForStorage(d)
			if res.Error != nil {
				slog.Error(
					"Задача завершилася помилкою",
					"target_id",
					target.TargetID,
					"url",
					target.SafeURL,
					"error_code",
					d.ErrorCode,
					"error",
					d.ErrorMessage,
				)
			}
			summary.Failed++
		}
		if d.ScanStatus == "" {
			d.ScanStatus = scanStatusCompleted
		}
		if d.RobotsOutcome == "" {
			d.RobotsOutcome = robotsOutcomeNotChecked
		}
		if hook.prepare != nil && !resultFailed {
			hook.prepare(&d)
		}
		d.URL = target.SafeURL
		d = sanitizeSEODataForStorage(d)
		fingerprintKeyID := cfg.TargetFingerprintKeyID
		if fingerprintKeyID == "" {
			fingerprintKeyID = DefaultTargetFingerprintKeyID
		}

		persist := func(d SEOData, resultFailed bool, res Result) error {
			dbWriteCtx, writeCancel := context.WithTimeout(ctx, cfg.DBWriteTimeout)
			defer writeCancel()
			return retryDBMutation(
				dbWriteCtx,
				"save_audit_result",
				retryPolicy{maxRetries: cfg.DBMaxRetries, baseDelay: cfg.RetryBaseDelay, maxDelay: cfg.RetryMaxDelay},
				func() error {
					tx, err := dbPool.Begin(dbWriteCtx)
					if err != nil {
						return err
					}
					defer func() {
						_ = tx.Rollback(dbWriteCtx)
					}()
					// Не чекаємо диска на кожній сторінці: після збою втрачаються лише
					// останні частки секунди, і resume перевірить ці сторінки знову.
					if _, err := tx.Exec(dbWriteCtx, `SET LOCAL synchronous_commit TO OFF`); err != nil {
						return err
					}
					if hook.before != nil {
						if err := hook.before(dbWriteCtx, tx); err != nil {
							return err
						}
					}

					if _, err := tx.Exec(
						dbWriteCtx,
						query,
						cfg.RunID,
						target.TargetID,
						d.URL,
						target.Fingerprint,
						fingerprintKeyID,
						d.StatusCode,
						d.ScanStatus,
						d.ErrorCode,
						d.ErrorMessage,
						d.IsRedirect,
						d.RedirectURL,
						d.Title,
						d.TitleStatus,
						d.Description,
						d.DescriptionStatus,
						d.H1,
						d.H1Count,
						d.H2ToH6Status,
						d.OGTitle,
						d.OGDescription,
						d.OGImage,
						d.TwitterCard,
						d.InternalLinksCount,
						d.ExternalLinksCount,
						d.LinksCount,
						d.CanonicalURL,
						d.IsSelfCanonical,
						d.MetaRobots,
						d.XRobotsTag,
						d.RobotsAllowed,
						d.RobotsOutcome,
						d.HasJsonLd,
						d.HasViewport,
						d.TotalImages,
						d.ImagesMissingAlt,
						d.WordCount,
						d.Duration.Milliseconds(),
						d.SafeURLTruncated,
						d.SafeURLOriginalLength,
						d.RedirectURLTruncated,
						d.RedirectURLOriginalLength,
						d.TitleTruncated,
						d.TitleOriginalLength,
						d.H1Truncated,
						d.H1OriginalLength,
						d.OGTitleTruncated,
						d.OGTitleOriginalLength,
						d.OGImageTruncated,
						d.OGImageOriginalLength,
						d.TwitterCardTruncated,
						d.TwitterCardOriginalLength,
						d.CanonicalURLTruncated,
						d.CanonicalURLOriginalLength,
						d.MetaRobotsTruncated,
						d.MetaRobotsOriginalLength,
						d.XRobotsTagTruncated,
						d.XRobotsTagOriginalLength,
						d.TitleCharCount,
						d.TitleWidthPX,
						d.DescriptionCharCount,
						d.DescriptionWidthPX,
						d.DescriptionMobileStatus,
						d.SERPWidthModel,
						d.SERPWidthApproximate,
						d.HTMLRawBytes,
						d.HTMLSizeComplete,
						d.Googlebot2MBStatus,
						d.GEO,
						d.Rendering.JSON(),
						d.International,
						d.ContentSignature,
						d.StructuredData,
						d.HTTPResponseStatus,
						d.ReusedFromRunID,
						d.URLSignals,
						d.Checks,
					); err != nil {
						return err
					}
					if cfg.ConditionalRequests {
						if err := storeHTTPSnapshot(dbWriteCtx, tx, cfg, target.TargetID, d); err != nil {
							return err
						}
					}
					if err := markAuditRunTargetFinished(
						dbWriteCtx,
						tx,
						cfg.RunID,
						target.TargetID,
						effectiveWorkerInstanceID(cfg),
						effectiveOwnerGeneration(cfg),
						finalAuditTargetStatus(d, resultFailed),
						d.ErrorMessage,
					); err != nil {
						return err
					}
					if hook.after != nil {
						if err := hook.after(dbWriteCtx, tx, res); err != nil {
							return err
						}
					}
					return tx.Commit(dbWriteCtx)
				},
			)
		}
		err := persist(d, resultFailed, res)
		if err != nil && !resultFailed && isRejectedDataError(err) {
			// Дані однієї сторінки не мають зривати весь аудит: зберігаємо
			// контрольовану помилку без вмісту, який відхилила PostgreSQL.
			slog.Warn("PostgreSQL відхилив дані сторінки; зберігається лише помилка", "target_id", target.TargetID, "url", d.URL, "error", sanitizeError(err))
			rejected := failedScanResult(SEOData{
				URL: d.URL, StatusCode: d.StatusCode, HTTPResponseStatus: d.HTTPResponseStatus,
				RobotsAllowed: d.RobotsAllowed, RobotsOutcome: d.RobotsOutcome, Duration: d.Duration,
			}, errorCodeStorageRejected, fmt.Errorf("page data was rejected by storage: %s", sanitizeError(err)))
			rejected.Target = target
			if err = persist(sanitizeSEODataForStorage(rejected.Data), true, rejected); err == nil {
				d, resultFailed = rejected.Data, true
				summary.Failed++
			}
		}

		if err != nil {
			slog.Error("Не вдалося зберегти результат SEO-аудиту", "target_id", target.TargetID, "url", d.URL, "error", sanitizeError(err))
			if hook.onFailure != nil {
				hook.onFailure(err)
			}
			summary.PersistenceFailures++
			if !resultFailed {
				summary.Failed++
			}
			continue
		}

		summary.Saved++
		if !resultFailed {
			summary.Successful++
			if hook.saved != nil {
				hook.saved(ctx, res)
			}
		}
		slog.Debug("Результат SEO-аудиту збережено", "target_id", target.TargetID, "url", d.URL)
	}
	if hook.finish != nil {
		hook.finish(ctx)
	}

	return summary
}
