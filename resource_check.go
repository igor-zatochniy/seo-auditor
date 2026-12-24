package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	resourceCheckBudget        = 3 * time.Minute
	staticFileInterval         = 10 * time.Millisecond
	resourceRequestTimeout     = 10 * time.Second
	externalResourceWorkers    = 24
	externalResourcePerHost    = 4
	externalResourceInterval   = 50 * time.Millisecond
	maxResourceRedirects       = 5
	maxSimilarExternalLinks    = 3
	maxExternalHostFailures    = 2
	maxExternalHostRefusals    = 3
	resourceStoreBatch         = 100
	resourceStoreEvery         = 2 * time.Second
	resourceOnlineProbeMaxAge  = 3 * time.Second
	resourceOfflineRetryPeriod = 2 * time.Second
)

const (
	resourceOK         = "ok"
	resourceRedirect   = "redirect"
	resourceBroken     = "broken"
	resourceUnverified = "unverified"
	resourceBlocked    = "blocked"
)

// externalPrivateTargets дозволяє тестам перевіряти «чужі» локальні адреси.
// Аудит сайту не повинен звертатися до внутрішньої мережі за чужим посиланням.
var externalPrivateTargets = false

type resourceTask struct {
	fingerprint []byte
	kind        string
	internal    bool
	url         string
}

type resourceOutcome struct {
	fingerprint   []byte
	state         string
	status        *int
	contentType   string
	contentLength *int64
	reason        string
}

type resourceChecker struct {
	cfg            Config
	site           string
	origin         *url.URL
	internalClient *http.Client
	externalClient *http.Client
	internalRobots *http.Client
	externalRobots *http.Client
	robots         *robotsPolicyCache
	// foreignRobots окремий, щоб чужі сайти не витісняли robots.txt самого сайту.
	foreignRobots *robotsPolicyCache
	reach         *hostReachability
	dnsClient     *http.Client

	serverMu  sync.Mutex
	serverIPs []netip.Addr

	mu       sync.Mutex
	failures map[string]*externalHostFailure

	onlineMu sync.Mutex
	onlineAt time.Time
}

// externalHostFailure зупиняє запити до чужого сайту, який не відповідає.
type externalHostFailure struct {
	count   int
	outcome resourceOutcome
}

func (f *externalHostFailure) final() bool {
	limit := maxExternalHostFailures
	if f.outcome.reason == "refused" {
		limit = maxExternalHostRefusals
	}
	return f.count >= limit
}

// resourceStage перевіряє знайдені картинки, файли та зовнішні посилання.
// Посилання на інші сервери — ще під час обходу сторінок, решту — після нього.
// Невдача етапу лишає ресурси неперевіреними, але не псує сам аудит.
type resourceStage struct {
	pool    *pgxpool.Pool
	cfg     Config
	checker *resourceChecker
	queue   *externalQueue
	ctx     context.Context
	cancel  context.CancelFunc
	// writes розводить запис знайдених і перевірених ресурсів: вони змінюють ті самі рядки.
	writes   sync.Mutex
	outcomes chan resourceOutcome
	workers  sync.WaitGroup
	stored   chan struct{}
	stopOnce sync.Once

	mu   sync.Mutex
	seen map[string]bool

	// saved і failed читають лише після закриття stored.
	saved  int
	failed error
}

