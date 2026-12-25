package render

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
)

func htmlResource(body string) Resource {
	return Resource{http.StatusOK, http.Header{"Content-Type": {"text/html; charset=utf-8"}}, []byte(body)}
}

func openTargets(t *testing.T, endpoint string) int {
	t.Helper()
	body, err := debuggerRequest(t.Context(), http.MethodGet, endpoint, "/json/list", "")
	if err != nil {
		t.Fatal(err)
	}
	var targets []struct {
		Type string `json:"type"`
	}
	if err = json.Unmarshal([]byte(body), &targets); err != nil {
		t.Fatal(err)
	}
	pages := 0
	for _, target := range targets {
		if target.Type == "page" {
			pages++
		}
	}
	return pages
}

// Кожна вкладка, що лишилася відкритою, забирала процеси, і після кількох
// сторінок Chromium переставав відповідати до кінця аудиту.
func TestBrowserLeavesNoTabsBehind(t *testing.T) {
	endpoint := browserEndpoint(t)
	before := openTargets(t, endpoint)
	pages := map[string]string{
		"звичайна":  `<h1>ok</h1>`,
		"зависла":   `<script>while(true){}</script>`,
		"балакуча":  `<script>setInterval(()=>fetch('/ping').catch(()=>0),20)</script>`,
		"з фреймом": `<iframe src="https://other.example/"></iframe><script>new Worker(URL.createObjectURL(new Blob(['setInterval(()=>0,100)'])))</script>`,
	}
	for name, body := range pages {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		_, err := Page(ctx, endpoint, "https://example.com/page", "SEO-Test", htmlResource(body), 1<<20, func(context.Context, Request) (Resource, error) {
			return Resource{Status: http.StatusOK, Header: http.Header{"Content-Type": {"text/plain"}}, Body: []byte("1")}, nil
		})
		cancel()
		if name == "звичайна" && err != nil {
			t.Fatal(err)
		}
	}
	// Chromium прибирає вкладку вже після відповіді.
	for range 50 {
		if openTargets(t, endpoint) <= before {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("вкладок було %d, лишилося %d", before, openTargets(t, endpoint))
}

func TestBrowserHandlesPageWithManyFiles(t *testing.T) {
	endpoint := browserEndpoint(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var body strings.Builder
	for i := range 90 {
		fmt.Fprintf(&body, `<img src="/i/%d.png">`, i)
	}
	for i := range 60 {
		fmt.Fprintf(&body, `<script async src="/s/%d.js"></script>`, i)
	}
	body.WriteString(`<script>for(let i=0;i<40;i++)fetch('https://stats.example/hit',{method:'POST'}).catch(()=>0)</script>`)
	var calls atomic.Int64
	started := time.Now()
	out, err := Page(ctx, endpoint, "https://example.com/page", "SEO-Test", htmlResource(body.String()), 1<<20, func(_ context.Context, request Request) (Resource, error) {
		if strings.Contains(request.URL, "/i/") {
			t.Error("картинки для порівняння тексту не потрібні")
		}
		time.Sleep(100 * time.Millisecond)
		return Resource{http.StatusOK, http.Header{"Content-Type": {"text/javascript"}}, []byte(fmt.Sprintf(`document.body.insertAdjacentHTML('beforeend','<p>added%d</p>')`, calls.Add(1)))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 60 || strings.Count(out.HTML, "<p>added") != 60 {
		t.Fatalf("calls=%d added=%d", calls.Load(), strings.Count(out.HTML, "<p>added"))
	}
	if out.Blocked != 40 || out.Incomplete {
		t.Fatalf("лічильники чужого сервісу не роблять сторінку неповною: blocked=%d incomplete=%v", out.Blocked, out.Incomplete)
	}
	if elapsed := time.Since(started); elapsed > 15*time.Second {
		t.Fatalf("файли завантажуються по черзі: %s", elapsed)
	}
}

func TestBrowserKeepsPageWhenOneFileHangs(t *testing.T) {
	endpoint := browserEndpoint(t)
	ctx, cancel := context.WithTimeout(t.Context(), 13*time.Second)
	defer cancel()
	out, err := Page(ctx, endpoint, "https://example.com/page", "SEO-Test", htmlResource(`<main>Головний текст</main><script async src="/slow.js"></script>`), 1<<20, func(ctx context.Context, _ Request) (Resource, error) {
		<-ctx.Done()
		return Resource{}, ctx.Err()
	})
	if err != nil || !strings.Contains(out.HTML, "Головний текст") {
		t.Fatalf("сторінку втрачено через один файл: %v", err)
	}
	if !out.Incomplete || len(out.Warnings) == 0 {
		t.Fatalf("неповне завантаження не позначено: %+v", out)
	}
}

func TestBrowserMarksLostContentRequests(t *testing.T) {
	endpoint := browserEndpoint(t)
	for name, test := range map[string]struct {
		script     string
		incomplete bool
	}{
		"власний POST":      {`fetch('/cart',{method:'POST'}).catch(()=>0)`, true},
		"чужий POST":        {`fetch('https://stats.example/',{method:'POST'}).catch(()=>0)`, false},
		"захист Cloudflare": {`fetch('/cdn-cgi/challenge-platform/h/g/1',{method:'POST'}).catch(()=>0)`, false},
		"мережевий збій":    {`fetch('/broken').catch(()=>0)`, true},
		"HTTP 404":          {`fetch('/missing').catch(()=>0)`, false},
		"заборона robots":   {`fetch('/private').catch(()=>0)`, false},
		"вбудований фрейм":  {`document.body.append(Object.assign(document.createElement('iframe'),{src:'https://video.example/'}))`, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			out, err := Page(ctx, endpoint, "https://example.com/page", "SEO-Test", htmlResource(`<body><script>`+test.script+`</script></body>`), 1<<20, func(_ context.Context, request Request) (Resource, error) {
				switch {
				case strings.HasSuffix(request.URL, "/missing"):
					return Resource{}, &ResourceFailure{Code: "http_status", HTTP: 404}
				case strings.HasSuffix(request.URL, "/private"):
					return Resource{}, &ResourceFailure{Code: "robots_denied"}
				}
				return Resource{}, errors.New("connection reset")
			})
			if err != nil || out.Incomplete != test.incomplete {
				t.Fatalf("incomplete=%v error=%v resources=%+v", out.Incomplete, err, out.Resources)
			}
		})
	}
}

// Магазин тримає API на піддомені й додає до запиту мову: без CORS-перевірки та
// Origin браузер не показав би те, що бачать відвідувач і Google.
func TestBrowserReadsAPIOnAnotherDomain(t *testing.T) {
	endpoint := browserEndpoint(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var mu sync.Mutex
	var calls []string
	out, err := Page(ctx, endpoint, "https://shop.example/page", "SEO-Test", htmlResource(`<main id="out"></main><script>
		const add=t=>out.insertAdjacentHTML('beforeend','<p>'+t+'</p>');
		fetch('https://api.example.net/goods',{headers:{'X-Lang':'uk','Accept':'application/json'}}).then(r=>r.text()).then(add).catch(()=>add('no goods'));
		fetch('https://api.example.net/order',{method:'POST',headers:{'X-Lang':'uk'}}).then(()=>add('ordered')).catch(()=>add('no order'));
	</script>`), 1<<20, func(_ context.Context, request Request) (Resource, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, request.Method+" "+request.URL+" "+request.Header.Get("Origin")+" "+request.Header.Get("X-Lang"))
		if request.Header.Get("User-Agent") != "" || request.Header.Get("Sec-Fetch-Mode") != "" {
			t.Errorf("зайві заголовки: %v", request.Header)
		}
		header := http.Header{"Access-Control-Allow-Origin": {request.Header.Get("Origin")}, "Content-Type": {"application/json"}}
		if request.Method == http.MethodOptions {
			header.Set("Access-Control-Allow-Headers", request.Header.Get("Access-Control-Request-Headers"))
			return Resource{Status: http.StatusNoContent, Header: header}, nil
		}
		return Resource{Status: http.StatusOK, Header: header, Body: []byte("Чай пуер")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.HTML, "<p>Чай пуер</p>") || !strings.Contains(out.HTML, "<p>no order</p>") {
		t.Fatalf("вміст з API: %s", out.HTML)
	}
	want := []string{"OPTIONS https://api.example.net/goods https://shop.example ", "GET https://api.example.net/goods https://shop.example uk"}
	if !slices.Equal(calls, want) {
		t.Fatalf("запити %q, очікується %q", calls, want)
	}
}

func TestBrowserAcceptsAddressRewrittenByScript(t *testing.T) {
	endpoint := browserEndpoint(t)
	for name, test := range map[string]struct {
		script string
		lost   bool
	}{
		"фільтр в адресі":  {`history.replaceState(null,'','/catalog?sort=new')`, false},
		"перехід далі":     {`location.href='/other'`, true},
		"перезавантаження": {`location.reload()`, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			page := htmlResource(`<main>Каталог чаю</main><script>setTimeout(()=>{` + test.script + `},50)</script>`)
			opened := 0
			get := func(context.Context, Request) (Resource, error) {
				opened++
				return page, nil
			}
			out, err := Page(ctx, endpoint, "https://example.com/catalog", "SEO-Test", page, 1<<20, get)
			if test.lost != errors.Is(err, errAnotherDocument) || !test.lost && (!strings.Contains(out.HTML, "Каталог чаю") || len(out.Warnings) != 1) {
				t.Fatalf("DOM: error=%v warnings=%q", err, out.Warnings)
			}
			r, err := Measure(ctx, endpoint, "https://example.com/catalog", "SEO-Test", get)
			if test.lost != errors.Is(err, errAnotherDocument) || !test.lost && (r.Status != "completed" || r.LCPMS == nil) {
				t.Fatalf("швидкість: %+v, %v", r, err)
			}
			if opened != 1 {
				t.Fatalf("брокер відкрив документів: %d", opened)
			}
		})
	}
}

func TestPageHeadersKeepOnlyWhatChangesTheResponse(t *testing.T) {
	got := pageHeaders(network.Headers{"Accept": "image/avif", "Origin": "https://example.com", "x-api-key": "public", "User-Agent": "x", "Cookie": "a=b", "Sec-Fetch-Mode": "cors",
		"Range": "bytes=0-1", "If-None-Match": "x", "Bad\nName": "x", "X-Bad": "a\r\nb", "Number": 5})
	if want := (http.Header{"Accept": {"image/avif"}, "Origin": {"https://example.com"}, "X-Api-Key": {"public"}}); !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("заголовки: %v", got)
	}
	if got = pageHeaders(network.Headers{"Accept": "*/*", "X-Huge": strings.Repeat("x", maxPageHeaderBytes)}); len(got) != 1 {
		t.Fatalf("немає межі розміру: %d", len(got))
	}
}
