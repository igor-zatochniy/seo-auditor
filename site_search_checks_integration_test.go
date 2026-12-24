//go:build integration

package main

import (
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// checkedSite виконує обхід і повертає знайдені проблеми та стани перевірок.
type checkedSite struct {
	app    *webServer
	id     string
	port   string
	issues map[string]map[string][]string
	checks map[string]auditCheck
}

func auditTestSite(t *testing.T, options siteCrawlOptions, hosts func(port func() string) map[string]http.HandlerFunc, tune ...func(*Config)) checkedSite {
	t.Helper()
	ctx, pool, cfg := webIntegration(t, 90*time.Second)
	loopbackTestDNS(t)
	for _, change := range tune {
		change(&cfg)
	}
	var port string
	port = hostFixture(t, hosts(func() string { return port }))
	if options.RootURL == "" {
		options.RootURL = "http://site.test:PORT/"
	}
	options.RootURL = strings.ReplaceAll(options.RootURL, "PORT", port)
	if options.MaxPages == 0 {
		options.MaxPages = 60
	}
	if options.MaxDepth == 0 {
		options.MaxDepth = 5
	}
	if err := createSiteAuditRun(ctx, pool, &cfg, options); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatalf("аудит завершено з кодом %d", code)
	}
	app := siteApp(t, ctx, pool, cfg)
	app.web.AccessToken = deleteTestToken
	site := checkedSite{app: app, id: cfg.RunID, port: port, checks: map[string]auditCheck{}}
	site.reload(t)
	return site
}

func (s *checkedSite) reload(t *testing.T) {
	t.Helper()
	s.issues = issueRows(t, s.app, s.id)
	response := extensionAPI(t, s.app, http.MethodGet, "/api/audits/"+s.id+"/checks", nil)
	var body struct {
		Totals []auditCheckTotal `json:"totals"`
		Checks []auditCheck      `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK {
		t.Fatalf("checks: HTTP %d %s", response.Code, response.Body.String())
	}
	total := 0
	for _, state := range body.Totals {
		total += state.Count
	}
	if total != len(auditIssues)-1 || len(body.Checks) != total {
		t.Fatalf("станів %d, перевірок %d із %d", total, len(body.Checks), len(auditIssues)-1)
	}
	for _, check := range body.Checks {
		s.checks[check.Key] = check
	}
}

// expect звіряє повний набір адрес: зайва адреса є хибною тривогою.
func (s checkedSite) expect(t *testing.T, key string, want map[string]string) {
	t.Helper()
	for path, evidence := range want {
		rows := s.issues[key][path]
		if len(rows) == 0 || !strings.Contains(strings.Join(rows, "\n"), evidence) {
			t.Errorf("%s %s: очікується «%s», отримано %q", key, path, evidence, rows)
		}
	}
	for path, rows := range s.issues[key] {
		if _, ok := want[path]; !ok {
			t.Errorf("%s: зайвий рядок %s %q", key, path, rows)
		}
	}
}

func (s checkedSite) state(t *testing.T, key, state, detail string) {
	t.Helper()
	if check := s.checks[key]; check.State != state || !strings.Contains(check.Detail, detail) {
		t.Errorf("%s: очікується %s «%s», отримано %+v", key, state, detail, check)
	}
}

// issueLevels повертає пріоритет кожної адреси: він може залежати від сторінки.
func issueLevels(t *testing.T, site checkedSite, key string) map[string]string {
	t.Helper()
	response := extensionAPI(t, site.app, http.MethodGet, "/api/audits/"+site.id+"/export/issues-csv", nil)
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(response.Body.String(), "\ufeff"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	levels := map[string]string{}
	for _, row := range rows {
		if row[6] == key {
			u, _ := url.Parse(row[2])
			levels[u.RequestURI()] = row[0]
		}
	}
	return levels
}

// comparesVersions — запит, який після обходу порівнює версії для комп'ютера й телефона.
func comparesVersions(r *http.Request) bool {
	return strings.HasPrefix(r.UserAgent(), "Mozilla/")
}

func testSitemap(w http.ResponseWriter, addresses ...string) {
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>`+strings.Join(addresses, "</loc></url><url><loc>")+`</loc></url></urlset>`)
}

