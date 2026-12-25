// Package render виконує JavaScript без прямого доступу браузера до мережі.
package render

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
	"github.com/igor-zatochniy/seo-auditor/internal/performance"
)

const MaxRequests = 256
const MaxResourceBytes = 2 << 20
const MaxTransferBytes = 16 << 20

// warmUpTimeout вистачає, щоб Chrome уперше створив свій профіль на повільному диску.
const warmUpTimeout = 45 * time.Second

// ErrUnavailable — Chromium не відповідає взагалі, а не лише на одній сторінці.
var ErrUnavailable = errors.New("браузер Chromium недоступний")

type Resource struct {
	Status int
	Header http.Header
	Body   []byte
}

// Request — те, що просить завантажити відкрита сторінка: GET або CORS-перевірка перед ним.
type Request struct {
	Method string
	URL    string
	Header http.Header
}
type FetchResource func(context.Context, Request) (Resource, error)
type Output struct {
	Resources          []ResourceIssue
	ResourcesTruncated bool
	Agentic            *AgenticReport
	HTML               string
	Browser            string
	Requests           int
	Blocked            int
	Bytes              int64
	Warnings           []string
	Metrics            *performance.Result
	FinalURL           string
	// Incomplete — браузер не отримав того, що могло змінити вміст сторінки.
	Incomplete bool
	// Lost — файли, без яких LCP і CLS могли вийти не такими, як у відвідувача.
	Lost int
}

// HTML передається з тієї самої HTTP-відповіді, яку вже перевірив основний crawler.
func Page(ctx context.Context, endpoint, target, userAgent string, response Resource, maxDOMBytes int64, get FetchResource) (out Output, err error) {
	return pageRun(ctx, endpoint, target, userAgent, response, maxDOMBytes, get, false)
}