func startResourceStage(ctx context.Context, pool *pgxpool.Pool, cfg Config, site *siteCrawl, client, robotsClient *http.Client, robotsCache *robotsPolicyCache, reach *hostReachability) (*resourceStage, error) {
	origin, err := url.Parse(site.Origin)
	if err != nil {
		return nil, err
	}
	externalCfg := cfg
	externalCfg.AllowPrivateTargets = externalPrivateTargets
	externalCfg.Workers = externalResourceWorkers
	transport := newHTTPTransport(externalCfg, resourceRequestTimeout)
	policies := newHostPolicyManager(externalResourceInterval, externalResourcePerHost, 4*DefaultHostStateCacheSize, 5*time.Second)
	external := &retryRoundTripper{base: transport, policies: policies, policy: retryPolicy{attemptTimeout: resourceRequestTimeout}}
	s := &resourceStage{
		pool: pool, cfg: cfg, queue: newExternalQueue(), outcomes: make(chan resourceOutcome, resourceStoreBatch), stored: make(chan struct{}), seen: map[string]bool{},
		checker: &resourceChecker{
			cfg: cfg, site: site.Origin, origin: origin, internalClient: client, internalRobots: robotsClient, robots: robotsCache, reach: reach,
			foreignRobots:  newRobotsPolicyCache(cfg.RobotsCacheTTL, DefaultRobotsCacheMaxEntries),
			externalClient: &http.Client{Transport: external, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
			externalRobots: newRobotsHTTPClient(external), dnsClient: &http.Client{Transport: transport}, failures: map[string]*externalHostFailure{},
		},
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	context.AfterFunc(s.ctx, s.queue.wake)
	for range externalResourceWorkers {
		s.workers.Go(s.checkExternal)
	}
	go func() {
		defer close(s.stored)
		defer transport.CloseIdleConnections()
		s.storeOutcomes()
	}()
	return s, nil
}

// add ставить у чергу лише ті посилання, яких у ній ще не було.
func (s *resourceStage) add(tasks []resourceTask) {
	if fresh := s.unseen(tasks); len(fresh) > 0 {
		s.queue.add(fresh)
	}
}

func (s *resourceStage) unseen(tasks []resourceTask) (fresh []resourceTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, task := range tasks {
		if key := string(task.fingerprint); !s.seen[key] {
			s.seen[key] = true
			fresh = append(fresh, task)
		}
	}
	return fresh
}

func (s *resourceStage) checkExternal() {
	for {
		task, host, ok := s.queue.next(s.ctx)
		if !ok {
			return
		}
		if host == nil {
			s.outcomes <- resourceOutcome{fingerprint: task.fingerprint, state: resourceUnverified, reason: "similar"}
			continue
		}
		if s.queue.needsPlacement(host) && !s.queue.place(host, task, s.checker.sharesServer(s.ctx, host.name)) {
			continue
		}
		s.check(task)
		s.queue.done(host)
	}
}

func (s *resourceStage) check(task resourceTask) bool {
	outcome, ok := s.checker.check(s.ctx, task)
	if ok {
		outcome.fingerprint = task.fingerprint
		s.outcomes <- outcome
	}
	return ok
}

// checkInternal перевіряє файли самого сайту, коли обхід сторінок завершено.
func (s *resourceStage) checkInternal(tasks []resourceTask) {
	queue := make(chan resourceTask, len(tasks))
	for _, task := range tasks {
		queue <- task
	}
	close(queue)
	// Рендеринг сторінок іде в один потік, але перевірці файлів він не потрібен.
	for range min(max(s.cfg.Workers, s.cfg.MaxConcurrentPerHost, 1), len(tasks)) {
		s.workers.Go(func() {
			for task := range queue {
				if !s.check(task) {
					return
				}
			}
		})
	}
}

// finish викликається після обходу сторінок і чекає на решту перевірок.
func (s *resourceStage) finish(ctx context.Context, limited bool) error {
	defer s.stop()
	if err := adoptCrawledResources(ctx, s.pool, s.cfg); err != nil {
		return err
	}
	tasks, err := loadResourceTasks(ctx, s.pool, s.cfg)
	if err != nil {
		return err
	}
	var internal, external []resourceTask
	for _, task := range tasks {
		if task.internal {
			internal = append(internal, task)
		} else {
			external = append(external, task)
		}
	}
	budget := time.AfterFunc(resourceCheckBudget, s.cancel)
	defer budget.Stop()
	s.add(external)
	s.checkInternal(s.unseen(internal))
	s.queue.release()
	s.wait()
	if s.failed != nil {
		return s.failed
	}
	total := len(s.seen)
	state := resourcesStateDone
	if s.saved < total || limited {
		state = resourcesStatePartial
	}
	stateCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), effectiveDBWriteTimeout(s.cfg))
	defer stop()
	slog.Info("Перевірку картинок, файлів і зовнішніх посилань завершено", "run_id", s.cfg.RunID, "checked", s.saved, "total", total)
	return setResourcesState(stateCtx, s.pool, s.cfg, state)
}

// stop перериває перевірку, але зберігає вже отримані відповіді.
func (s *resourceStage) stop() {
	s.cancel()
	s.wait()
}

func (s *resourceStage) wait() {
	s.stopOnce.Do(func() {
		s.queue.close()
		s.workers.Wait()
		close(s.outcomes)
	})
	<-s.stored
}

