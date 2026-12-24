package main

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"github.com/igor-zatochniy/seo-auditor/internal/seo"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ownTextTracker відділяє власний текст сторінки від меню, підвалу й банерів.
// Перші сторінки показують, який текст спільний для сайту; решта одразу
// рахується за готовим шаблоном. Працює лише в циклі запису результатів.
type ownTextTracker struct {
	pool     *pgxpool.Pool
	cfg      Config
	learner  *duplicates.TemplateLearner
	template duplicates.Template
	pending  []ownTextPage
}

type ownTextPage struct {
	targetID int64
	data     SEOData
}

func newOwnTextTracker(pool *pgxpool.Pool, cfg Config, template []int64) *ownTextTracker {
	t := &ownTextTracker{pool: pool, cfg: cfg, learner: duplicates.NewTemplateLearner()}
	if len(template) > 0 {
		t.template = duplicates.TemplateFromHashes(template)
	}
	return t
}

func ownTextApplies(data SEOData) bool {
	return data.Checks != nil && data.PageText != nil && data.StatusCode != nil && *data.StatusCode == 200 && data.ScanStatus == scanStatusCompleted
}

func (t *ownTextTracker) prepare(data *SEOData) {
	if t.template != nil && ownTextApplies(*data) {
		data.Checks.Own = data.OwnContent(t.template)
	}
}

func (t *ownTextTracker) saved(ctx context.Context, res Result) {
	if t.template != nil || !ownTextApplies(res.Data) {
		return
	}
	t.learner.Add(res.Data.PageText)
	t.pending = append(t.pending, ownTextPage{targetID: res.Target.TargetID, data: res.Data})
	if len(t.pending) >= duplicates.TemplateSample {
		t.apply(ctx)
	}
}

// apply фіксує шаблон і дораховує сторінки, збережені до цього моменту.
func (t *ownTextTracker) apply(ctx context.Context) {
	template := t.learner.Template()
	if t.template != nil || template == nil {
		return
	}
	pending := t.pending
	t.template, t.pending = template, nil
	ids, values := make([]int64, 0, len(pending)), make([]string, 0, len(pending))
	for _, page := range pending {
		own := page.data.OwnContent(template)
		if own == nil {
			continue
		}
		raw, err := json.Marshal(struct {
			Own *seo.OwnContent `json:"own"`
		}{own})
		if err != nil {
			continue
		}
		ids, values = append(ids, page.targetID), append(values, string(raw))
	}
	err := withDBMutationRetry(ctx, t.cfg, "save_own_text", func(qctx context.Context) error {
		tx, err := t.pool.Begin(qctx)
		if err != nil {
			return err
		}
		defer rollbackSiteTransaction(tx, t.cfg)
		if err = lockSiteOwner(qctx, tx, t.cfg); err != nil {
			return err
		}
		if _, err = tx.Exec(qctx, `UPDATE audit_site_crawls SET template_blocks=$2 WHERE run_id=$1`, t.cfg.RunID, template.Hashes()); err != nil {
			return err
		}
		if _, err = tx.Exec(qctx, `UPDATE audit_results r SET checks=COALESCE(r.checks,'{}'::JSONB)||v.own::JSONB
			FROM unnest($2::BIGINT[],$3::TEXT[]) v(id,own) WHERE r.run_id=$1 AND r.target_id=v.id`, t.cfg.RunID, ids, values); err != nil {
			return err
		}
		return tx.Commit(qctx)
	})
	if err != nil {
		// Без цих даних звіт лише не покаже малий власний текст перших сторінок.
		slog.Warn("Не вдалося зберегти власний текст сторінок", "error", sanitizeError(err))
	}
}