func pageRun(ctx context.Context, endpoint, target, userAgent string, response Resource, maxDOMBytes int64, get FetchResource, measure bool) (out Output, err error) {
	session, err := openSession(ctx, endpoint)
	if err != nil {
		return out, err
	}
	defer func() {
		session.close()
		if session.limited.Load() {
			err = errCDPBudget
		}
	}()
	tab := session.tab
	work, stopWork := context.WithCancel(ctx)
	defer stopWork()
	// Сторінка з меню, слайдером і аналітикою просить десятки файлів одразу.
	requests := make(chan *fetch.EventRequestPaused, maxQueuedRequests)
	loaded := make(chan struct{})
	var loadOnce sync.Once
	var overflow atomic.Bool
	var scriptErrors, networkErrors, lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	chromedp.ListenTarget(tab, func(event any) {
		switch event := event.(type) {
		case *page.EventLoadEventFired:
			loadOnce.Do(func() { close(loaded) })
		case *network.EventLoadingFailed:
			networkErrors.Add(1)
		case *runtime.EventExceptionThrown:
			scriptErrors.Add(1)
		case *fetch.EventRequestPaused:
			lastActivity.Store(time.Now().UnixNano())
			select {
			case requests <- event:
			default:
				overflow.Store(true)
				stopWork()
			}
		}
	})
	broker := &resourceBroker{session: session, target: target, response: response, measure: measure, get: get, lastActivity: &lastActivity}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		broker.serve(work, requests)
	}()
	defer func() {
		stopWork()
		<-finished
		broker.fill(&out)
		// Запити, які зупинив сам аудит, уже є в переліку заблокованих.
		if n := networkErrors.Load() - int64(out.Blocked); n > 0 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Ресурсів із помилкою завантаження: %d.", n))
		}
		if n := scriptErrors.Load(); n > 0 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Необроблених помилок JavaScript: %d.", n))
		}
		if overflow.Load() {
			err = errors.New("перевищено чергу ресурсів Chromium")
		}
	}()
	err = session.run(work, tab,
		network.Enable(), network.SetCacheDisabled(true), network.SetBypassServiceWorker(true),
		emulation.SetUserAgentOverride(userAgent), emulation.SetDeviceMetricsOverride(1280, 900, 1, false),
		fetch.Enable().WithPatterns([]*fetch.RequestPattern{{URLPattern: "*", RequestStage: fetch.RequestStageRequest}}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			if measure {
				return installPerformanceObserver(ctx)
			}
			return nil
		}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, product, _, _, _, e := browser.GetVersion().Do(ctx)
			out.Browser = product
			return e
		}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, _, failure, _, e := page.Navigate(target).Do(ctx)
			if e == nil && failure != "" {
				e = errors.New("Chromium не відкрив сторінку: " + failure)
			}
			return e
		}),
	)
	if err != nil {
		return out, err
	}
	// Одна повільна картинка чи віджет не має коштувати всієї сторінки: незадовго
	// до кінця бюджету знімаємо те, що вже є.
	select {
	case <-loaded:
	case <-loadBudget(ctx):
		out.Incomplete = true
		out.Warnings = append(out.Warnings, "Сторінка не завантажилася повністю за відведений час; результат знято на цей момент.")
	case <-tab.Done():
		return out, errConnectionLost
	case <-work.Done():
		return out, contextError(ctx, work)
	}
	// Обмежене вікно після load: мінімум 2 с, quiet 500 ms, максимум 5 с.
	start := time.Now()
	busy := func() bool {
		return broker.active.Load() > 0 || len(requests) > 0 || time.Since(time.Unix(0, lastActivity.Load())) < 500*time.Millisecond
	}
	for !out.Incomplete && time.Since(start) < 5*time.Second && (measure || time.Since(start) < 2*time.Second || busy()) {
		select {
		case <-tab.Done():
			return out, errConnectionLost
		case <-work.Done():
			return out, contextError(ctx, work)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if time.Since(start) >= 5*time.Second && busy() {
		out.Warnings = append(out.Warnings, "Сторінка продовжувала мережеву активність наприкінці вікна спостереження.")
	}
	if measure {
		err = session.run(work, tab, chromedp.ActionFunc(func(ctx context.Context) error { return readPerformance(ctx, &out) }))
		if err == nil && !sameBrowserOrigin(out.FinalURL, target) {
			err = errAnotherDocument
		}
		return out, err
	}
	var snapshot struct {
		HTML        string `json:"html"`
		Oversized   bool   `json:"oversized"`
		Shadow      bool   `json:"shadow"`
		URL         string `json:"url"`
		WebMCPForms int    `json:"webmcp_forms"`
	}
	// Ліміт перевіряється до передачі DOM через CDP; обхід вузлів також обмежений.
	expression := fmt.Sprintf(`(() => {
 let units=0,nodes=0,shadow=false;
 const walker=document.createTreeWalker(document,NodeFilter.SHOW_ELEMENT|NodeFilter.SHOW_TEXT|NodeFilter.SHOW_COMMENT);
 while(walker.nextNode()){
  const n=walker.currentNode;if(++nodes>100000)return {oversized:true};
  if(n.nodeType===1){units+=n.tagName.length*2+5;shadow ||= !!n.shadowRoot;for(const a of n.attributes)units+=a.name.length+a.value.length+4;}
  else units+=n.nodeValue.length;
  if(units>%d)return {oversized:true};
 }
 const html=document.documentElement.outerHTML;
 if(new TextEncoder().encode(html).length>%d)return {oversized:true};
 const webmcpForms=document.querySelectorAll('form[toolname][tooldescription]').length;
 return {html,shadow,url:location.href,webmcp_forms:webmcpForms};
})()`, maxDOMBytes, maxDOMBytes)
	err = session.run(work, tab, chromedp.ActionFunc(func(ctx context.Context) error {
		frame, err := page.GetFrameTree().Do(ctx)
		if err != nil {
			return err
		}
		// Сторінка не може підмінити DOM API або TextEncoder у цьому контексті.
		world, err := page.CreateIsolatedWorld(frame.Frame.ID).WithWorldName("seo-auditor-snapshot").Do(ctx)
		if err != nil {
			return err
		}
		return chromedp.Evaluate(expression, &snapshot, func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
			return p.WithContextID(world)
		}).Do(ctx)
	}))
	if err != nil {
		return out, err
	}
	if snapshot.Oversized {
		return out, errors.New("DOM перевищив ліміт розміру або 100000 вузлів")
	}
	if !sameBrowserOrigin(snapshot.URL, target) {
		return out, errAnotherDocument
	}
	if !sameBrowserURL(snapshot.URL, target) {
		out.Warnings = append(out.Warnings, "JavaScript змінив адресу сторінки без перезавантаження.")
	}
	if snapshot.Shadow {
		out.Warnings = append(out.Warnings, "Shadow DOM не входить до серіалізованого light DOM.")
	}
	err = session.run(work, tab, chromedp.ActionFunc(func(ctx context.Context) error {
		report, inspectErr := inspectAgenticReadiness(ctx, session.address, snapshot.WebMCPForms)
		out.Agentic = report
		return inspectErr
	}))
	if err != nil {
		out.Agentic = unknownAgenticReport(snapshot.WebMCPForms)
		if errors.Is(err, errAgenticAXLimit) {
			out.Agentic.Explanation = "Accessibility tree перевищило безпечний ліміт CDP-відповіді; основний HTML збережено, стан інтерактивних елементів невідомий."
		}
	}
	out.HTML = snapshot.HTML
	_ = session.run(work, tab, page.StopLoading())
	return out, nil
}

