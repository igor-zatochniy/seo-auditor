package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const siteThrottledWarning = "Сервер стабільно обмежує запити (HTTP 429/503). Обхід зупинено без хибних помилок сторінок."

const siteOfflineWarning = "Зв'язок із сайтом зник і не відновився. Обхід зупинено без хибних помилок сторінок."

// sameSiteOrigin дозволяє автоматичний перехід лише між http/https та www/без
// www того самого host. Інші піддомени, порти й домени потребують рішення людини.
func sameSiteOrigin(from, to *url.URL) bool {
	normalized := func(u *url.URL) (string, string, bool) {
		authority, err := crawler.NormalizeAuthority(u)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" {
			return "", "", false
		}
		host, port := authority, ""
		if u.Port() != "" && strings.HasSuffix(authority, ":"+u.Port()) {
			host, port = strings.TrimSuffix(authority, ":"+u.Port()), u.Port()
		}
		return strings.TrimPrefix(host, "www."), port, true
	}
	fromHost, fromPort, ok := normalized(from)
	if !ok {
		return false
	}
	toHost, toPort, ok := normalized(to)
	return ok && fromHost == toHost && fromPort == toPort
}

// ownAddress повертає основну адресу для посилання на іншу версію того самого
// сайту: http замість https, з www або без нього. Сторінка від цього не стає чужою.
func (s *siteCrawl) ownAddress(address, origin string) (string, bool) {
	if origin == s.Origin {
		return address, true
	}
	link, linkErr := url.Parse(address)
	main, mainErr := url.Parse(s.Origin)
	if linkErr != nil || mainErr != nil || !sameSiteOrigin(link, main) {
		return address, false
	}
	link.Scheme, link.Host = main.Scheme, main.Host
	return link.String(), true
}

// resolveSiteRoot проходить редиректи стартового URL до початку обходу. Кожен
// крок використовує звичайні SSRF, robots.txt та per-host обмеження.
func resolveSiteRoot(ctx context.Context, cfg Config, root string, client, robotsClient *http.Client, cache *robotsPolicyCache, prefetch *pagePrefetch) (string, error) {
	resolved, origin, err := normalizeSiteURL(root, cfg.AllowPrivateTargets)
	if err != nil {
		return "", err
	}
	current := resolved
	for range MaxRobotsRedirects {
		next, err := siteRedirectLocation(ctx, cfg, current, client, robotsClient, cache, prefetch)
		if err != nil {
			return resolved, err
		}
		if next == "" {
			return resolved, nil
		}
		target, nextOrigin, err := normalizeSiteURL(next, cfg.AllowPrivateTargets)
		if err != nil {
			return resolved, nil
		}
		from, _ := url.Parse(current)
		to, _ := url.Parse(target)
		if !sameSiteOrigin(from, to) {
			return resolved, nil
		}
		// Редирект усередині origin залишаємо обходу: він належить до звіту.
		if nextOrigin != origin {
			resolved, origin = target, nextOrigin
		}
		current = target
	}
	return resolved, nil
}

func siteRedirectLocation(ctx context.Context, cfg Config, address string, client, robotsClient *http.Client, cache *robotsPolicyCache, prefetch *pagePrefetch) (string, error) {
	allowed, err := cache.isAllowedByRobots(ctx, robotsClient, address, cfg.RobotsTotalTimeout)
	if err != nil || !allowed {
		return "", err
	}
	requestCtx, cancel := withRequestBudget(ctx, cfg.HTTPTotalTimeout)
	defer cancel()
	requestCtx, observation := observeHTTP(requestCtx)
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", UserAgentStr)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	redirect := resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != ""
	var body []byte
	if !redirect {
		// Зайвий байт зберігає для parser ознаку перевищення ліміту.
		if body, err = io.ReadAll(io.LimitReader(resp.Body, cfg.MaxHTMLBodyBytes+1)); err != nil {
			return "", err
		}
	}
	if resp.StatusCode != http.StatusTooManyRequests {
		prefetch.store(address, prefetchedPage{status: resp.StatusCode, header: resp.Header.Clone(), body: body, elapsed: observation(resp.StatusCode).ResponseMS})
	}
	if !redirect {
		return "", nil
	}
	location, err := resp.Location()
	if err != nil {
		return "", nil
	}
	location.Fragment, location.RawFragment = "", ""
	return location.String(), nil
}

