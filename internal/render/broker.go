package render

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/publicsuffix"
)

const (
	maxQueuedRequests = 4096
	// Браузер завантажує файли паралельно; по черзі сторінка не встигала б за бюджет.
	parallelResources = 8
)

// Для порівняння тексту картинки не потрібні: замість них браузер отримує 1×1 px.
var placeholderImage = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

// resourceBroker віддає браузеру файли, які отримав Go: сам Chromium мережі не має.
type resourceBroker struct {
	session      *browserSession
	target       string
	response     Resource
	measure      bool
	get          FetchResource
	lastActivity *atomic.Int64
	active       atomic.Int64
	mainSent     bool

	mu     sync.Mutex
	result Output
	// counted — запити, які справді йдуть до сайту.
	counted int
}

func (b *resourceBroker) serve(ctx context.Context, requests <-chan *fetch.EventRequestPaused) {
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, parallelResources)
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			load := b.plan(request)
			select {
			case <-ctx.Done():
				return
			case slots <- struct{}{}:
			}
			b.active.Add(1)
			wg.Go(func() {
				defer func() {
					b.lastActivity.Store(time.Now().UnixNano())
					b.active.Add(-1)
					<-slots
				}()
				resource, err := load(ctx)
				b.answer(ctx, request, resource, err)
			})
		}
	}
}

// plan вирішує, звідки взяти файл. Викликається по черзі, тому рахує запити точно.
func (b *resourceBroker) plan(request *fetch.EventRequestPaused) func(context.Context) (Resource, error) {
	if tabIcon(request) {
		return func(context.Context) (Resource, error) { return Resource{Status: http.StatusNoContent}, nil }
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.result.Requests++
	address, kind := request.Request.URL, request.ResourceType
	failure := func(code string) func(context.Context) (Resource, error) {
		return func(context.Context) (Resource, error) { return Resource{}, &ResourceFailure{Code: code} }
	}
	fetchIt := func(ctx context.Context) (Resource, error) {
		return b.get(ctx, Request{Method: request.Request.Method, URL: address, Header: pageHeaders(request.Request.Headers)})
	}
	if !b.mainSent && kind == network.ResourceTypeDocument && sameBrowserURL(address, b.target) {
		b.mainSent = true
		if b.measure {
			return fetchIt
		}
		return func(context.Context) (Resource, error) { return b.response, nil }
	}
	if request.Request.Method != http.MethodGet && !readPreflight(request) || !allowedResourceType(kind) {
		return failure("unsupported_request")
	}
	if kind == network.ResourceTypeImage && !b.measure {
		return func(context.Context) (Resource, error) {
			return Resource{Status: http.StatusOK, Header: http.Header{"Content-Type": {"image/gif"}}, Body: placeholderImage}, nil
		}
	}
	if b.counted++; b.counted > MaxRequests {
		return failure("request_limit")
	}
	if b.result.Bytes >= MaxTransferBytes {
		return failure("transfer_limit")
	}
	return fetchIt
}

func (b *resourceBroker) answer(ctx context.Context, request *fetch.EventRequestPaused, resource Resource, err error) {
	if err == nil && !b.fits(len(resource.Body)) {
		err = &ResourceFailure{Code: "transfer_limit"}
	}
	if err != nil {
		if ctx.Err() == nil {
			b.block(request, err)
		}
		_ = b.session.run(ctx, b.session.tab, fetch.FailRequest(request.RequestID, network.ErrorReasonBlockedByClient))
		return
	}
	headers := make([]*fetch.HeaderEntry, 0)
	for _, key := range [...]string{"Content-Type", "Content-Security-Policy", "X-Content-Type-Options", "Location", "Timing-Allow-Origin",
		"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Access-Control-Allow-Headers", "Access-Control-Allow-Methods"} {
		for _, v := range resource.Header.Values(key) {
			headers = append(headers, &fetch.HeaderEntry{Name: key, Value: v})
		}
	}
	fulfill := fetch.FulfillRequest(request.RequestID, int64(resource.Status)).WithResponseHeaders(headers).WithBody(base64.StdEncoding.EncodeToString(resource.Body))
	// Сторінка могла вже скасувати цей запит: тоді відповідати нікому.
	if err := b.session.run(ctx, b.session.tab, fulfill); err != nil && ctx.Err() == nil && !strings.Contains(err.Error(), "Invalid InterceptionId") {
		b.block(request, &ResourceFailure{Code: "fulfill_failed"})
	}
}

// tabIcon: повний Chrome, на відміну від chrome-headless-shell, сам завантажує іконку вкладки.
// Сторінка її не просила, тому до файлів сторінки вона не належить.
func tabIcon(request *fetch.EventRequestPaused) bool {
	accept, _ := request.Request.Headers["Accept"].(string)
	return request.ResourceType == network.ResourceTypeOther && strings.HasPrefix(accept, "image/")
}

// readPreflight: перед GET до іншого домену з власними заголовками браузер питає в сервера дозволу.
// Без відповіді він не зробить і сам запит, тож вміст з API на піддомені не з'явився б.
func readPreflight(request *fetch.EventRequestPaused) bool {
	method, _ := request.Request.Headers["Access-Control-Request-Method"].(string)
	return request.Request.Method == http.MethodOptions && method == http.MethodGet
}

// З'єднанням, кешем і назвою клієнта керує аудит, а не сторінка.
var auditHeaders = []string{"host", "cookie", "user-agent", "connection", "content-length", "transfer-encoding", "accept-encoding", "te", "trailer", "upgrade",
	"expect", "range", "if-range", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since", "upgrade-insecure-requests"}

const maxPageHeaderBytes = 8 << 10

// pageHeaders повертає заголовки, від яких залежить відповідь: Origin для CORS, Accept для формату
// картинки, Referer для захисту від хотлінку, ключ публічного API зі скрипту сторінки.
func pageHeaders(raw network.Headers) http.Header {
	names := slices.Sorted(maps.Keys(raw))
	header, size := http.Header{}, 0
	for _, name := range names {
		value, ok := raw[name].(string)
		lower := strings.ToLower(name)
		if !ok || slices.Contains(auditHeaders, lower) || strings.HasPrefix(lower, "sec-") || strings.HasPrefix(lower, "proxy-") ||
			!httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			continue
		}
		if size += len(name) + len(value); size > maxPageHeaderBytes {
			break
		}
		header.Set(name, value)
	}
	return header
}

func (b *resourceBroker) fits(size int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.result.Bytes+int64(size) > MaxTransferBytes {
		return false
	}
	b.result.Bytes += int64(size)
	return true
}

func (b *resourceBroker) block(request *fetch.EventRequestPaused, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.result.Blocked++
	resourceIssue(&b.result, request.Request.URL, string(request.ResourceType), err)
	if !b.measure {
		b.result.Incomplete = b.result.Incomplete || affectsContent(b.target, request, err)
	} else if distortsMetrics(b.target, request, err) {
		b.result.Lost++
	}
}

func (b *resourceBroker) fill(out *Output) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out.Requests, out.Blocked, out.Bytes = b.result.Requests, b.result.Blocked, b.result.Bytes
	out.Resources, out.ResourcesTruncated = b.result.Resources, b.result.ResourcesTruncated
	out.Incomplete, out.Lost = out.Incomplete || b.result.Incomplete, b.result.Lost
}

