package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/performance"
	"github.com/igor-zatochniy/seo-auditor/internal/render"
	"github.com/igor-zatochniy/seo-auditor/internal/seo"
)

func effectiveRenderTimeout(cfg Config) time.Duration {
	if cfg.RenderTimeout > 0 {
		return cfg.RenderTimeout
	}
	return 30 * time.Second
}

func validateRendering(cfg Config) error {
	if !cfg.RenderJavaScript {
		return nil
	}
	u, err := url.Parse(cfg.RenderBrowserURL)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return errors.New("для JavaScript потрібен RENDER_BROWSER_URL у форматі http://browser:9222")
	}
	if cfg.TargetLeaseDuration <= cfg.RobotsTotalTimeout+cfg.HTTPTotalTimeout+2*effectiveRenderTimeout(cfg)+5*time.Second {
		return errors.New("TARGET_LEASE_DURATION має перевищувати robots + HTTP + два browser budgets щонайменше на 5s")
	}
	return nil
}

type renderCapture struct {
	bytes.Buffer
	limit int64
}

func (b *renderCapture) Write(p []byte) (int, error) {
	n := len(p)
	remaining := b.limit - int64(b.Len())
	if remaining > 0 {
		_, _ = b.Buffer.Write(p[:min(int64(len(p)), remaining)])
	}
	return n, nil
}

// renderPageComparison повертає також, скільки файли сторінки чекали через паузи аудиту.
func renderPageComparison(ctx context.Context, cfg Config, target string, body []byte, headers http.Header, raw SEOData, pageClient, robotsClient *http.Client, cache *robotsPolicyCache) (result *seo.RenderComparison, waited time.Duration) {
	start := time.Now()
	result = &seo.RenderComparison{Status: "failed", Raw: seo.Snapshot(raw)}
	result.MainContentDependency = seo.AssessMainContentDependency(result.Raw, nil, false)
	defer func() { result.DurationMS = time.Since(start).Milliseconds() }()
	ctx, cancel := context.WithTimeout(ctx, effectiveRenderTimeout(cfg))
	defer cancel()
	ctx, wait := withPageFiles(ctx)
	defer func() { waited = time.Duration(wait.total.Load()) }()
	out, err := render.Page(ctx, cfg.RenderBrowserURL, target, UserAgentStr, render.Resource{Status: 200, Header: headers, Body: body}, cfg.MaxHTMLBodyBytes,
		func(ctx context.Context, request render.Request) (render.Resource, error) {
			files := renderFilesFrom(ctx)
			if file, ok := files.get(request); ok {
				return file, nil
			}
			file, err := fetchBrowserResource(ctx, request, cfg, pageClient, robotsClient, cache, render.MaxResourceBytes, false)
			if err == nil {
				files.add(request, file)
			}
			return file, err
		})
	result.Requests = out.Requests
	result.Blocked = out.Blocked
	result.Bytes = out.Bytes
	result.Browser = out.Browser
	result.Warnings = out.Warnings
	result.Resources, result.ResourcesTruncated = out.Resources, out.ResourcesTruncated
	result.Agentic = out.Agentic
	if err != nil {
		result.Error, result.Unavailable = sanitizeError(err), errors.Is(err, render.ErrUnavailable)
		return result, 0
	}
	// Серіалізація DOM завжди UTF-8, HTTP-заголовки robots залишаються початковими.
	h := headers.Clone()
	h.Set("Content-Type", "text/html; charset=utf-8")
	data, err := seo.ParsePageForComparison(&http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(out.HTML))}, target, cfg.MaxHTMLBodyBytes, cfg.MaxHTMLTokenBytes, cfg.DiscoverRenderedLinks)
	if err != nil {
		result.Error = sanitizeError(err)
		return result, 0
	}
	result.Rendered = seo.Snapshot(data)
	result.DiscoveredLinks, result.LinksTruncated = data.DiscoveredLinks, data.LinksTruncated
	result.Delta = seo.Compare(result.Raw, result.Rendered)
	result.Status = "completed"
	if out.Incomplete || !result.Raw.Complete || !result.Rendered.Complete {
		result.Status = "partial"
	}
	result.MainContentDependency = seo.AssessMainContentDependency(result.Raw, result.Rendered, result.Status == "completed")
	return result, 0
}

// maxPageFileWait — скільки разом можуть чекати файли сторінки, щоб LCP ще
// показував швидкість сайту, а не наші паузи між запитами.
const maxPageFileWait = 300 * time.Millisecond