func TestSitemapErrorsExplainEveryWrongAddress(t *testing.T) {
	site := auditTestSite(t, siteCrawlOptions{UseSitemaps: true}, func(port func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			base := "http://site.test:" + port()
			switch r.URL.Path {
			case "/robots.txt":
				_, _ = io.WriteString(w, "User-agent: *\nAllow: /\n\nUser-agent: Googlebot\nDisallow: /secret\n")
			case "/sitemap.xml":
				testSitemap(w, base+"/", base+"/ok", base+"/moved", base+"/temporary", base+"/gone", base+"/broken", base+"/noindex", base+"/header-noindex",
					base+"/secret", base+"/copy", base+"/header-copy", base+"/all-wrong", "https://site.test:"+port()+"/ok", "http://www.site.test:"+port()+"/ok", "http://www.site.test:"+port()+"/two", "http://other.test/")
			case "/", "/ok", "/secret", "/linked-noindex":
				htmlPage(w, "<title>Сторінка</title>"+map[bool]string{true: `<meta name="robots" content="noindex">`}[r.URL.Path == "/linked-noindex"], `<a href="/linked-noindex">x</a>`)
			case "/moved":
				http.Redirect(w, r, "/ok", http.StatusMovedPermanently)
			case "/temporary":
				http.Redirect(w, r, "/ok", http.StatusTemporaryRedirect)
			case "/broken":
				w.WriteHeader(http.StatusServiceUnavailable - 1)
			case "/noindex":
				htmlPage(w, `<title>x</title><meta name="robots" content="noindex">`, "x")
			case "/header-noindex":
				w.Header().Set("X-Robots-Tag", "none")
				htmlPage(w, "<title>x</title>", "x")
			case "/copy":
				htmlPage(w, `<title>x</title><link rel="canonical" href="`+base+`/ok">`, "x")
			case "/header-copy":
				w.Header().Set("Link", `<`+base+`/ok>; rel="canonical"`)
				htmlPage(w, `<title>x</title>`, "x")
			case "/all-wrong":
				htmlPage(w, `<title>x</title><meta name="robots" content="noindex"><link rel="canonical" href="`+base+`/ok">`, "x")
			default:
				http.NotFound(w, r)
			}
		}}
	})
	site.expect(t, "sitemap_errors", map[string]string{
		"site.test/moved": "Перенаправляє (301) на", "site.test/temporary": "Перенаправляє (307)", "site.test/gone": "HTTP 404", "site.test/broken": "HTTP 502",
		"site.test/noindex": "noindex", "site.test/header-noindex": "noindex", "site.test/secret": "Disallow: /secret",
		"site.test/copy": "/ok", "site.test/header-copy": "/ok", "site.test/all-wrong": "/ok",
		"site.test/ok": "Адрес у sitemap, що починаються з https://site.test", "www.site.test/ok": "http://www.site.test:" + site.port + ": 2",
	})
	if rows := strings.Join(site.issues["sitemap_errors"]["site.test/all-wrong"], ""); !strings.Contains(rows, "noindex") || !strings.Contains(rows, "Canonical") {
		t.Errorf("для сторінки потрібні обидві причини: %s", rows)
	}
	site.state(t, "sitemap_errors", checkFailed, "Помилкових адрес: 10 із 12 перевірених у sitemap (83,3%). Адрес з іншим протоколом або www: 3.")
}

func TestSitemapCheckNeedsData(t *testing.T) {
	handler := func(entries int, present bool) func(func() string) map[string]http.HandlerFunc {
		return func(port func() string) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/robots.txt" || r.URL.Path == "/sitemap.xml" && !present:
					http.NotFound(w, r)
				case r.URL.Path == "/sitemap.xml":
					var list []string
					for i := range entries {
						list = append(list, "http://site.test:"+port()+"/p"+string(rune('a'+i)))
					}
					testSitemap(w, list...)
				default:
					htmlPage(w, "<title>Сторінка</title>", "x")
				}
			}}
		}
	}
	t.Run("немає sitemap", func(t *testing.T) {
		auditTestSite(t, siteCrawlOptions{UseSitemaps: true}, handler(0, false)).state(t, "sitemap_errors", checkInsufficient, "Sitemap не знайдено")
	})
	t.Run("вимкнено", func(t *testing.T) {
		auditTestSite(t, siteCrawlOptions{}, handler(3, true)).state(t, "sitemap_errors", checkInsufficient, "вимкнено")
	})
	t.Run("ліміт", func(t *testing.T) {
		auditTestSite(t, siteCrawlOptions{UseSitemaps: true, MaxPages: 3}, handler(8, true)).state(t, "sitemap_errors", checkInsufficient, "Перевірено адрес sitemap: 2 із 8")
	})
	t.Run("справний", func(t *testing.T) {
		site := auditTestSite(t, siteCrawlOptions{UseSitemaps: true}, handler(8, true))
		site.expect(t, "sitemap_errors", nil)
		site.state(t, "sitemap_errors", checkPassed, "Помилкових адрес: 0 із 8 перевірених у sitemap (0%).")
	})
}

