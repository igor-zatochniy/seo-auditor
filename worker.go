package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
	"github.com/igor-zatochniy/seo-auditor/internal/geo"
	"github.com/igor-zatochniy/seo-auditor/internal/seo"

	"github.com/jackc/pgx/v5/pgxpool"
)

func worker(
	schedulingCtx context.Context,
	operationCtx context.Context,
	id int,
	jobs <-chan AuditTarget,
	results chan<- Result,
	pageClient *http.Client,
	robotsClient *http.Client,
	robotsCache *robotsPolicyCache,
	dbPool *pgxpool.Pool,
	cfg Config,
	wg *sync.WaitGroup,
	onFatal ...func(error),
) {
	defer wg.Done()
	workerLogger := slog.With("worker_id", id)
	operationCtx = withPolitenessInterrupt(operationCtx, schedulingCtx)
	var fatal func(error)
	if len(onFatal) > 0 {
		fatal = onFatal[0]
	}

	reachability := hostReachabilityFrom(operationCtx)
	var repeated *AuditTarget
	restarts, reload := 0, pageReload{}
	// restartAfter залишає сторінку на ще одну спробу, якщо зник зв'язок із сайтом.
	restartAfter := func(target AuditTarget, started time.Time, err error) (restart, stop bool) {
		if restarts >= maxNetworkPageRestarts {
			return false, false
		}
		restart, waitErr := reachability.restartPage(schedulingCtx, target.RequestURL, started, err)
		if restart {
			restarts++
			repeated = &target
			workerLogger.Warn("Сторінку буде перевірено ще раз після обриву з'єднання", "target_id", target.TargetID, "url", target.SafeURL, "error", sanitizeError(err))
		}
		return restart, waitErr != nil && stopForPoliteness(workerLogger, target, waitErr, fatal)
	}
	// reloadSlow дає сторінці, яка не вклалася у звичайний час, одну довшу спробу:
	// сайт міг завмерти від кількості запитів або готувати саме цю сторінку довго.
	reloadSlow := func(target AuditTarget, timing *httpTiming, err error) bool {
		if reload.timeout > 0 || !errors.Is(err, context.DeadlineExceeded) || operationCtx.Err() != nil {
			return false
		}
		reload, repeated = pageReload{timeout: cfg.HTTPTotalTimeout, parallel: max(timing.sent(), 1)}, &target
		workerLogger.Warn("Сайт не віддав сторінку вчасно; запитуємо її ще раз і чекаємо довше", "target_id", target.TargetID, "url", target.SafeURL, "error", sanitizeError(err))
		return true
	}

	for {
		var target AuditTarget
		if repeated != nil {
			target, repeated = *repeated, nil
		} else {
			restarts, reload = 0, pageReload{}
			select {
			case <-schedulingCtx.Done():
				workerLogger.Debug("Worker не приймає нові задачі після сигналу зупинки")
				return
			case queuedTarget, ok := <-jobs:
				if !ok {
					return
				}
				target = queuedTarget
			}
		}
		if schedulingCtx.Err() != nil {
			workerLogger.Debug("Worker залишає заплановану задачу для наступного запуску")
			return
		}

		if err := markAuditRunTargetStarted(operationCtx, dbPool, target, cfg); err != nil {
			workerLogger.Warn("Не вдалося позначити target як running", "target_id", target.TargetID, "url", target.SafeURL, "error", err)
			if fatal != nil {
				fatal(err)
			}
			continue
		}
		start := time.Now()

		allowed, searchRules, err := robotsCache.inspectTarget(operationCtx, robotsClient, target.RequestURL, cfg.RobotsTotalTimeout)
		if err != nil {
			if stopForPoliteness(workerLogger, target, err, fatal) {
				return
			}
			if restart, stop := restartAfter(target, start, err); stop {
				return
			} else if restart {
				robotsCache.forgetFailure(target.RequestURL)
				continue
			}
			wrappedErr := fmt.Errorf("worker %d cannot verify robots.txt for %s: %s", id, target.SafeURL, sanitizeError(err))
			result := failedScanResult(SEOData{
				GEO:           &geo.Signals{Search: searchRules},
				URL:           target.RequestURL,
				RobotsAllowed: false,
				RobotsOutcome: robotsOutcomeUnavailable,
				Duration:      time.Since(start),
			}, requestErrorCode(err, errorCodeRobotsUnavailable), wrappedErr)
			result.Target = target
			results <- result
			continue
		}
		if !allowed {
			workerLogger.Warn("Сканування URL заборонено правилами robots.txt", "target_id", target.TargetID, "url", target.SafeURL)
			results <- Result{Target: target, Data: SEOData{
				GEO:           &geo.Signals{Search: searchRules},
				URL:           target.RequestURL,
				ScanStatus:    scanStatusBlockedByRobots,
				RobotsAllowed: false,
				RobotsOutcome: robotsOutcomeDisallowed,
				Duration:      time.Since(start),
			}}
			continue
		}
		baseData := SEOData{
			GEO:           &geo.Signals{Search: searchRules},
			URL:           target.RequestURL,
			RobotsAllowed: true,
			RobotsOutcome: robotsOutcomeAllowed,
		}
		var baseline *conditionalBaseline
		if cfg.ConditionalRequests {
			lookupCtx, cancel := context.WithTimeout(operationCtx, effectiveDBFetchTimeout(cfg))
			baseline, err = loadConditionalBaseline(lookupCtx, dbPool, cfg, target)
			cancel()
			if err != nil {
				workerLogger.Warn("Умовний HTTP-кеш недоступний; виконується повна перевірка", "target_id", target.TargetID, "error", sanitizeError(err))
				baseline = nil
			}
		}

		reqCtx, reqCancel := withRequestBudget(operationCtx, cfg.HTTPTotalTimeout)
		reloaded := reload.timeout > 0
		if reloaded {
			reqCtx = withPageReload(reqCtx, reload)
		}
		reqCtx, httpObservation := observeHTTP(withSharedPage(reqCtx))
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target.RequestURL, nil)
		if err != nil {
			reqCancel()
			baseData.Duration = time.Since(start)
			wrappedErr := fmt.Errorf("worker %d cannot create request for %s: %s", id, target.SafeURL, sanitizeError(err))
			result := failedScanResult(baseData, errorCodeRequestCreationFailed, wrappedErr)
			result.Target = target
			results <- result
			continue
		}
		req.Header.Set("User-Agent", UserAgentStr)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		if baseline != nil {
			if baseline.ETag != "" {
				req.Header.Set("If-None-Match", baseline.ETag)
			}
			if baseline.LastModified != "" {
				req.Header.Set("If-Modified-Since", baseline.LastModified)
			}
		}

		resp, err := pageClient.Do(req)
		if err != nil {
			reqCancel()
			if stopForPoliteness(workerLogger, target, err, fatal) {
				return
			}
			if restart, stop := restartAfter(target, start, err); stop {
				return
			} else if restart || reloadSlow(target, httpTimingFrom(reqCtx), err) {
				continue
			}
			baseData.Duration = time.Since(start)
			wrappedErr := fmt.Errorf("worker %d network request failed for %s: %s", id, target.SafeURL, sanitizeError(err))
			result := failedScanResult(baseData, requestErrorCode(err, errorCodeRequestFailed), wrappedErr)
			result.Target = target
			results <- result
			continue
		}
		reachability.markResponded(req.URL)
		baseData.XRobotsTag, baseData.XRobotsTagTruncated, baseData.XRobotsTagOriginalLength =
			robotsHeaderDirectives(resp.Header)
		baseData.GEO.HTTP = httpObservation(resp.StatusCode)
		baseData.HTTPResponseStatus = httpStatus(resp.StatusCode)
		if resp.StatusCode == http.StatusNotModified {
			changedHeader := len(resp.Header.Values("X-Robots-Tag")) > 0 && baseData.XRobotsTag != func() string {
				if baseline != nil {
					return baseline.Data.XRobotsTag
				}
				return ""
			}()
			changedHeader = changedHeader || canonicalHeaderChanged(resp.Header.Values("Link"), baseline, cfg)
			if baseline != nil && !changedHeader {
				data := baseline.Data
				data.URL = target.RequestURL
				data.Duration = time.Since(start)
				data.HTTPResponseStatus = httpStatus(304)
				data.ReusedFromRunID = baseline.RunID
				data.RobotsAllowed = true
				data.RobotsOutcome = robotsOutcomeAllowed
				data.HTTPETag = baseline.ETag
				data.HTTPLastModified = baseline.LastModified
				if value := safeHTTPValidator(resp.Header.Get("ETag"), 1024); value != "" {
					data.HTTPETag = value
				}
				if value := safeHTTPValidator(resp.Header.Get("Last-Modified"), 128); value != "" {
					data.HTTPLastModified = value
				}
				if data.GEO != nil {
					data.GEO.HTTP = baseData.GEO.HTTP
					data.GEO.Search.GooglebotRules = searchRules.GooglebotRules
					data.GEO.Search.OAISearchBotRules = searchRules.OAISearchBotRules
					data.GEO.Search.GPTBotRules = searchRules.GPTBotRules
					data.GEO.Search.AIPolicies = searchRules.AIPolicies
				}
				resp.Body.Close()
				reqCancel()
				results <- Result{Target: target, Data: data}
				continue
			}
			resp.Body.Close()
			req.Header.Del("If-None-Match")
			req.Header.Del("If-Modified-Since")
			resp, err = pageClient.Do(req)
			if err != nil {
				reqCancel()
				if stopForPoliteness(workerLogger, target, err, fatal) {
					return
				}
				if restart, stop := restartAfter(target, start, err); stop {
					return
				} else if restart {
					continue
				}
				baseData.Duration = time.Since(start)
				result := failedScanResult(baseData, requestErrorCode(err, errorCodeRequestFailed), fmt.Errorf("unconditional revalidation failed: %s", sanitizeError(err)))
				result.Target = target
				results <- result
				continue
			}
			if resp.StatusCode == http.StatusNotModified {
				resp.Body.Close()
				reqCancel()
				baseData.StatusCode = httpStatus(304)
				baseData.Duration = time.Since(start)
				result := failedScanResult(baseData, errorCodeResponseParseFailed, fmt.Errorf("server returned 304 without valid conditional baseline"))
				result.Target = target
				results <- result
				continue
			}
			baseData.XRobotsTag, baseData.XRobotsTagTruncated, baseData.XRobotsTagOriginalLength = robotsHeaderDirectives(resp.Header)
			baseData.HTTPResponseStatus = httpStatus(resp.StatusCode)
			baseData.GEO.HTTP = httpObservation(resp.StatusCode)
		}

		baseData.URLSignals = crawler.CanonicalHeaders(resp.Header.Values("Link"))
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			redirectURL := resp.Header.Get("Location")
			// Сервер може відповісти відносною адресою; у звіті потрібна повна.
			if location, err := resp.Location(); err == nil {
				redirectURL = location.String()
			}
			safeRedirectURL := redactURL(redirectURL)
			resp.Body.Close()
			reqCancel()

			workerLogger.Info(
				"Виявлено HTTP-редирект",
				"from",
				target.SafeURL,
				"to",
				safeRedirectURL,
				"status",
				resp.StatusCode,
			)

			baseData.StatusCode = httpStatus(resp.StatusCode)
			baseData.ScanStatus = scanStatusRedirect
			baseData.IsRedirect = true
			baseData.RedirectURL = redirectURL
			baseData.Duration = time.Since(start)
			results <- Result{Target: target, Data: baseData}
			continue
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			// 429 описує обмеження для crawler, а не стан сторінки: у звіті це
			// «не перевірено», а не битий URL сайту.
			resp.Body.Close()
			reqCancel()
			baseData.Duration = time.Since(start)
			result := failedScanResult(baseData, errorCodeRateLimited, fmt.Errorf("worker %d stopped retrying %s: server keeps answering HTTP 429", id, target.SafeURL))
			result.Target = target
			results <- result
			continue
		}

		if botChallenge(resp) {
			// Захист сайту показав перевірку на бота: справжній стан сторінки невідомий.
			resp.Body.Close()
			reqCancel()
			baseData.Duration = time.Since(start)
			result := failedScanResult(baseData, errorCodeBotChallenge, fmt.Errorf("worker %d received a bot check instead of %s (HTTP %d)", id, target.SafeURL, resp.StatusCode))
			result.Target = target
			results <- result
			continue
		}

		if resp.StatusCode != http.StatusOK {
			baseData.StatusCode = httpStatus(resp.StatusCode)
			baseData.ScanStatus = scanStatusCompleted
			baseData.Duration = time.Since(start)
			resp.Body.Close()
			reqCancel()
			workerLogger.Info("Збережено HTTP-статус без HTML-парсингу", "target_id", target.TargetID, "url", target.SafeURL, "status", resp.StatusCode)
			results <- Result{Target: target, Data: baseData}
			continue
		}

		baseData.StatusCode = httpStatus(resp.StatusCode)
		contentType := resp.Header.Get("Content-Type")
		if contentType == "" {
			resp.Body.Close()
			reqCancel()
			baseData.Duration = time.Since(start)
			wrappedErr := fmt.Errorf("worker %d rejected %s: missing Content-Type header", id, target.SafeURL)
			result := failedScanResult(baseData, errorCodeMissingContentType, wrappedErr)
			result.Target = target
			results <- result
			continue
		}

		if err := validateHTMLContentType(contentType); err != nil {
			resp.Body.Close()
			reqCancel()
			// Сервер віддав файл із кодом 200: це не збій, просто HTML-метрик немає.
			workerLogger.Info("Адреса віддає файл, а не HTML", "target_id", target.TargetID, "url", target.SafeURL, "content_type", contentType)
			baseData.ScanStatus = scanStatusFile
			baseData.Checks = &seo.PageChecks{ContentType: shortContentType(contentType), Security: seo.ReadSecurityHeaders(resp.Header)}
			if resp.ContentLength >= 0 {
				size := resp.ContentLength
				baseData.Checks.ContentLength = &size
			}
			baseData.Duration = time.Since(start)
			results <- Result{Target: target, Data: baseData}
			continue
		}

		maxHTMLTokenBytes := cfg.MaxHTMLTokenBytes
		if maxHTMLTokenBytes <= 0 {
			maxHTMLTokenBytes = DefaultMaxHTMLTokenBytes
		}
		parse := parsePage
		if target.DiscoverLinks {
			parse = seo.ParsePageWithLinks
		}
		var capture renderCapture
		if cfg.RenderJavaScript {
			capture.limit = cfg.MaxHTMLBodyBytes
			resp.Body = &capturedResponseBody{Reader: io.TeeReader(resp.Body, &capture), Closer: resp.Body}
			parse = func(r *http.Response, u string, b, t int64) (SEOData, error) {
				return seo.ParsePageForComparison(r, u, b, t, target.DiscoverLinks)
			}
		}
		data, err := parse(
			resp,
			target.RequestURL,
			cfg.MaxHTMLBodyBytes,
			maxHTMLTokenBytes,
		)
		if timing := httpTimingFrom(reqCtx); err == nil && timing != nil && baseData.GEO.HTTP != nil {
			observed := baseData.GEO.HTTP
			observed.LoadMS = timing.loaded()
			// Сторінка, яку двічі довелося чекати, повільна й без повторного виміру.
			observed.Slow = observed.Slow || observed.LoadMS != nil && *observed.LoadMS > slowLoadMS && (reloaded || observed.Parallel <= calmParallelRequests)
		}
		data.HTTPResponseStatus = httpStatus(resp.StatusCode)
		data.URLSignals = baseData.URLSignals
		if data.Checks != nil {
			data.Checks.ContentType, data.Checks.Security = shortContentType(contentType), seo.ReadSecurityHeaders(resp.Header)
		}
		data.HTTPETag = safeHTTPValidator(resp.Header.Get("ETag"), 1024)
		data.HTTPLastModified = safeHTTPValidator(resp.Header.Get("Last-Modified"), 128)
		resp.Body.Close()
		reqCancel()

		if data.GEO == nil {
			data.GEO = &geo.Signals{}
		}
		data.GEO.HTTP = baseData.GEO.HTTP
		data.GEO.Search.GooglebotRules = searchRules.GooglebotRules
		data.GEO.Search.OAISearchBotRules = searchRules.OAISearchBotRules
		data.GEO.Search.GPTBotRules = searchRules.GPTBotRules
		data.GEO.Search.AIPolicies = searchRules.AIPolicies
		if err != nil {
			if restart, stop := restartAfter(target, start, err); stop {
				return
			} else if restart || reloadSlow(target, httpTimingFrom(reqCtx), err) {
				continue
			}
			code := errorCodeResponseParseFailed
			if isConnectionFailure(err) {
				code = errorCodeRequestFailed
			}
			data.RobotsAllowed = true
			data.RobotsOutcome = robotsOutcomeAllowed
			data.Duration = time.Since(start)
			wrappedErr := fmt.Errorf("worker %d cannot parse HTML for %s: %s", id, target.SafeURL, sanitizeError(err))
			result := failedScanResult(data, code, wrappedErr)
			result.Target = target
			results <- result
			continue
		}

		data.ScanStatus = scanStatusCompleted
		if cfg.RenderJavaScript {
			release, err := takeBrowser(operationCtx)
			if err != nil {
				workerLogger.Debug("Worker залишає target: аудит зупинено в черзі до браузера", "target_id", target.TargetID)
				return
			}
			data.Rendering = renderPage(operationCtx, cfg, target.RequestURL, capture.Bytes(), resp.Header, data, pageClient, robotsClient, robotsCache)
			release()
		}
		if data.GEO != nil {
			if data.Rendering != nil {
				data.GEO.Performance = data.Rendering.Performance
			}
		}
		data.RobotsAllowed = true
		data.RobotsOutcome = robotsOutcomeAllowed
		data.Duration = time.Since(start)

		select {
		case <-operationCtx.Done():
			workerLogger.Warn("Відправлення результату скасовано після вичерпання shutdown timeout", "target_id", target.TargetID, "url", target.SafeURL)
			return
		case results <- Result{Target: target, Data: data}:
		}
	}
}

