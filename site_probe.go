package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"github.com/igor-zatochniy/seo-auditor/internal/seo"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	siteProbeRedirects = 5
	siteProbeBudget    = 90 * time.Second
	siteProbeTimeout   = 20 * time.Second
	mobileProbeBudget  = 3 * time.Minute

	probeAnswered    = "answered"
	probeExternal    = "external"    // редирект веде на інший сайт
	probeDenied      = "denied"      // robots.txt, 401/403/429 або захист від ботів
	probeCertificate = "certificate" // сертифікат не діє для цієї адреси
	probeNoDomain    = "no_domain"
	probeUnreachable = "unreachable"
	probeLoop        = "loop"

	probeStateDone    = "done"
	probeStatePartial = "partial"
	probeStateSkipped = "skipped"
)

type probeHop struct {
	URL    string `json:"url"`
	Status int    `json:"status"`
}

// probeResult — відповідь сайту на адресу, якої немає в обході.
type probeResult struct {
	State string
	Hops  []probeHop
	Final string
	Data  *SEOData
}

func (r probeResult) status() int {
	if len(r.Hops) == 0 {
		return 0
	}
	return r.Hops[len(r.Hops)-1].Status
}

type probeFetch func(ctx context.Context, address string) probeResult

// siteAsker не питає сайт про те, що вже відомо з обходу.
type siteAsker struct {
	fetch probeFetch
	known map[string]string // адреса сторінки з кодом 200 → її title
}

func (a siteAsker) page(ctx context.Context, address string) probeResult {
	if title, ok := a.known[address]; ok {
		return knownPage(address, title)
	}
	return a.fetch(ctx, address)
}

func knownPage(address, title string) probeResult {
	return probeResult{State: probeAnswered, Final: address, Hops: []probeHop{{URL: address, Status: http.StatusOK}}, Data: &SEOData{Title: title}}
}

// siteProber ставить сайту кілька додаткових запитів після обходу. Вони
// дотримуються robots.txt, SSRF-захисту й темпу так само, як звичайні сторінки.
type siteProber struct {
	pool                 *pgxpool.Pool
	cfg                  Config
	site                 *siteCrawl
	client, robotsClient *http.Client
	cache                *robotsPolicyCache
	agent                string
	known                map[string]string
	// subdomains дозволяє перейти на окрему мобільну версію, наприклад m.site.ua.
	subdomains bool
}

func (p *siteProber) fetch(ctx context.Context, address string) probeResult {
	ctx, cancel := context.WithTimeout(ctx, siteProbeTimeout)
	defer cancel()
	var result probeResult
	main, err := url.Parse(p.site.Origin)
	if err != nil {
		return probeResult{State: probeUnreachable}
	}
	seen := map[string]bool{}
	for range siteProbeRedirects + 1 {
		current, _, err := normalizeSiteURL(address, p.cfg.AllowPrivateTargets)
		if err != nil {
			result.State = probeUnreachable
			return result
		}
		result.Final = current
		if u, err := url.Parse(current); err != nil || !sameSiteOrigin(u, main) && !(p.subdomains && sameRegisteredDomain(u, main)) {
			result.State = probeExternal
			return result
		}
		if seen[current] {
			result.State = probeLoop
			return result
		}
		seen[current] = true
		if title, ok := p.known[current]; ok && len(result.Hops) > 0 {
			// Редирект привів на сторінку, яку обхід уже відкрив.
			page := knownPage(current, title)
			result.State, result.Data, result.Hops = page.State, page.Data, append(result.Hops, page.Hops...)
			return result
		}
		next, done := p.step(ctx, current, &result)
		if done {
			return result
		}
		address = next
	}
	result.State = probeLoop
	return result
}

// step виконує один запит. Непорожня адреса означає редирект.
func (p *siteProber) step(ctx context.Context, address string, result *probeResult) (string, bool) {
	allowed, err := p.cache.isAllowedByRobots(ctx, p.robotsClient, address, p.cfg.RobotsTotalTimeout)
	if err != nil {
		result.State = probeFailure(err)
		return "", true
	}
	if !allowed {
		result.State = probeDenied
		return "", true
	}
	requestCtx, cancel := withRequestBudget(ctx, p.cfg.HTTPTotalTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, address, nil)
	if err != nil {
		result.State = probeUnreachable
		return "", true
	}
	agent := p.agent
	if agent == "" {
		agent = UserAgentStr
	}
	req.Header.Set("User-Agent", agent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := p.client.Do(req)
	if err != nil {
		result.State = probeFailure(err)
		return "", true
	}
	defer resp.Body.Close()
	result.Hops = append(result.Hops, probeHop{URL: address, Status: resp.StatusCode})
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if location, err := resp.Location(); err == nil {
			return location.String(), false
		}
	}
	result.State = probeAnswered
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusTooManyRequests, botChallenge(resp):
		result.State = probeDenied
	case resp.StatusCode == http.StatusOK && validateHTMLContentType(resp.Header.Get("Content-Type")) == nil:
		data, err := seo.ParsePageWithLinks(resp, address, p.cfg.MaxHTMLBodyBytes, max(p.cfg.MaxHTMLTokenBytes, DefaultMaxHTMLTokenBytes))
		if err != nil {
			slog.Debug("Не вдалося розібрати пробну сторінку", "url", redactURL(address), "error", sanitizeError(err))
			break
		}
		data.XRobotsTag = strings.Join(resp.Header.Values("X-Robots-Tag"), ", ")
		result.Data = &data
	}
	return "", true
}

