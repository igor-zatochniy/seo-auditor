package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxSiteResources       = 20000
	maxResourceLookups     = 200000
	resourceFlushPages     = 200
	resourceFlushRecords   = 2000
	resourceSamplePages    = 200 // карта сайту показує сторінки, де стоїть файл
	externalFlushEvery     = 2 * time.Second
	resourcesStateDisabled = "disabled"
	resourcesStatePending  = "pending"
	resourcesStateDone     = "done"
	resourcesStatePartial  = "partial"
)

type siteResource struct {
	fingerprint []byte
	kind        string
	internal    bool
	url         string
	anchor      string
	// added і samples — сторінки, які ще не записано в базу.
	added   int
	samples []int64
	sampled int
	queued  bool
}

// resourceCollector збирає картинки, файли та зовнішні посилання з кожної
// сторінки. Один ресурс шаблону є на сотнях сторінок, тому рахунок ведеться в
// пам'яті, а в базу йдуть пачки. Працює лише в циклі запису результатів.
type resourceCollector struct {
	pool *pgxpool.Pool
	cfg  Config
	site *siteCrawl
	// known містить і nil: звичайні сторінки не треба розбирати на кожній сторінці.
	known map[string]*siteResource
	dirty []*siteResource
	// fresh — нові зовнішні посилання: їх записують частіше, щоб перевірка
	// почалася ще під час обходу.
	fresh   []*siteResource
	freshAt time.Time
	stage   *resourceStage
	pages   int
	total   int
	limited bool
}

func newResourceCollector(pool *pgxpool.Pool, cfg Config, site *siteCrawl, stage *resourceStage) *resourceCollector {
	return &resourceCollector{pool: pool, cfg: cfg, site: site, stage: stage, known: map[string]*siteResource{}}
}

func (c *resourceCollector) saved(ctx context.Context, res Result) {
	if !ownTextApplies(res.Data) {
		return
	}
	seen := map[*siteResource]bool{}
	add := func(raw, kind, anchor string) {
		key := kind + " " + raw
		resource, cached := c.known[key]
		if !cached {
			resource = c.resolve(raw, kind, anchor)
			if len(c.known) < maxResourceLookups {
				c.known[key] = resource
			}
		}
		if resource == nil || seen[resource] {
			return
		}
		seen[resource] = true
		if resource.added == 0 {
			c.dirty = append(c.dirty, resource)
		}
		resource.added++
		if resource.sampled < resourceSamplePages {
			resource.sampled++
			resource.samples = append(resource.samples, res.Target.TargetID)
		}
	}
	for _, resource := range res.Data.Resources {
		add(resource.URL, resource.Kind, "")
	}
	links, _ := siteDiscoveryLinks(res.Data, c.site.DiscoverRendered, c.cfg.AllowPrivateTargets)
	for _, link := range links {
		add(link.URL, "", link.Anchor)
	}
	c.pages++
	if c.pages%resourceFlushPages == 0 || len(c.dirty) >= resourceFlushRecords {
		c.flush(ctx)
	} else if len(c.fresh) > 0 && time.Since(c.freshAt) >= externalFlushEvery {
		c.write(ctx, c.fresh)
		c.dirty = slices.DeleteFunc(c.dirty, func(r *siteResource) bool { return r.added == 0 })
	}
}

// resolve визначає вид ресурсу. Порожній kind означає звичайне посилання:
// внутрішні сторінки вже перевіряє обхід, тому беремо лише файли та чужі сайти.
func (c *resourceCollector) resolve(raw, kind, anchor string) *siteResource {
	normalized, origin, err := normalizeSiteURL(raw, c.cfg.AllowPrivateTargets)
	if err != nil || isEdgeServiceURL(normalized) {
		return nil
	}
	internal := origin == c.site.Origin
	if kind == "" {
		kind = seo.ResourceExternal
		if internal {
			if !inventoryURL(c.cfg, normalized, 0, 0).Shape.ResourceHint || excludedURL(normalized, c.site.Exclude) {
				return nil
			}
			kind = seo.ResourceFile
		}
	}
	if existing := c.known[normalized]; existing != nil {
		return existing
	}
	if c.total >= maxSiteResources {
		c.limited = true
		return nil
	}
	c.total++
	anchor, _, _ = limitStorageString(redactText(anchor), 256)
	resource := &siteResource{fingerprint: fingerprintURL(c.cfg.TargetFingerprintKey, normalized), kind: kind, internal: internal, url: normalized, anchor: anchor}
	c.known[normalized] = resource
	if !internal {
		c.fresh = append(c.fresh, resource)
	}
	return resource
}

