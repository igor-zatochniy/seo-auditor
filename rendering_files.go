package main

import (
	"context"
	"mime"
	"net/http"
	"strings"
	"sync"

	"github.com/igor-zatochniy/seo-auditor/internal/render"
)

const maxRenderFilesBytes = 48 << 20

// renderFiles тримає скрипти, стилі й шрифти, спільні для сторінок одного аудиту.
// Порівняння HTML → DOM не вимірює швидкість, тож просити в сайту ті самі файли
// для кожної сторінки немає потреби. Лабораторний прохід завантажує все заново.
type renderFiles struct {
	// client завантажує файли відкритої в браузері сторінки.
	client *http.Client
	mu     sync.Mutex
	files  map[renderFileKey]render.Resource
	bytes  int
}

// renderFileKey: на запит з Origin сервер може додати дозвіл CORS, без якого модуль чи шрифт не працює.
type renderFileKey struct{ url, origin string }

type renderFilesKey struct{}

func withRenderFiles(ctx context.Context, client *http.Client) context.Context {
	return context.WithValue(ctx, renderFilesKey{}, &renderFiles{client: client, files: map[renderFileKey]render.Resource{}})
}

// newBrowserClient має власний облік темпу. Одна відкрита сторінка з її файлами — це
// один відвідувач, а не обхід: межа, яку сайт поставив для сторінок, файлів не
// стосується, доки сайт не обмежить і їх. Обережний режим діє для всіх запитів.
func newBrowserClient(cfg Config, pages retryRoundTripper) *http.Client {
	if cfg.AdaptiveConcurrency {
		pages.policies = newHostPolicyManager(cfg.RateLimitInterval, cfg.MaxConcurrentPerHost, DefaultHostStateCacheSize, MaxRetryAfterDelay)
		pages.policies.adaptive = true
	}
	return &http.Client{Transport: &pages, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func renderFilesFrom(ctx context.Context) *renderFiles {
	files, _ := ctx.Value(renderFilesKey{}).(*renderFiles)
	return files
}

func (f *renderFiles) get(request render.Request) (render.Resource, bool) {
	if f == nil || request.Method != http.MethodGet {
		return render.Resource{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	file, ok := f.files[renderFileKey{request.URL, request.Header.Get("Origin")}]
	return file, ok
}

func (f *renderFiles) add(request render.Request, file render.Resource) {
	if f == nil || request.Method != http.MethodGet || !sharedRenderFile(file) {
		return
	}
	key := renderFileKey{request.URL, request.Header.Get("Origin")}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Файли шаблону трапляються вже на перших сторінках, тому витісняти їх не треба.
	if _, seen := f.files[key]; seen || f.bytes+len(file.Body) > maxRenderFilesBytes {
		return
	}
	f.files[key] = file
	f.bytes += len(file.Body)
}

func sharedRenderFile(file render.Resource) bool {
	if file.Status != http.StatusOK || strings.Contains(strings.ToLower(file.Header.Get("Cache-Control")), "no-store") {
		return false
	}
	kind, _, _ := mime.ParseMediaType(file.Header.Get("Content-Type"))
	return kind == "text/css" || strings.HasSuffix(kind, "/javascript") || strings.HasSuffix(kind, "/x-javascript") ||
		strings.HasPrefix(kind, "font/") || strings.HasPrefix(kind, "application/font") || strings.HasPrefix(kind, "application/x-font")
}