func TestGooglebotOnlyBlocksAreCritical(t *testing.T) {
	blocked := func(rules string) checkedSite {
		return auditTestSite(t, siteCrawlOptions{UseSitemaps: true}, func(func() string) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
				switch path := r.URL.Path; {
				case path == "/robots.txt":
					_, _ = io.WriteString(w, rules)
				case path == "/cat/hidden":
					htmlPage(w, `<title>x</title><meta name="robots" content="noindex">`, "x")
				case path == "/", path == "/about", strings.HasPrefix(path, "/cat"), strings.HasPrefix(path, "/cart"):
					htmlPage(w, "<title>x</title>", `<a href="/about">a</a><a href="/cat/1">1</a><a href="/cat/2">2</a><a href="/cat/hidden">3</a><a href="/cart">4</a>`)
				default:
					http.NotFound(w, r)
				}
			}}
		})
	}
	site := blocked("User-agent: *\nDisallow: /cart\n\nUser-agent: Googlebot\nDisallow: /cat\nAllow: /cat/2\n")
	site.expect(t, "googlebot_blocked", map[string]string{"site.test/cat/1": "Disallow: /cat", "site.test/cat/hidden": "noindex"})
	site.state(t, "googlebot_blocked", checkFailed, "Закрито сторінок: 2 із 5. Розділи: /cat — 2 із 3.")
	if level := issueLevels(t, site, "googlebot_blocked"); level["/cat/1"] != "Критичний" || level["/cat/hidden"] != "Низький" {
		t.Errorf("пріоритети: %v", level)
	}
	site = blocked("User-agent: Googlebot\nDisallow: /\n\nUser-agent: *\nAllow: /\n")
	site.state(t, "googlebot_blocked", checkFailed, "закрито весь перевірений сайт: сторінок 6")
	if len(site.issues["googlebot_blocked"]) != 6 || !strings.Contains(strings.Join(site.issues["googlebot_blocked"]["site.test/"], ""), "Головна") {
		t.Errorf("закритий сайт: %v", site.issues["googlebot_blocked"])
	}
	// Загальна заборона стосується й аудитора: він цю сторінку не відкриває.
	site = blocked("User-agent: *\nDisallow: /cart\n")
	site.expect(t, "googlebot_blocked", nil)
	site.state(t, "googlebot_blocked", checkPassed, "")
}

func TestRedirectChainsShowTheWholeRoute(t *testing.T) {
	redirects := map[string]struct {
		code int
		to   string
	}{
		"/one": {301, "/final"}, "/a": {301, "/b"}, "/b": {302, "/c"}, "/c": {308, "/final"}, "/side": {301, "/c"},
		"/dead1": {301, "/dead2"}, "/dead2": {301, "/gone"}, "/short-dead": {301, "/crash"},
		"/loop1": {301, "/loop2"}, "/loop2": {301, "/loop1"}, "/self": {301, "/self"}, "/into-loop": {302, "/ring1"}, "/ring1": {301, "/ring2"}, "/ring2": {301, "/ring1"},
		"/out1": {301, "/out2"}, "/out2": {301, "http://elsewhere.test/page"}, "/out": {301, "http://elsewhere.test/"},
	}
	site := auditTestSite(t, siteCrawlOptions{MaxDepth: 9}, func(func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			if next, ok := redirects[r.URL.Path]; ok {
				http.Redirect(w, r, next.to, next.code)
				return
			}
			switch r.URL.Path {
			case "/":
				links := ""
				for path := range redirects {
					links += `<a href="` + path + `">x</a>`
				}
				htmlPage(w, "<title>x</title>", links)
			case "/final":
				htmlPage(w, "<title>x</title>", "x")
			case "/crash":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				http.NotFound(w, r)
			}
		}}
	})
	site.expect(t, "redirect_chain", map[string]string{
		"site.test/a": "Переходів: 3", "site.test/side": "Переходів: 2", "site.test/dead1": "Кінцева відповідь: HTTP 404", "site.test/short-dead": "Кінцева відповідь: HTTP 500",
		"site.test/self": "Петля", "site.test/into-loop": "Петля", "site.test/out1": "elsewhere.test/page (не перевірено)",
		loopEntry(site): "Петля",
	})
	base := "http://site.test:" + site.port
	if rows := strings.Join(site.issues["redirect_chain"]["site.test/a"], ""); !strings.Contains(rows, base+"/a (301) → "+base+"/b (302) → "+base+"/c (308) → "+base+"/final (200)") || !strings.Contains(rows, "Тимчасових редиректів у маршруті: 1") {
		t.Errorf("повний маршрут: %s", rows)
	}
	levels := issueLevels(t, site, "redirect_chain")
	for path, want := range map[string]string{"/a": "Високий", "/side": "Високий", "/out1": "Високий", "/dead1": "Критичний", "/short-dead": "Критичний", "/self": "Критичний", "/into-loop": "Критичний"} {
		if levels[path] != want {
			t.Errorf("%s: пріоритет %q, очікується %q", path, levels[path], want)
		}
	}
	site.state(t, "redirect_chain", checkFailed, "Петель: 3. Редиректів на помилку: 2. Ланцюжків: 3. Найдовший маршрут — переходів: 3.")
}

