package render

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// cleanupTimeout обмежує закриття вкладки, навіть якщо Chromium уже не відповідає.
const cleanupTimeout = 3 * time.Second

// browserSession — окрема вкладка в окремому профілі спільного Chromium. Вона не
// залежить від скасування запиту: обірване з'єднання лишило б вкладку відкритою, а
// за кілька десятків таких вкладок Chromium перестає відповідати.
type browserSession struct {
	endpoint, address string
	tab               context.Context
	limited           atomic.Bool
	targets           []string
	closers           []func()
}

var errConnectionLost = errors.New("з'єднання з Chromium обірвано")

func openSession(ctx context.Context, endpoint string) (*browserSession, error) {
	address, err := debuggerURL(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	s := &browserSession{endpoint: endpoint, address: address}
	base, stop := context.WithCancel(context.WithoutCancel(ctx))
	s.closers = append(s.closers, stop)
	// Без власної вкладки chromedp приєднався б до першої-ліпшої, зокрема до чужої завислої.
	first, err := createTarget(ctx, endpoint)
	if err != nil {
		stop()
		return nil, err
	}
	s.targets = append(s.targets, first)
	allocator, closeAllocator := chromedp.NewRemoteAllocator(base, address)
	s.closers = append(s.closers, closeAllocator)
	root, closeRoot := chromedp.NewContext(allocator, chromedp.WithTargetID(target.ID(first)), chromedp.WithErrorf(func(string, ...any) {}),
		chromedp.WithBrowserOption(chromedp.WithTransportDialer(func(dialCtx context.Context, endpoint string) (chromedp.Transport, error) {
			return dialBoundedCDP(dialCtx, base, endpoint, func() { s.limited.Store(true) })
		})))
	s.closers = append(s.closers, closeRoot)
	// Перший Run запускає фонові цикли chromedp, тож має йти з контекстом сесії.
	abort := context.AfterFunc(ctx, stop)
	if err = chromedp.Run(root); err == nil {
		err = s.openTab(root)
	}
	if !abort() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		s.close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("підключення до Chromium: %w", err)
	}
	return s, nil
}

// openTab відкриває сторінку в окремому профілі. Повний Chrome, на відміну від
// chrome-headless-shell, не створює вікно для нового профілю, доки про це не попросити.
func (s *browserSession) openTab(root context.Context) error {
	browser := cdp.WithExecutor(root, chromedp.FromContext(root).Browser)
	profile, err := target.CreateBrowserContext().WithDisposeOnDetach(true).Do(browser)
	if err != nil {
		return err
	}
	s.closers = append(s.closers, func() { _ = target.DisposeBrowserContext(profile).Do(browser) })
	id, err := target.CreateTarget("about:blank").WithBrowserContextID(profile).WithNewWindow(true).Do(browser)
	if err != nil {
		return err
	}
	s.targets = append(s.targets, string(id))
	tab, closeTab := chromedp.NewContext(root, chromedp.WithTargetID(id))
	s.closers = append(s.closers, closeTab)
	s.tab = tab
	return chromedp.Run(tab)
}

// run виконує команди з обмеженням ctx, але не закриває вкладку, коли він завершиться.
func (s *browserSession) run(ctx context.Context, tab context.Context, actions ...chromedp.Action) error {
	command, cancel := context.WithCancel(tab)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	err := chromedp.Run(command, actions...)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (s *browserSession) close() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := len(s.closers) - 1; i >= 0; i-- {
			s.closers[i]()
		}
	}()
	select {
	case <-done:
	case <-time.After(cleanupTimeout):
	}
	// Після обриву CDP вкладки закриває вже сам HTTP-інтерфейс Chromium.
	for _, id := range s.targets {
		closeTarget(s.endpoint, id)
	}
}

func debuggerRequest(ctx context.Context, method, endpoint, path, query string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	u.Path, u.RawQuery = path, query
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return "", err
	}
	// CDP приймає лише IP/localhost у Host; TCP-адреса лишається налаштованим сервісом.
	req.Host = "localhost"
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("браузер Chromium повернув HTTP %d", resp.StatusCode)
	}
	return string(body), err
}

func createTarget(ctx context.Context, endpoint string) (string, error) {
	body, err := debuggerRequest(ctx, http.MethodPut, endpoint, "/json/new", "about:blank")
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("підключення до Chromium: %w", err)
	}
	_, rest, found := strings.Cut(body, `"id"`)
	parts := strings.SplitN(rest, `"`, 3)
	if !found || len(parts) < 3 || parts[1] == "" {
		return "", errors.New("браузер Chromium не створив вкладку")
	}
	return parts[1], nil
}

func closeTarget(endpoint, id string) {
	_, _ = debuggerRequest(context.Background(), http.MethodGet, endpoint, "/json/close/"+url.PathEscape(id), "")
}

// loadBudget спливає за 8 секунд до кінця бюджету сторінки: цього досить, щоб зняти DOM.
func loadBudget(ctx context.Context) <-chan time.Time {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 10*time.Second {
		return nil
	}
	return time.After(time.Until(deadline) - 8*time.Second)
}

func contextError(ctx, work context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return work.Err()
}