// followSiteRoot переносить ще не розпочатий обхід на кінцевий origin.
// root_safe_url зберігає введену адресу, перший node — фактичний старт.
func followSiteRoot(ctx context.Context, pool *pgxpool.Pool, cfg Config, site *siteCrawl, client, robotsClient *http.Client, cache *robotsPolicyCache, prefetch *pagePrefetch) error {
	if err := clearSiteThrottled(ctx, pool, cfg); err != nil {
		return err
	}
	var root string
	err := withDBReadRetry(ctx, cfg, "read_site_root", func(qctx context.Context) error {
		return pool.QueryRow(qctx, `SELECT request_url FROM audit_run_targets WHERE run_id=$1 AND target_id=1 AND status='pending'
			AND NOT EXISTS(SELECT 1 FROM audit_run_targets t WHERE t.run_id=$1 AND t.target_id<>1)`, cfg.RunID).Scan(&root)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	final, err := resolveSiteRoot(ctx, cfg, root, client, robotsClient, cache, prefetch)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// Недоступний старт збереже звичайний worker разом із причиною.
		slog.Warn("Не вдалося перевірити редирект стартового URL", "url", redactURL(root), "error", sanitizeError(err))
	}
	if final == "" || final == root {
		return nil
	}
	_, origin, err := normalizeSiteURL(final, cfg.AllowPrivateTargets)
	if err != nil || origin == site.Origin {
		return err
	}
	oldFingerprint, fingerprint := fingerprintURL(cfg.TargetFingerprintKey, root), fingerprintURL(cfg.TargetFingerprintKey, final)
	err = withDBMutationRetry(ctx, cfg, "follow_site_root", func(qctx context.Context) error {
		tx, err := pool.Begin(qctx)
		if err != nil {
			return err
		}
		defer rollbackSiteTransaction(tx, cfg)
		if err = lockSiteOwner(qctx, tx, cfg); err != nil {
			return err
		}
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`UPDATE audit_site_crawls SET origin=$2 WHERE run_id=$1`, []any{cfg.RunID, origin}},
			{`UPDATE audit_run_targets SET request_url=$2 WHERE run_id=$1 AND target_id=1 AND status='pending'`, []any{cfg.RunID, final}},
			{`UPDATE audit_site_nodes SET url_fingerprint=$2,safe_url=$3 WHERE run_id=$1 AND target_id=1`, []any{cfg.RunID, fingerprint, redactURL(final)}},
		} {
			tag, err := tx.Exec(qctx, statement.sql, statement.args...)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("site root changed while following its redirect")
			}
		}
		// Реєстр URL описує фактичний обхід, без адреси, яку вже замінено.
		tag, err := tx.Exec(qctx, `DELETE FROM audit_crawl_inventory WHERE run_id=$1 AND fingerprint=$2`, cfg.RunID, oldFingerprint)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(qctx, `UPDATE audit_crawl_inventory_state SET url_count=GREATEST(url_count-$2,0) WHERE run_id=$1`, cfg.RunID, tag.RowsAffected()); err != nil {
			return err
		}
		if err = storeInventory(qctx, tx, cfg.RunID, []inventoryRecord{inventoryURL(cfg, final, 0, 0)}); err != nil {
			return err
		}
		return tx.Commit(qctx)
	})
	if err != nil {
		return err
	}
	site.Origin = origin
	slog.Info("Стартовий URL перенаправляє в межах сайту; обхід продовжено з кінцевої адреси", "from", redactURL(root), "to", redactURL(final))
	return nil
}