// loopEntry: петля без входу потрапляє у звіт один раз — з адреси, знайденої першою.
func loopEntry(site checkedSite) string {
	if len(site.issues["redirect_chain"]["site.test/loop1"]) > 0 {
		return "site.test/loop1"
	}
	return "site.test/loop2"
}

func TestSnippetRestrictionsSeparateFullAndPartial(t *testing.T) {
	site := auditTestSite(t, siteCrawlOptions{}, func(func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			robots := func(value string) string {
				return `<title>x</title><meta name="robots" content="` + value + `">`
			}
			switch r.URL.Path {
			case "/":
				htmlPage(w, "<title>x</title>", `<a href="/meta">1</a><a href="/google">1</a><a href="/zero">1</a><a href="/header">1</a><a href="/other-bot">1</a><a href="/short">1</a><a href="/long">1</a><a href="/banner">1</a><a href="/half">1</a><a href="/whole">1</a><a href="/closed">1</a><a href="/copy">1</a>`)
			case "/meta":
				htmlPage(w, robots("index, NoSnippet"), "текст")
			case "/google":
				htmlPage(w, `<title>x</title><meta name="googlebot" content="nosnippet">`, "текст")
			case "/zero":
				htmlPage(w, robots("max-snippet:0"), "текст")
			case "/header":
				w.Header().Set("X-Robots-Tag", "googlebot: nosnippet")
				htmlPage(w, "<title>x</title>", "текст")
			case "/other-bot":
				w.Header().Set("X-Robots-Tag", "bingbot: nosnippet")
				htmlPage(w, "<title>x</title>", "текст")
			case "/short":
				htmlPage(w, robots("max-snippet:20"), "текст")
			case "/long":
				htmlPage(w, robots("max-snippet:-1, max-image-preview:large"), "текст")
			case "/banner":
				htmlPage(w, "<title>x</title>", `<div data-nosnippet>`+words("cookie", 10)+`</div>`+words("текст", 200))
			case "/half":
				htmlPage(w, "<title>x</title>", `<section data-nosnippet><div><section>`+words("a", 40)+`</section></div>`+words("b", 40)+`</section>`+words("c", 80))
			case "/whole":
				htmlPage(w, "<title>x</title>", `<div data-nosnippet><div>`+words("a", 100)+`</div></div> кінець`)
			case "/closed":
				htmlPage(w, robots("noindex, nosnippet"), "текст")
			case "/copy":
				htmlPage(w, robots("nosnippet")+`<link rel="canonical" href="/">`, "текст")
			default:
				http.NotFound(w, r)
			}
		}}
	})
	site.expect(t, "snippet_blocked", map[string]string{
		"site.test/meta": "meta robots: ", "site.test/google": "Повна заборона", "site.test/zero": "max-snippet:0", "site.test/header": "HTTP-заголовок X-Robots-Tag: googlebot: nosnippet",
		"site.test/short": "символів: 20", "site.test/half": "80 із 160 слів", "site.test/whole": "100 із 101 слів",
	})
	levels := issueLevels(t, site, "snippet_blocked")
	for path, want := range map[string]string{"/meta": "Середній", "/header": "Середній", "/whole": "Середній", "/short": "Низький", "/half": "Низький"} {
		if levels[path] != want {
			t.Errorf("%s: пріоритет %q, очікується %q", path, levels[path], want)
		}
	}
	site.state(t, "snippet_blocked", checkFailed, "Повна заборона: 5. Часткове обмеження: 2. Сторінок, де закрито лише невеликий фрагмент (це не помилка): 1.")
}