const maxAgenticAXNodes = 100000
const maxAgenticFindings = 40

func inspectAgenticReadiness(ctx context.Context, wsURL string, webmcpForms int) (*AgenticReport, error) {
	tree, err := loadBoundedAXTree(ctx, wsURL, chromedp.FromContext(ctx).Target.TargetID)
	if err != nil {
		return nil, err
	}
	nodes := tree.Nodes
	if len(nodes) > maxAgenticAXNodes {
		return summarizeAXNodes(nodes[:maxAgenticAXNodes], true, webmcpForms, nil), nil
	}
	return summarizeAXNodes(nodes, false, webmcpForms, func(id cdp.BackendNodeID) string {
		if id == 0 {
			return "елемент"
		}
		node, describeErr := dom.DescribeNode().WithBackendNodeID(id).Do(ctx)
		if describeErr != nil || node == nil {
			return "елемент"
		}
		label := node.LocalName
		if label == "" {
			return "елемент"
		}
		return label + " (DOM " + strconv.FormatInt(int64(id), 10) + ")"
	}), nil
}

func allowedResourceType(kind network.ResourceType) bool {
	switch kind {
	case network.ResourceTypeScript, network.ResourceTypeStylesheet, network.ResourceTypeXHR, network.ResourceTypeFetch, network.ResourceTypeFont, network.ResourceTypeImage:
		return true
	}
	return false
}

// errAnotherDocument — скрипт відкрив іншу сторінку замість перевіреної.
var errAnotherDocument = errors.New("JavaScript відкрив іншу сторінку замість перевіреної")

// sameBrowserOrigin відрізняє новий документ від зміненої адреси. Через History API скрипт може лише
// переписати адресу того самого сайту: так магазини дописують фільтри, а документ і його метрики
// лишаються тими самими. Перехід на інший документ брокер не пропускає, і браузер показує власну помилку.
func sameBrowserOrigin(left, right string) bool {
	origin := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" {
			return ""
		}
		host, err := crawler.NormalizeAuthority(u)
		if err != nil {
			return ""
		}
		return u.Scheme + "://" + host
	}
	l, r := origin(left), origin(right)
	return l != "" && l == r
}

func sameBrowserURL(left, right string) bool {
	normalize := func(raw string) string {
		u, e := url.Parse(raw)
		if e != nil {
			return ""
		}
		h, e := crawler.NormalizeAuthority(u)
		if e != nil {
			return ""
		}
		u.Host = h
		u.Fragment = ""
		u.RawFragment = ""
		crawler.NormalizeEscapes(u)
		if u.Path == "" {
			u.Path = "/"
		}
		return u.String()
	}
	l, r := normalize(left), normalize(right)
	return l != "" && l == r
}

// WarmUp чекає, доки браузер відповість уперше. У програмі без Docker він запускається разом з
// аудитом, і без цього перша сторінка лишилася б без JavaScript. Помилку покаже сама сторінка.
func WarmUp(ctx context.Context, endpoint string) {
	_, _ = debuggerURLWithin(ctx, endpoint, warmUpTimeout)
}

func debuggerURL(ctx context.Context, endpoint string) (string, error) {
	return debuggerURLWithin(ctx, endpoint, 5*time.Second)
}

func debuggerURLWithin(ctx context.Context, endpoint string, timeout time.Duration) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return "", errors.New("некоректна адреса Chromium")
	}
	u.Path = "/json/version"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	// CDP приймає лише IP/localhost у Host; TCP-адреса лишається налаштованим сервісом.
	req.Host = "localhost"
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	var data struct {
		WebSocket string `json:"webSocketDebuggerUrl"`
	}
	if resp.StatusCode != 200 {
		return "", errors.New("браузер Chromium повернув некоректний HTTP-статус")
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&data); err != nil {
		return "", errors.New("некоректна CDP-відповідь")
	}
	ws, err := url.Parse(data.WebSocket)
	if err != nil || ws.Scheme != "ws" || !strings.HasPrefix(ws.Path, "/devtools/browser/") {
		return "", errors.New("відсутній browser endpoint CDP")
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	ws.Host = net.JoinHostPort(u.Hostname(), port)
	ws.User = nil
	ws.RawQuery = ""
	ws.Fragment = ""
	return ws.String(), nil
}