// adoptCrawledResources не запитує повторно адреси, які вже перевірив обхід.
func adoptCrawledResources(ctx context.Context, pool *pgxpool.Pool, cfg Config) error {
	return withDBMutationRetry(ctx, cfg, "adopt_crawled_resources", func(qctx context.Context) error {
		// Посилання на файл із реєстру сторінок уже є у списку битих посилань.
		if _, err := pool.Exec(qctx, `DELETE FROM audit_resources x USING audit_site_nodes n WHERE x.run_id=$1 AND x.kind='file' AND n.run_id=x.run_id AND n.url_fingerprint=x.fingerprint`, cfg.RunID); err != nil {
			return err
		}
		_, err := pool.Exec(qctx, `UPDATE audit_resources x SET status_code=r.status_code,content_type=COALESCE(r.checks->>'content_type',''),checked_at=CURRENT_TIMESTAMP,
			state=CASE WHEN r.status_code<300 THEN 'ok' WHEN r.status_code<400 THEN 'redirect' ELSE 'broken' END
			FROM audit_site_nodes n JOIN audit_results r ON r.run_id=n.run_id AND r.target_id=n.target_id
			WHERE x.run_id=$1 AND x.state='pending' AND n.run_id=x.run_id AND n.url_fingerprint=x.fingerprint AND r.status_code IS NOT NULL`, cfg.RunID)
		return err
	})
}

func loadResourceTasks(ctx context.Context, pool *pgxpool.Pool, cfg Config) ([]resourceTask, error) {
	var tasks []resourceTask
	err := withDBReadRetry(ctx, cfg, "read_site_resources", func(qctx context.Context) error {
		tasks = tasks[:0]
		rows, err := pool.Query(qctx, `SELECT fingerprint,kind,internal,request_url FROM audit_resources
			WHERE run_id=$1 AND state='pending' AND request_url<>'' ORDER BY pages DESC,fingerprint`, cfg.RunID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var task resourceTask
			if err = rows.Scan(&task.fingerprint, &task.kind, &task.internal, &task.url); err != nil {
				return err
			}
			tasks = append(tasks, task)
		}
		return rows.Err()
	})
	return tasks, err
}

func (s *resourceStage) storeOutcomes() {
	batch := make([]resourceOutcome, 0, resourceStoreBatch)
	store := func() {
		if len(batch) == 0 || s.failed != nil {
			batch = batch[:0]
			return
		}
		// Відповідь уже отримано: скасування аудиту не повинно її викидати.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), effectiveDBWriteTimeout(s.cfg))
		defer cancel()
		s.writes.Lock()
		s.failed = storeResourceOutcomes(ctx, s.pool, s.cfg, batch)
		s.writes.Unlock()
		if s.failed == nil {
			s.saved += len(batch)
		} else {
			s.cancel()
		}
		batch = batch[:0]
	}
	ticker := time.NewTicker(resourceStoreEvery)
	defer ticker.Stop()
	for {
		select {
		case outcome, open := <-s.outcomes:
			if !open {
				store()
				return
			}
			if batch = append(batch, outcome); len(batch) >= resourceStoreBatch {
				store()
			}
		case <-ticker.C:
			store()
		}
	}
}

func storeResourceOutcomes(ctx context.Context, pool *pgxpool.Pool, cfg Config, batch []resourceOutcome) error {
	var fingerprints [][]byte
	var states, types, reasons []string
	var codes []*int32
	var lengths []*int64
	for _, o := range batch {
		var code *int32
		if o.status != nil {
			value := int32(*o.status)
			code = &value
		}
		fingerprints, states, codes = append(fingerprints, o.fingerprint), append(states, o.state), append(codes, code)
		types, lengths, reasons = append(types, o.contentType), append(lengths, o.contentLength), append(reasons, o.reason)
	}
	return withDBMutationRetry(ctx, cfg, "save_resource_checks", func(qctx context.Context) error {
		_, err := pool.Exec(qctx, `UPDATE audit_resources x SET state=v.state,status_code=v.code,content_type=v.type,content_length=v.length,error=v.reason,checked_at=CURRENT_TIMESTAMP
			FROM unnest($2::BYTEA[],$3::TEXT[],$4::INT[],$5::TEXT[],$6::BIGINT[],$7::TEXT[]) v(fp,state,code,type,length,reason)
			WHERE x.run_id=$1 AND x.fingerprint=v.fp`, cfg.RunID, fingerprints, states, codes, types, lengths, reasons)
		return err
	})
}