func TestAISearchBotsAreSeparateFromTrainingBots(t *testing.T) {
	audit := func(rules string) checkedSite {
		return auditTestSite(t, siteCrawlOptions{}, func(func() string) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
				switch path := r.URL.Path; {
				case path == "/robots.txt":
					_, _ = io.WriteString(w, rules)
				case path == "/blog/closed":
					htmlPage(w, `<title>x</title><meta name="robots" content="noindex">`, "x")
				default:
					htmlPage(w, "<title>x</title>", `<a href="/blog/1">a</a><a href="/blog/2">a</a><a href="/blog/closed">a</a><a href="/shop/1">a</a><a href="/cart">a</a>`)
				}
			}}
		})
	}
	site := audit("User-agent: *\nDisallow: /cart\n\nUser-agent: OAI-SearchBot\nDisallow: /\n\nUser-agent: PerplexityBot\nDisallow: /blog/\n\nUser-agent: GPTBot\nUser-agent: ClaudeBot\nDisallow: /\n")
	rows := strings.Join(site.issues["ai_search_blocked"]["site.test/robots.txt"], "\n")
	if len(site.issues["ai_search_blocked"]) != 1 || len(site.issues["ai_search_blocked"]["site.test/robots.txt"]) != 2 {
		t.Fatalf("очікується рядок на кожного бота: %v", site.issues["ai_search_blocked"])
	}
	for _, want := range []string{"OAI-SearchBot: пошук у ChatGPT", "Закрито сторінок: 4 із 4 — увесь перевірений сайт", "Disallow: / (сторінок: 4)",
		"PerplexityBot: пошук Perplexity", "Закрито сторінок: 2 із 4", "Disallow: /blog/ (сторінок: 2)", "Розділи: /blog — 2 із 2"} {
		if !strings.Contains(rows, want) {
			t.Errorf("немає «%s» у %s", want, rows)
		}
	}
	site.state(t, "ai_search_blocked", checkFailed, "Обмежено: OAI-SearchBot, PerplexityBot. Доступ до всіх перевірених сторінок мають: Claude-SearchBot, Googlebot. Окремо закрито ботів для навчання моделей: GPTBot, ClaudeBot. На пошук це не впливає.")
	site = audit("User-agent: GPTBot\nDisallow: /\n\nUser-agent: Google-Extended\nDisallow: /\n")
	site.expect(t, "ai_search_blocked", nil)
	site.state(t, "ai_search_blocked", checkPassed, "GPTBot")
	if check := site.checks["googlebot_blocked"]; check.State != checkPassed {
		t.Errorf("Google-Extended не керує пошуком: %+v", check)
	}
}

func TestMarkupChecksReachTheReport(t *testing.T) {
	site := auditTestSite(t, siteCrawlOptions{}, func(port func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			items := func(from, to int) (links string) {
				for i := from; i < to; i++ {
					links += `<a href="/tea/` + string(rune('a'+i)) + `">Чай</a>`
				}
				return links + `<a href="/">Головна</a><a href="/list/">1</a><a href="/list/page/2/">2</a><a href="/list/page/3/">3</a>`
			}
			first := `<title>Список</title><link rel="canonical" href="/list/">`
			switch path := r.URL.RequestURI(); {
			case path == "/":
				htmlPage(w, "<title>x</title>", `<a href="/two">1</a><a href="/same">1</a><a href="/broken">1</a><a href="/harmless">1</a><a href="/list/">1</a><a href="/ignored/?page=2">1</a><a href="/lost/?page=2">1</a><a href="/good/?page=2">1</a>`)
			case path == "/two":
				htmlPage(w, `<title>x</title><link rel="canonical" href="/two"><link rel="canonical" href="/?token=fixture">`, "x")
			case path == "/same":
				htmlPage(w, `<title>x</title><link rel="canonical" href="/same"><link rel="canonical" href="http://site.test:`+port()+`/same">`, "x")
			case path == "/broken":
				htmlPage(w, `<div id="promo"></div><title>x</title><link rel="canonical" href="/broken">`, "x")
			case path == "/harmless":
				htmlPage(w, `<title>x</title><link rel="canonical" href="/harmless"><img src="/pixel.gif">`, "x")
			case path == "/list/":
				htmlPage(w, first, items(0, 3))
			case path == "/list/page/2/":
				htmlPage(w, first, items(3, 6))
			case path == "/list/page/3/":
				htmlPage(w, first, items(6, 7))
			case strings.HasPrefix(path, "/ignored/"): // сервер ігнорує номер сторінки
				htmlPage(w, `<title>x</title><link rel="canonical" href="/ignored/">`, `<a href="/ignored/">1</a><a href="/tea/a">x</a>`)
			case strings.HasPrefix(path, "/lost/"):
				if r.URL.RawQuery == "" {
					http.NotFound(w, r)
					return
				}
				htmlPage(w, `<title>x</title><link rel="canonical" href="/lost/">`, `<a href="/tea/a">x</a>`)
			case strings.HasPrefix(path, "/good/"):
				htmlPage(w, `<title>x</title><link rel="canonical" href="/good/?page=2">`, `<a href="/tea/b">x</a>`)
			case strings.HasPrefix(path, "/tea/"):
				htmlPage(w, "<title>x</title>", "x")
			default:
				http.NotFound(w, r)
			}
		}}
	})
	base := "http://site.test:" + site.port
	site.expect(t, "canonical_multiple", map[string]string{"site.test/two": "Різні адреси:\n" + base + "/two\n" + base + "/?token=%5BREDACTED%5D", "site.test/same": "Однакова адреса повторюється, разів: 2."})
	site.expect(t, "head_broken", map[string]string{"site.test/broken": "Рядок 1: <div>\nПід загрозою, бо стоять нижче: Title, Canonical", "site.test/harmless": "<img>"})
	site.state(t, "head_broken", checkFailed, "Сторінок: 2, із них важливі теги під загрозою на 1.")
	site.expect(t, "pagination_canonical", map[string]string{"site.test/list/page/2/": "Посилань, яких немає на першій сторінці: 3. Наприклад: " + base + "/tea/d", "site.test/list/page/3/": "першій сторінці: 1", "site.test/lost/?page=2": "не вдалося"})
	site.state(t, "pagination_canonical", checkFailed, "Сторінок пагінації перевірено: 5, із canonical на першу: 3.")
	for key, want := range map[string]map[string]string{
		"canonical_multiple":   {"/same": "Низький"},
		"head_broken":          {"/broken": "Високий", "/harmless": "Низький"},
		"pagination_canonical": {"/list/page/2/": "Високий", "/lost/?page=2": "Середній"},
	} {
		levels := issueLevels(t, site, key)
		for path, level := range want {
			if levels[path] != level {
				t.Errorf("%s %s: пріоритет %q, очікується %q", key, path, levels[path], level)
			}
		}
	}
}