// botChallenge розпізнає сторінку перевірки Cloudflare за її заголовком.
func botChallenge(resp *http.Response) bool {
	return resp.StatusCode >= 400 && strings.EqualFold(resp.Header.Get("Cf-Mitigated"), "challenge")
}

func requestErrorCode(err error, fallback string) string {
	if errors.Is(err, errHostThrottled) {
		return errorCodeRateLimited
	}
	return fallback
}

// stopForPoliteness залишає target для відновлення, коли аудит зупиняють під
// час паузи host або коли єдиний host Site Crawl не приймає запити.
func stopForPoliteness(logger *slog.Logger, target AuditTarget, err error, fatal func(error)) bool {
	if errors.Is(err, errPolitenessInterrupted) {
		logger.Debug("Worker залишає target: аудит зупинено під час паузи host", "target_id", target.TargetID)
		return true
	}
	if errors.Is(err, errHostThrottled) && fatal != nil {
		logger.Warn("Сервер стабільно відповідає 429/503; обхід зупинено до відновлення", "target_id", target.TargetID, "url", target.SafeURL)
		fatal(fmt.Errorf("stop site crawl: %w", errHostThrottled))
		return true
	}
	if errors.Is(err, errHostUnreachable) && fatal != nil {
		logger.Warn("Зв'язок із сайтом не відновився; обхід зупинено до відновлення", "target_id", target.TargetID, "url", target.SafeURL)
		fatal(fmt.Errorf("stop site crawl: %w", errHostUnreachable))
		return true
	}
	return false
}

type capturedResponseBody struct {
	io.Reader
	io.Closer
}