func (c *resourceCollector) flush(ctx context.Context) {
	batch := c.dirty
	c.dirty = nil
	c.write(ctx, batch)
}

func (c *resourceCollector) write(ctx context.Context, batch []*siteResource) {
	c.fresh, c.freshAt = nil, time.Now()
	for len(batch) > 0 {
		part := batch[:min(len(batch), 500)]
		batch = batch[len(part):]
		pending, err := c.store(ctx, part)
		if err != nil {
			// Перевірка ресурсів доповнює аудит і не має його зривати.
			slog.Warn("Не вдалося зберегти знайдені ресурси", "error", sanitizeError(err))
		}
		c.stage.add(pending)
		for _, resource := range part {
			resource.added, resource.samples = 0, nil
		}
	}
}

// store повертає зовнішні посилання, які ще треба перевірити: після продовження
// аудиту частину з них уже перевірено.
func (c *resourceCollector) store(ctx context.Context, part []*siteResource) ([]resourceTask, error) {
	var fingerprints [][]byte
	var kinds, urls, safeURLs, anchors, samples []string
	var internal []bool
	var pages []int32
	external := map[string]*siteResource{}
	for _, r := range part {
		if !r.internal && !r.queued {
			external[string(r.fingerprint)] = r
		}
		safe, _, _ := limitStorageString(redactURL(r.url), storageURLMaxRunes)
		ids := make([]string, len(r.samples))
		for i, id := range r.samples {
			ids[i] = strconv.FormatInt(id, 10)
		}
		fingerprints, kinds, internal, urls = append(fingerprints, r.fingerprint), append(kinds, r.kind), append(internal, r.internal), append(urls, r.url)
		safeURLs, anchors, pages = append(safeURLs, safe), append(anchors, r.anchor), append(pages, int32(r.added))
		samples = append(samples, "{"+strings.Join(ids, ",")+"}")
	}
	var pending []resourceTask
	c.stage.writes.Lock()
	defer c.stage.writes.Unlock()
	err := withDBMutationRetry(ctx, c.cfg, "save_site_resources", func(qctx context.Context) error {
		pending = pending[:0]
		tx, err := c.pool.Begin(qctx)
		if err != nil {
			return err
		}
		defer rollbackSiteTransaction(tx, c.cfg)
		if err = lockSiteOwner(qctx, tx, c.cfg); err != nil {
			return err
		}
		rows, err := tx.Query(qctx, `WITH saved AS (INSERT INTO audit_resources AS a(run_id,fingerprint,kind,internal,request_url,safe_url,anchor,pages,sample_pages)
			SELECT $1,v.fp,v.kind,v.internal,v.url,v.safe,v.anchor,v.pages,v.samples::BIGINT[]
			FROM unnest($2::BYTEA[],$3::TEXT[],$4::BOOLEAN[],$5::TEXT[],$6::TEXT[],$7::TEXT[],$8::INT[],$9::TEXT[]) v(fp,kind,internal,url,safe,anchor,pages,samples)
			ON CONFLICT(run_id,fingerprint) DO UPDATE SET pages=a.pages+EXCLUDED.pages,sample_pages=(a.sample_pages||EXCLUDED.sample_pages)[1:`+strconv.Itoa(resourceSamplePages)+`],
			 anchor=CASE WHEN a.anchor='' THEN EXCLUDED.anchor ELSE a.anchor END RETURNING fingerprint,state,internal)
			SELECT fingerprint FROM saved WHERE state='pending' AND NOT internal`,
			c.cfg.RunID, fingerprints, kinds, internal, urls, safeURLs, anchors, pages, samples)
		if err != nil {
			return err
		}
		for rows.Next() {
			var fingerprint []byte
			if err = rows.Scan(&fingerprint); err != nil {
				rows.Close()
				return err
			}
			if r := external[string(fingerprint)]; r != nil {
				pending = append(pending, resourceTask{fingerprint: r.fingerprint, kind: r.kind, url: r.url})
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		return tx.Commit(qctx)
	})
	if err != nil {
		return nil, err
	}
	for _, r := range external {
		r.queued = true
	}
	return pending, nil
}

func setResourcesState(ctx context.Context, pool *pgxpool.Pool, cfg Config, state string) error {
	return withDBMutationRetry(ctx, cfg, "set_resources_state", func(qctx context.Context) error {
		tag, err := pool.Exec(qctx, `UPDATE audit_site_crawls s SET resources_state=$2 FROM audit_runs r
			WHERE s.run_id=$1 AND r.id=s.run_id AND r.status='running' AND r.owner_generation=$3`, cfg.RunID, state, effectiveOwnerGeneration(cfg))
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("audit run no longer owns its resources")
		}
		return err
	})
}