func TestSiteProbesReachTheReport(t *testing.T) {
	shop := func(unknown http.HandlerFunc, www http.HandlerFunc) checkedSite {
		handler := func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			switch {
			case path == "/robots.txt":
				_, _ = io.WriteString(w, "User-agent: *\nDisallow: /private/\n")
			case path == "/":
				links := `<a href="/private/1">x</a><a href="/old">x</a>`
				for i := range 5 {
					links += `<a href="/tea/` + string(rune('a'+i)) + `">Чай</a>`
				}
				htmlPage(w, "<title>Магазин</title>", links+words("головна", 60))
			case len(path) == len("/tea/a") && strings.HasPrefix(path, "/tea/"):
				htmlPage(w, "<title>Чай "+path+"</title>", words("чай"+path[5:], 60))
			default:
				unknown(w, r)
			}
		}
		return auditTestSite(t, siteCrawlOptions{RootURL: "http://chai.test:PORT/"}, func(func() string) map[string]http.HandlerFunc {
			hosts := map[string]http.HandlerFunc{"chai.test": handler, "www.chai.test": www}
			if www == nil {
				hosts["www.chai.test"] = handler
			}
			return hosts
		})
	}
	t.Run("справний", func(t *testing.T) {
		site := shop(http.NotFound, func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := strings.Cut(strings.TrimPrefix(r.Host, "www."), "/")
			http.Redirect(w, r, "http://"+host+r.URL.RequestURI(), http.StatusMovedPermanently)
		})
		site.expect(t, "unknown_url_ok", nil)
		site.state(t, "unknown_url_ok", checkPassed, "Перевірено місць на сайті: 2, помилково відповідають: 0.")
		site.expect(t, "host_variants", nil)
		site.state(t, "host_variants", checkPassed, "Правильно перенаправляють: 1, з помилками: 0.")
	})
	t.Run("помилки", func(t *testing.T) {
		site := shop(func(w http.ResponseWriter, r *http.Request) {
			htmlPage(w, "<title>Сторінку не знайдено</title>", words("меню", 40))
		}, nil)
		rows := site.issues["unknown_url_ok"]
		if len(rows) != 2 || !strings.Contains(strings.Join(rows["chai.test"+firstUnknown(rows, "/tea/")], ""), "Розділ: /tea/") {
			t.Fatalf("вигадані адреси: %v", rows)
		}
		site.state(t, "unknown_url_ok", checkFailed, "Перевірено місць на сайті: 2, помилково відповідають: 2.")
		site.expect(t, "host_variants", map[string]string{"www.chai.test/": "повна копія сайту"})
		site.state(t, "host_variants", checkFailed, "Основна версія: http://chai.test:"+site.port+". Правильно перенаправляють: 0, з помилками: 1.")
	})
	t.Run("список адрес", func(t *testing.T) {
		facts := &checkFacts{Results: 3, Pages: 3}
		if reason := facts.missing(needHosts | ownScope); !strings.Contains(reason, "Потрібен обхід сайту") {
			t.Fatal(reason)
		}
	})
}