// check повертає false, коли етап зупинено: ресурс лишається неперевіреним.
func (c *resourceChecker) check(ctx context.Context, task resourceTask) (resourceOutcome, bool) {
	if ctx.Err() != nil {
		return resourceOutcome{}, false
	}
	host := ""
	if u, err := url.Parse(task.url); err == nil && !task.internal {
		host = u.Host
		c.mu.Lock()
		failure := c.failures[host]
		if failure != nil && failure.final() {
			outcome := failure.outcome
			c.mu.Unlock()
			return outcome, true
		}
		c.mu.Unlock()
	}
	for repeated := false; ; {
		outcome, err := c.request(ctx, task)
		if ctx.Err() != nil || errors.Is(err, errHostThrottled) {
			return resourceOutcome{}, false
		}
		if err != nil && !c.online(ctx) {
			// Зник власний інтернет: це не помилка ресурсу, чекаємо на зв'язок.
			if waitForRetry(ctx, resourceOfflineRetryPeriod) != nil {
				return resourceOutcome{}, false
			}
			c.policies(task.internal).forgetFailure(task.url)
			continue
		}
		if outcome.reason == "dns" {
			switch c.publicDomain(ctx, missingDomain(err, task.url)) {
			case domainExists:
				if !repeated {
					repeated = true
					c.policies(task.internal).forgetFailure(task.url)
					continue
				}
				outcome.state, outcome.reason = resourceUnverified, "dns_local"
			case domainUnknown:
				outcome.state, outcome.reason = resourceUnverified, "dns_unconfirmed"
			}
			if ctx.Err() != nil {
				return resourceOutcome{}, false
			}
		}
		if !task.internal {
			c.mu.Lock()
			if err != nil || outcome.reason == "refused" {
				if c.failures[host] == nil {
					c.failures[host] = &externalHostFailure{}
				}
				c.failures[host].count++
				c.failures[host].outcome = outcome
			} else {
				delete(c.failures, host)
			}
			c.mu.Unlock()
		}
		return outcome, true
	}
}

// online відрізняє мертвий чужий сайт від обриву власного зв'язку: сайт, який
// щойно пройшов аудит, має відповідати.
func (c *resourceChecker) online(ctx context.Context) bool {
	if c.reach == nil {
		return true
	}
	c.onlineMu.Lock()
	defer c.onlineMu.Unlock()
	if time.Since(c.onlineAt) < resourceOnlineProbeMaxAge {
		return true
	}
	if !c.reach.probe(ctx, c.origin) {
		return false
	}
	c.onlineAt = time.Now()
	return true
}

func (c *resourceChecker) clients(internal bool) (client, robots *http.Client) {
	if internal {
		return c.internalClient, c.internalRobots
	}
	return c.externalClient, c.externalRobots
}

func (c *resourceChecker) policies(internal bool) *robotsPolicyCache {
	if internal {
		return c.robots
	}
	return c.foreignRobots
}

// request повертає помилку лише тоді, коли сервер не відповів узагалі.
func (c *resourceChecker) request(ctx context.Context, task resourceTask) (resourceOutcome, error) {
	_, robotsClient := c.clients(task.internal)
	allowed, err := c.policies(task.internal).isAllowedByRobots(ctx, robotsClient, task.url, c.cfg.RobotsTotalTimeout)
	if err != nil {
		if errors.Is(err, errHostThrottled) || connectionFailureReason(err) != "" {
			return connectionFailureOutcome(err), err
		}
		return resourceOutcome{state: resourceUnverified, reason: "robots_unavailable"}, nil
	}
	if !allowed {
		return resourceOutcome{state: resourceBlocked, reason: "robots"}, nil
	}
	outcome, err := c.fetch(ctx, task, http.MethodHead)
	limited := outcome.status != nil && isThrottlingStatus(*outcome.status)
	// Частина серверів не підтримує HEAD або відповідає на нього інакше, ніж
	// браузеру, тому про помилку свідчить лише звичайний GET.
	if err != nil && connectionFailureReason(err) != "dns" || err == nil && !limited && outcome.state != resourceOK && outcome.state != resourceRedirect {
		outcome, err = c.fetch(ctx, task, http.MethodGet)
	}
	if err != nil {
		if errors.Is(err, errHostThrottled) || connectionFailureReason(err) != "" {
			return connectionFailureOutcome(err), err
		}
		return resourceOutcome{state: resourceUnverified, reason: "request_failed"}, nil
	}
	return outcome, nil
}