const pacedFilesNote = "аудит витримував паузи між запитами до сайту, тому файли сторінки завантажувалися довше, ніж у відвідувача."

// renderPage порівнює HTML із DOM і вимірює швидкість в окремому проході.
func renderPage(ctx context.Context, cfg Config, target string, body []byte, headers http.Header, raw SEOData, pageClient, robotsClient *http.Client, cache *robotsPolicyCache) *seo.RenderComparison {
	if files := renderFilesFrom(ctx); files != nil && files.client != nil {
		pageClient = files.client
	}
	result, waited := renderPageComparison(ctx, cfg, target, body, headers, raw, pageClient, robotsClient, cache)
	switch {
	case result.Unavailable:
		result.Performance = &performance.Result{Status: "failed", Error: result.Error}
	case waited > maxPageFileWait:
		// Другий прохід лише додав би сайту запитів: із паузами він нічого не виміряє.
		result.Performance = &performance.Result{Status: "skipped", Warnings: []string{"Швидкість не виміряно: " + pacedFilesNote}}
	default:
		result.Performance = measurePagePerformance(ctx, cfg, target, pageClient, robotsClient, cache)
	}
	result.Performance.Classify()
	return result
}

func measurePagePerformance(ctx context.Context, cfg Config, target string, pageClient, robotsClient *http.Client, cache *robotsPolicyCache) *performance.Result {
	ctx, cancel := context.WithTimeout(ctx, effectiveRenderTimeout(cfg))
	defer cancel()
	ctx, wait := withPageFiles(ctx)
	var opened atomic.Bool
	r, err := render.Measure(ctx, cfg.RenderBrowserURL, target, UserAgentStr, func(ctx context.Context, request render.Request) (render.Resource, error) {
		main := !opened.Swap(true)
		limit := int64(render.MaxResourceBytes)
		if main {
			limit = cfg.MaxHTMLBodyBytes
		}
		return fetchBrowserResource(ctx, request, cfg, pageClient, robotsClient, cache, limit, main)
	})
	if err != nil {
		r.Error = sanitizeError(err)
	}
	if r.LCPMS != nil && time.Duration(wait.total.Load()) > maxPageFileWait {
		r.LCPMS = nil
		r.Warnings = append(r.Warnings, "LCP не показано: "+pacedFilesNote)
		r.Classify()
	}
	return r
}

func fetchBrowserResource(ctx context.Context, request render.Request, cfg Config, pageClient, robotsClient *http.Client, cache *robotsPolicyCache, limit int64, mainDocument bool) (render.Resource, error) {
	normalized, err := normalizeTargetURL(request.URL, cfg.AllowPrivateTargets)
	if err != nil {
		return render.Resource{}, &render.ResourceFailure{Code: "invalid_target"}
	}
	allowed, err := cache.isAllowedByRobots(ctx, robotsClient, normalized, cfg.RobotsTotalTimeout)
	if err != nil || !allowed {
		return render.Resource{}, &render.ResourceFailure{Code: "robots_denied"}
	}
	req, err := http.NewRequestWithContext(ctx, request.Method, normalized, nil)
	if err != nil {
		return render.Resource{}, err
	}
	if request.Header != nil {
		req.Header = request.Header.Clone()
	}
	req.Header.Set("User-Agent", UserAgentStr)
	resp, err := pageClient.Do(req)
	if err != nil {
		return render.Resource{}, &render.ResourceFailure{Code: "request_failed"}
	}
	if mainDocument && (resp.StatusCode != http.StatusOK || validateHTMLContentType(resp.Header.Get("Content-Type")) != nil) {
		resp.Body.Close()
		return render.Resource{}, errors.New("лабораторний прохід не отримав HTML з HTTP 200")
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		location, err := resp.Location()
		if err != nil {
			return render.Resource{}, err
		}
		if _, err := normalizeTargetURL(location.String(), cfg.AllowPrivateTargets); err != nil {
			return render.Resource{}, err
		}
		header := resp.Header.Clone()
		header.Set("Location", location.String())
		return render.Resource{Status: resp.StatusCode, Header: header}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return render.Resource{}, &render.ResourceFailure{Code: "http_status", HTTP: resp.StatusCode}
	}
	body, err := seo.ReadLimited(resp.Body, limit)
	resp.Body.Close()
	if err != nil {
		return render.Resource{}, &render.ResourceFailure{Code: "body_read_failed"}
	}
	return render.Resource{Status: resp.StatusCode, Header: resp.Header, Body: body}, nil
}