func firstUnknown(rows map[string][]string, section string) string {
	for path := range rows {
		if at := strings.Index(path, section); at >= 0 {
			return path[at:]
		}
	}
	return ""
}

func TestRenderingJavascriptIndexingChanges(t *testing.T) {
	endpoint := os.Getenv("RENDER_TEST_BROWSER_URL")
	if endpoint == "" {
		t.Skip("RENDER_TEST_BROWSER_URL не налаштовано")
	}
	script := func(code string) string { return `<p>` + words("текст", 40) + `</p><script>` + code + `</script>` }
	robots := `document.querySelector('meta[name=robots]')`
	site := auditTestSite(t, siteCrawlOptions{}, func(func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				htmlPage(w, "<title>x</title>", `<a href="/removes">1</a><a href="/adds">1</a><a href="/canonical">1</a><a href="/own-canonical">1</a><a href="/static">1</a>`)
			case "/removes":
				htmlPage(w, `<title>x</title><meta name="robots" content="noindex">`, script(robots+`.content='index, follow'`))
			case "/adds":
				htmlPage(w, `<title>x</title>`, script(`document.head.insertAdjacentHTML('beforeend','<meta name="robots" content="noindex">')`))
			case "/canonical":
				htmlPage(w, `<title>x</title><link rel="canonical" href="/canonical">`, script(`document.querySelector('link[rel=canonical]').href='/other'`))
			case "/own-canonical":
				htmlPage(w, `<title>x</title>`, script(`document.head.insertAdjacentHTML('beforeend','<link rel="canonical" href="'+location.href+'">')`))
			case "/static":
				htmlPage(w, `<title>x</title><meta name="robots" content="noindex">`, script(`document.title='Інший'`))
			default:
				http.NotFound(w, r)
			}
		}}
	}, func(cfg *Config) { cfg.RenderJavaScript, cfg.RenderBrowserURL = true, endpoint })
	site.expect(t, "javascript_indexing", map[string]string{
		"site.test/removes": "намагається його прибрати", "site.test/adds": "JavaScript додає noindex", "site.test/canonical": "JavaScript змінює canonical",
	})
	site.state(t, "javascript_indexing", checkFailed, "Прибирає noindex: 1. Додає noindex: 1. Змінює canonical: 1. Інші заборони: 0.")
}