func (c *resourceChecker) fetch(ctx context.Context, task resourceTask, method string) (resourceOutcome, error) {
	ctx, cancel := withRequestBudget(ctx, resourceRequestTimeout)
	defer cancel()
	address, internal := task.url, task.internal
	var first *int
	for hop := 0; ; hop++ {
		req, err := http.NewRequestWithContext(ctx, method, address, nil)
		if err != nil {
			return resourceOutcome{}, err
		}
		req.Header.Set("User-Agent", UserAgentStr)
		req.Header.Set("Accept", "*/*")
		client, _ := c.clients(internal)
		resp, err := client.Do(req)
		if err != nil {
			return resourceOutcome{}, err
		}
		resp.Body.Close()
		if first == nil {
			first = httpStatus(resp.StatusCode)
		}
		location := resp.Header.Get("Location")
		if resp.StatusCode < 300 || resp.StatusCode >= 400 || location == "" {
			outcome := classifyResource(task, resp)
			if hop > 0 && outcome.state == resourceOK {
				outcome.state, outcome.status = resourceRedirect, first
			}
			return outcome, nil
		}
		next, err := resp.Location()
		if err != nil {
			return resourceOutcome{state: resourceUnverified, status: first, reason: "redirect_invalid"}, nil
		}
		if hop >= maxResourceRedirects {
			return resourceOutcome{state: resourceUnverified, status: first, reason: "redirect_loop"}, nil
		}
		// Чужий редирект не повинен привести запит у внутрішню мережу.
		_, origin, _ := normalizeSiteURL(next.String(), true)
		normalized, origin, err := normalizeSiteURL(next.String(), origin == c.site && c.cfg.AllowPrivateTargets || externalPrivateTargets)
		if err != nil {
			return resourceOutcome{state: resourceUnverified, status: first, reason: "redirect_invalid"}, nil
		}
		address, internal = normalized, origin == c.site
	}
}

// classifyResource називає ресурс битим лише за однозначної відповіді. Заборони
// й перевірки на бота чужих сайтів не доводять, що посилання не працює.
func classifyResource(task resourceTask, resp *http.Response) resourceOutcome {
	outcome := resourceOutcome{state: resourceOK, status: httpStatus(resp.StatusCode), contentType: shortContentType(resp.Header.Get("Content-Type"))}
	if resp.ContentLength >= 0 {
		size := resp.ContentLength
		outcome.contentLength = &size
	}
	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		if (task.kind == seo.ResourceImage || task.kind == seo.ResourceScript || task.kind == seo.ResourceStyle) && outcome.contentType == "text/html" {
			outcome.state, outcome.reason = resourceBroken, "html_instead"
		}
	case code == http.StatusNotFound || code == http.StatusGone:
		outcome.state = resourceBroken
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable || code == 999 || botChallenge(resp):
		outcome.state, outcome.reason = resourceUnverified, "refused"
	case task.internal && code >= 400:
		outcome.state = resourceBroken
	default:
		outcome.state, outcome.reason = resourceUnverified, "http_error"
	}
	return outcome
}

// connectionFailureReason називає причину, чому сервер не відповів. Порожня
// назва означає внутрішню помилку або нашу власну паузу.
func connectionFailureReason(err error) string {
	var dns *net.DNSError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verification *tls.CertificateVerificationError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return "dns"
	case errors.As(err, &verification) || errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid):
		return "tls"
	case errors.Is(err, errHostThrottled) || errors.Is(err, errPolitenessInterrupted):
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case isConnectionFailure(err):
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return "timeout"
		}
		return "connection"
	case strings.Contains(err.Error(), "tls: "):
		return "tls"
	}
	return ""
}

func connectionFailureOutcome(err error) resourceOutcome {
	outcome := resourceOutcome{state: resourceUnverified, reason: connectionFailureReason(err)}
	if outcome.reason == "dns" {
		outcome.state = resourceBroken
	}
	return outcome
}