// affectsContent відрізняє втрату, через яку DOM може бути неповним, від відмов,
// які нічого не змінюють: вбудованих фреймів, картинок, лічильників чужих сервісів.
// Заборону robots.txt і HTTP-помилку Google отримає так само.
func affectsContent(page string, request *fetch.EventRequestPaused, err error) bool {
	switch request.ResourceType {
	case network.ResourceTypeScript, network.ResourceTypeXHR, network.ResourceTypeFetch:
	default:
		return false
	}
	switch failureCode(err) {
	case "robots_denied", "http_status", "invalid_target":
		return false
	case "unsupported_request":
		a, errA := url.Parse(page)
		c, errC := url.Parse(request.Request.URL)
		// /cdn-cgi/ — лічильник і захист від ботів Cloudflare на домені сайту.
		return errA != nil || errC != nil || strings.EqualFold(a.Host, c.Host) && !strings.HasPrefix(c.Path, "/cdn-cgi/")
	}
	return true
}

func failureCode(err error) string {
	var failure *ResourceFailure
	if errors.As(err, &failure) {
		return failure.Code
	}
	return "resource_error"
}

// distortsMetrics відбирає файли, які відвідувач отримав би, а аудит — ні. Лічильники
// чужих сервісів, закриті від роботів, на LCP і CLS не впливають.
func distortsMetrics(page string, request *fetch.EventRequestPaused, err error) bool {
	if !allowedResourceType(request.ResourceType) {
		return false
	}
	switch failureCode(err) {
	case "unsupported_request", "http_status":
		return false
	case "robots_denied":
		return sameSite(page, request.Request.URL)
	}
	return true
}

func sameSite(left, right string) bool {
	site := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		host := strings.ToLower(u.Hostname())
		if registered, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
			return registered
		}
		return host
	}
	a := site(left)
	return a != "" && a == site(right)
}