func TestLostSearchTrafficIsSortedByClicks(t *testing.T) {
	var hits sync.Map
	site := auditTestSite(t, siteCrawlOptions{}, func(port func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			hits.Store(r.URL.Path, true)
			switch r.URL.Path {
			case "/robots.txt":
				_, _ = io.WriteString(w, "User-agent: *\nDisallow: /private\n\nUser-agent: Googlebot\nDisallow: /secret\n")
			case "/":
				htmlPage(w, "<title>Головна</title>", `<a href="/ok">1</a><a href="/noindex">1</a><a href="/moved">1</a>`)
			case "/ok", "/ok2", "/secret":
				htmlPage(w, "<title>x</title>", "x")
			case "/noindex", "/hidden":
				htmlPage(w, `<title>x</title><meta name="robots" content="noindex">`, "x")
			case "/moved":
				http.Redirect(w, r, "/ok", http.StatusMovedPermanently)
			case "/to-home":
				http.Redirect(w, r, "/", http.StatusFound)
			case "/to-gone":
				http.Redirect(w, r, "/gone", http.StatusMovedPermanently)
			case "/error":
				w.WriteHeader(http.StatusBadGateway)
			default:
				http.NotFound(w, r)
			}
		}}
	})
	site.state(t, "traffic_loss", checkInsufficient, "Завантажте CSV «Сторінки»")
	base := "http://site.test:" + site.port
	csvFile := "Найпопулярніші сторінки,Кліки,Покази,CTR,Позиція\n"
	for path, clicks := range map[string]string{"/": "5000", "/ok": "\"1 200\"", "/ok2": "7", "/noindex": "300", "/moved": "40", "/secret": "90", "/hidden": "80", "/to-home": "70", "/to-gone": "60", "/error": "50", "/gone": "\"12,500\"", "/never-clicked": "0", "/private/a": "3"} {
		csvFile += base + path + "," + clicks + ",20000,1%,3.4\n"
	}
	csvFile += "http://www.site.test:" + site.port + "/old,9,10,1%,1\n"
	response := extensionAPI(t, site.app, http.MethodPost, "/api/audits/"+site.id+"/coverage/gsc", map[string]any{"id": newWebRunID(), "csv": csvFile})
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), `"skipped":1`) {
		t.Fatalf("імпорт: %d %s", response.Code, response.Body.String())
	}
	site.reload(t)
	// Знайдені обходом сторінки оцінено одразу, решту — після повторного аудиту.
	site.expect(t, "traffic_loss", map[string]string{"site.test/noindex": "Кліків: 300, показів: 20\u00a0000\nЗакрита від індексації", "site.test/moved": "Перенаправляє на іншу адресу"})
	site.state(t, "traffic_loss", checkFailed, "Ще не перевірено: 8.")

	id, err := site.app.manager.start(t.Context(), nil, "", siteCrawlOptions{RootURL: base + "/", MaxPages: 60, MaxDepth: 5})
	if err != nil {
		t.Fatal(err)
	}
	waitManager(t, t.Context(), site.app.manager)
	site.id = id
	site.reload(t)
	site.expect(t, "traffic_loss", map[string]string{
		"site.test/gone": "Кліків: 12\u00a0500, показів: 20\u00a0000\nСторінка не відкривається: HTTP 404", "site.test/noindex": "noindex", "site.test/hidden": "noindex",
		"site.test/secret": "Disallow: /secret", "site.test/moved": "/moved (301) → " + base + "/ok (200)", "site.test/to-home": "Перенаправляє на головну",
		"site.test/to-gone": "Перенаправляє на помилку", "site.test/error": "HTTP 502",
	})
	levels := issueLevels(t, site, "traffic_loss")
	for path, want := range map[string]string{"/gone": "Критичний", "/secret": "Критичний", "/to-gone": "Критичний", "/to-home": "Високий", "/moved": "Середній"} {
		if levels[path] != want {
			t.Errorf("%s: пріоритет %q, очікується %q", path, levels[path], want)
		}
	}
	site.state(t, "traffic_loss", checkFailed, "Сторінок із кліками: 12, під загрозою: 8. Це 13\u00a0190 із 19\u00a0400 кліків (68%).")
	site.state(t, "traffic_loss", checkFailed, "Ще не перевірено: 1.")
	if _, asked := hits.Load("/never-clicked"); asked {
		t.Error("сторінку без кліків перевіряти не потрібно")
	}
	if _, asked := hits.Load("/private/a"); asked {
		t.Error("запит порушив robots.txt")
	}
	response = extensionAPI(t, site.app, http.MethodGet, "/api/audits/"+site.id+"/export/issues-csv", nil)
	if body := response.Body.String(); strings.Index(body, base+"/gone,404,\"Кліків") > strings.Index(body, base+"/noindex,200,\"Кліків") || !strings.Contains(body, base+"/gone,404,\"Кліків") {
		t.Error("рядки не відсортовано за кліками")
	}
}

func TestMobileVersionIsComparedWithDesktop(t *testing.T) {
	audit := func(cloaked bool) checkedSite {
		return auditTestSite(t, siteCrawlOptions{}, func(func() string) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
				phone := cloaked && strings.Contains(r.UserAgent(), "Mobile")
				switch r.URL.Path {
				case "/":
					htmlPage(w, "<title>x</title>", `<a href="/tea">1</a><a href="/about">1</a>`)
				case "/about":
					htmlPage(w, "<title>x</title>", words("слово", 80))
				case "/tea":
					if phone {
						htmlPage(w, `<title>x</title><meta name="robots" content="noindex">`, "<h1>Чай</h1>"+words("слово", 10))
						return
					}
					htmlPage(w, "<title>x</title>", "<h1>Чай</h1>"+words("слово", 80))
				default:
					http.NotFound(w, r)
				}
			}}
		})
	}
	site := audit(true)
	site.expect(t, "mobile_differs", map[string]string{"site.test/tea": "Різні заборони robots. Комп'ютер: немає. Телефон: noindex.\nРізний основний текст."})
	site.state(t, "mobile_differs", checkFailed, "Порівняно сторінок із різних розділів: 3, відрізняються: 1.")
	site = audit(false)
	site.expect(t, "mobile_differs", nil)
	site.state(t, "mobile_differs", checkPassed, "Порівняно сторінок із різних розділів: 3, відрізняються: 0.")
}