func probeFailure(err error) string {
	var dns *net.DNSError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return probeNoDomain
	case errors.As(err, &hostname), errors.As(err, &invalid):
		return probeCertificate
	case errors.Is(err, errHostThrottled):
		return probeDenied
	}
	return probeUnreachable
}

func probeNoindex(data *SEOData) bool {
	return data != nil && data.GEO != nil && data.GEO.Search.GoogleIndexing == "blocked"
}

func probeToken() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return "seo-auditor-" + hex.EncodeToString(raw[:])
}

type probePage struct {
	ID      int64
	URL     string
	Title   string
	Inlinks int64
}

// loadProbePages повертає сторінки, які точно мають відкриватися: 200, canonical
// на себе, без noindex. Спершу ті, на які сайт посилається найчастіше.
func loadProbePages(ctx context.Context, pool *pgxpool.Pool, cfg Config) (pages []probePage, template duplicates.Template, err error) {
	err = withDBReadRetry(ctx, cfg, "read_probe_pages", func(qctx context.Context) error {
		pages = nil
		rows, err := pool.Query(qctx, `SELECT r.target_id,t.request_url,r.title,COALESCE(n.internal_inlinks_count,0) FROM audit_results r
			JOIN audit_run_targets t USING(run_id,target_id) JOIN audit_site_nodes n USING(run_id,target_id)
			WHERE r.run_id=$1 AND t.request_url<>'' AND r.scan_status='completed' AND r.status_code=200 AND (COALESCE(r.canonical_url,'')='' OR r.is_self_canonical)
			AND COALESCE(r.geo_signals->'search'->>'google_indexing','')<>'blocked' ORDER BY 4 DESC,1 LIMIT 5000`, cfg.RunID)
		if err != nil {
			return err
		}
		var page probePage
		if _, err = pgx.ForEachRow(rows, []any{&page.ID, &page.URL, &page.Title, &page.Inlinks}, func() error { pages = append(pages, page); return nil }); err != nil {
			return err
		}
		var hashes []int64
		if err = pool.QueryRow(qctx, `SELECT COALESCE(template_blocks,'{}') FROM audit_site_crawls WHERE run_id=$1`, cfg.RunID).Scan(&hashes); err != nil {
			return err
		}
		template = nil
		if len(hashes) > 0 {
			template = duplicates.TemplateFromHashes(hashes)
		}
		return nil
	})
	return pages, template, err
}

// runSiteProbes не змінює підсумок аудиту: без відповіді перевірка просто
// лишається зі станом «недостатньо даних».
func runSiteProbes(ctx context.Context, prober *siteProber) error {
	if prober.site.CompetitorSelection != nil {
		return nil
	}
	pages, template, err := loadProbePages(ctx, prober.pool, prober.cfg)
	if err != nil {
		return err
	}
	prober.known = make(map[string]string, len(pages))
	for _, page := range pages {
		prober.known[page.URL] = page.Title
	}
	if err = checkSearchPages(ctx, prober); err != nil && ctx.Err() == nil {
		slog.Warn("Не вдалося перевірити сторінки з кліками", "error", sanitizeError(err))
	}
	if ctx.Err() != nil || len(pages) == 0 {
		return ctx.Err()
	}
	asker := siteAsker{fetch: prober.fetch, known: prober.known}
	for _, check := range []struct {
		key    string
		budget time.Duration
		run    func(context.Context) any
	}{
		{"unknown_urls", siteProbeBudget, func(ctx context.Context) any {
			return probeUnknownURLs(ctx, prober.site.Origin, pages, template, asker)
		}},
		{"hosts", siteProbeBudget, func(ctx context.Context) any {
			return probeHostVariants(ctx, prober.site.Origin, pages, asker)
		}},
		{"mobile", mobileProbeBudget, func(ctx context.Context) any {
			// Сторінки потрібні цілком, тому відомі з обходу адреси не підставляємо.
			desktop, mobile := *prober, *prober
			desktop.agent, desktop.known, desktop.subdomains = desktopAgent, nil, true
			mobile.agent, mobile.known, mobile.subdomains = mobileAgent, nil, true
			return probeMobile(ctx, prober.site.Origin, pages, template, desktop.fetch, mobile.fetch)
		}},
	} {
		probeCtx, cancel := context.WithTimeout(ctx, check.budget)
		value := check.run(probeCtx)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = saveSiteCheck(ctx, prober.pool, prober.cfg, check.key, value); err != nil {
			return err
		}
	}
	return nil
}