// siteNotice пояснює на головній сторінці звіту, чому обхід почався не з
// введеної адреси або завершився раніше очікуваного.
type siteNotice struct {
	Kind string `json:"kind"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	HTTP *int   `json:"http,omitempty"`
}

const (
	siteNoticeFollowed  = "redirect_followed"
	siteNoticeExternal  = "redirect_external"
	siteNoticeThrottled = "rate_limited"
	siteNoticeOffline   = "unreachable"
)

func loadSiteNotice(ctx context.Context, q reportQuerier, id string) (*siteNotice, error) {
	var requested, actual, external, warning, status string
	var code *int
	err := q.QueryRow(ctx, `SELECT s.root_safe_url,n.safe_url,s.discovery_warning,ar.status,r.status_code,
		COALESCE((SELECT e.safe_url FROM audit_site_edges e WHERE e.run_id=s.run_id AND e.from_target_id=1 AND e.kind='redirect' AND NOT e.is_internal ORDER BY e.ordinal LIMIT 1),'')
		FROM audit_site_crawls s JOIN audit_runs ar ON ar.id=s.run_id
		JOIN audit_site_nodes n ON n.run_id=s.run_id AND n.target_id=1
		LEFT JOIN audit_results r ON r.run_id=s.run_id AND r.target_id=1 WHERE s.run_id=$1`, id).Scan(&requested, &actual, &warning, &status, &code, &external)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch {
	case warning == siteThrottledWarning && status == auditRunStatusFailed:
		return &siteNotice{Kind: siteNoticeThrottled}, nil
	case warning == siteOfflineWarning && status == auditRunStatusFailed:
		return &siteNotice{Kind: siteNoticeOffline}, nil
	case external != "":
		return &siteNotice{Kind: siteNoticeExternal, From: redactURL(actual), To: redactURL(external), HTTP: code}, nil
	case requested != actual:
		return &siteNotice{Kind: siteNoticeFollowed, From: redactURL(requested), To: redactURL(actual)}, nil
	}
	return nil, nil
}

// siteStopWarning пояснює, чому обхід зупинився достроково.
func siteStopWarning(cause error) string {
	switch {
	case errors.Is(cause, errHostThrottled):
		return siteThrottledWarning
	case errors.Is(cause, errHostUnreachable):
		return siteOfflineWarning
	}
	return ""
}

func markSiteStopped(ctx context.Context, pool *pgxpool.Pool, cfg Config, warning string) error {
	return withDBMutationRetry(ctx, cfg, "mark_site_throttled", func(qctx context.Context) error {
		_, err := pool.Exec(qctx, `UPDATE audit_site_crawls s SET discovery_warning=$2 WHERE run_id=$1
			AND EXISTS(SELECT 1 FROM audit_runs r WHERE r.id=s.run_id AND r.status='running' AND r.worker_instance_id=$3 AND r.owner_generation=$4)`,
			cfg.RunID, warning, effectiveWorkerInstanceID(cfg), effectiveOwnerGeneration(cfg))
		return err
	})
}

// Причина зупинки стосується лише попередньої спроби, не відновленого обходу.
func clearSiteThrottled(ctx context.Context, pool *pgxpool.Pool, cfg Config) error {
	return withDBMutationRetry(ctx, cfg, "clear_site_throttled", func(qctx context.Context) error {
		_, err := pool.Exec(qctx, `UPDATE audit_site_crawls SET discovery_warning='' WHERE run_id=$1 AND discovery_warning IN ($2,$3)`, cfg.RunID, siteThrottledWarning, siteOfflineWarning)
		return err
	})
}

// continueFromRedirect створює новий обхід з адреси, на яку перенаправляє старт.
func (s *webServer) continueFromRedirect(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	var body struct{}
	if !decodeWebJSON(w, r, 1024, &body) {
		return
	}
	notice, err := loadSiteNotice(r.Context(), s.pool, id)
	if err != nil {
		webDBError(w, err)
		return
	}
	if notice == nil || notice.Kind != siteNoticeExternal {
		writeWebError(w, 409, "no_external_redirect", "Стартовий URL не перенаправляє на інший сайт")
		return
	}
	target, err := url.Parse(notice.To)
	if err != nil {
		writeWebError(w, 409, "invalid_redirect", "Кінцева адреса некоректна")
		return
	}
	// Значення параметрів замасковано у сховищі, тому їх не можна відтворити.
	target.RawQuery, target.Fragment = "", ""
	var options siteCrawlOptions
	var render bool
	if err = s.pool.QueryRow(r.Context(), `SELECT s.max_pages,s.max_depth,s.use_sitemaps,s.discover_rendered_links,s.exclude_patterns,s.skip_variants,s.check_resources,r.render_javascript
		FROM audit_site_crawls s JOIN audit_runs r ON r.id=s.run_id WHERE s.run_id=$1`, id).
		Scan(&options.MaxPages, &options.MaxDepth, &options.UseSitemaps, &options.DiscoverRendered, &options.Exclude, &options.SkipVariants, &options.CheckResources, &render); err != nil {
		webDBError(w, err)
		return
	}
	options.RootURL = target.String()
	if err = validateSiteOptions(&options, s.cfg.AllowPrivateTargets); err != nil {
		writeWebError(w, 400, "invalid_site", err.Error())
		return
	}
	cfg := s.cfg
	cfg.RenderJavaScript = render
	if err = validateRendering(cfg); err != nil {
		writeWebError(w, 400, "rendering_unavailable", err.Error())
		return
	}
	runID, err := s.manager.startWithRendering(r.Context(), nil, "", render, options)
	if err != nil {
		handleStartError(w, err)
		return
	}
	writeWebJSON(w, 202, map[string]string{"id": runID})
}
