//go:build integration

package main

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"
)

func allowPrivateExternals(t *testing.T) {
	t.Helper()
	externalPrivateTargets = true
	t.Cleanup(func() { externalPrivateTargets = false })
}

func issueRows(t *testing.T, app *webServer, id string) map[string]map[string][]string {
	t.Helper()
	response := extensionAPI(t, app, http.MethodGet, "/api/audits/"+id+"/export/issues-csv", nil)
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(response.Body.String(), "\ufeff"))).ReadAll()
	if response.Code != http.StatusOK || err != nil {
		t.Fatalf("issues: HTTP %d %v", response.Code, err)
	}
	found := map[string]map[string][]string{}
	for _, row := range rows[1:] {
		u, _ := url.Parse(row[2])
		path := u.Host[:strings.IndexByte(u.Host+":", ':')] + u.RequestURI()
		if found[row[6]] == nil {
			found[row[6]] = map[string][]string{}
		}
		found[row[6]][path] = append(found[row[6]][path], row[3]+"|"+row[4])
	}
	return found
}

func words(prefix string, count int) string {
	var b strings.Builder
	for i := range count {
		fmt.Fprintf(&b, "%s%d ", prefix, i)
	}
	return b.String()
}

func TestSiteAuditReportsNewChecks(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	allowPrivateExternals(t)
	var port string
	var headRequests, blocked atomic.Int32
	menu := `<nav><a href="/">Головна</a><a href="/gone">Політика</a><a href="/old">Стара</a><a href="/price.xlsx">Прайс</a><a href="/files/ok.pdf">PDF</a><a href="/files/lost.pdf">Загублений</a>` +
		`<a href="/login" rel="nofollow">Вхід</a><a href="http://partner.test:PORT/ok">Партнер</a><a href="http://partner.test:PORT/dead">Битий партнер</a>` +
		`<a href="http://social.test:PORT/page">Мережа</a><a href="http://no-such-host.invalid/">Нема домену</a>` + words("меню", 60) + `</nav>`
	page := func(w http.ResponseWriter, title, head, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, `<!doctype html><html lang="uk"><head><title>`+title+`</title><meta name="description" content="Опис `+title+`"><meta name="viewport" content="width=device-width">`+head+`</head><body>`+
			strings.ReplaceAll(menu, "PORT", port)+body+`<img src="/logo.png" alt=""><img src="/lost.png" alt="Схема"><script src="/html.js"></script><footer>`+words("підвал", 60)+`</footer></body></html>`)
	}
	port = hostFixture(t, map[string]http.HandlerFunc{
		"site.test": func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				headRequests.Add(1)
			}
			base := "http://site.test:" + port
			switch path := r.URL.Path; {
			case path == "/robots.txt":
				_, _ = io.WriteString(w, "User-agent: *\nAllow: /\nSitemap: "+base+"/sitemap.xml\n")
			case path == "/sitemap.xml":
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>`+base+`/deleted</loc></url><url><loc>`+base+`/lonely</loc></url></urlset>`)
			case path == "/":
				links := ""
				for i := range 10 {
					links += fmt.Sprintf(`<a href="/p/%d">Сторінка</a>`, i)
				}
				page(w, "Головна сторінка магазину сіток", "", links+`<a href="/twin-a">a</a><a href="/twin-b">b</a><a href="/c">c</a>`+words("головна", 150))
			case strings.HasPrefix(path, "/p/"):
				page(w, "Докладний опис товару номер "+path[3:], "", `<ol vocab="https://schema.org/" typeof="BreadcrumbList"><li>x</li></ol><div itemscope itemtype="https://schema.org/Product">`+words("товар"+path[3:]+"x", 150)+`</div>`)
			case path == "/twin-a", path == "/twin-b":
				page(w, "Двійник із довгим заголовком "+path[1:], "", words("двійник", 300)+path)
			case path == "/c":
				w.Header().Set("Link", `<`+base+`/>; rel="canonical"`)
				page(w, "Дім", `<link rel="canonical" href="`+base+`/c"><link rel="alternate" hreflang="uk" href="`+base+`/c"><link rel="alternate" hreflang="de" href="`+base+`/p/1">`, "коротко")
			case path == "/lonely":
				page(w, "Самотня сторінка без жодного посилання", "", words("самотня", 150))
			case path == "/old":
				http.Redirect(w, r, "/p/1", http.StatusMovedPermanently)
			case path == "/price.xlsx", path == "/export":
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = io.WriteString(w, "PK")
			case path == "/logo.png":
				w.Header().Set("Content-Type", "image/png")
				w.Header().Set("Content-Length", "2048")
				if r.Method != http.MethodHead {
					_, _ = w.Write(make([]byte, 2048))
				}
			case path == "/files/ok.pdf":
				if r.Method == http.MethodHead {
					// Частина серверів не підтримує HEAD: це не битий файл.
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				w.Header().Set("Content-Type", "application/pdf")
				_, _ = io.WriteString(w, "%PDF")
			case path == "/html.js":
				htmlPage(w, "", "Не скрипт")
			default:
				http.NotFound(w, r)
			}
		},
		"partner.test": func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/ok":
				htmlPage(w, "", "ok")
			default:
				http.NotFound(w, r)
			}
		},
		"social.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/robots.txt" {
				_, _ = io.WriteString(w, "User-agent: *\nDisallow: /\n")
				return
			}
			blocked.Add(1)
		},
	})
	if err := createSiteAuditRun(ctx, pool, &cfg, siteCrawlOptions{RootURL: "http://site.test:" + port + "/", MaxPages: 100, MaxDepth: 3, UseSitemaps: true, CheckResources: true}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatal(code)
	}
	run, err := loadWebRun(ctx, pool, cfg, cfg.RunID)
	if err != nil || run.Status != auditRunStatusCompleted || run.Failed != 0 {
		t.Fatalf("файли й видалені сторінки не є збоями: %+v %v", run, err)
	}
	coverage, err := loadReportCoverage(ctx, pool, cfg.RunID)
	if err != nil || coverage.Partial || coverage.GraphPartial || len(coverage.Reasons) != 0 {
		t.Fatalf("повний обхід названо неповним: %+v %v", coverage, err)
	}
	app := siteApp(t, ctx, pool, cfg)
	app.web.AccessToken = deleteTestToken
	issues := issueRows(t, app, cfg.RunID)
	for _, want := range []struct{ key, path, evidence string }{
		{"broken_links", "site.test/gone", "більшість сайту"},
		{"sitemap_errors", "site.test/deleted", "HTTP 404"},
		{"orphan", "site.test/lonely", ""},
		{"redirect_links", "site.test/old", "/p/1"},
		{"broken_resources", "site.test/lost.png", "Картинка"},
		{"broken_resources", "site.test/files/lost.pdf", "Загублений"},
		{"broken_resources", "site.test/html.js", "замість файлу"},
		{"broken_external", "partner.test/dead", "Битий партнер"},
		{"broken_external", "no-such-host.invalid/", "такого домену не існує"},
		{"canonical_conflict", "site.test/c", "У заголовку: http://site.test"},
		{"hreflang", "site.test/c", "не посилається назад"},
		{"title_short", "site.test/c", "Дім"},
		{"thin_content", "site.test/c", "Власних слів: 1 "},
		{"near_duplicates", "site.test/twin-a", "/twin-b"},
		{"images_empty_alt", "site.test/", "/logo.png"},
		{"security_headers", "site.test/", "Content-Security-Policy"},
	} {
		rows := issues[want.key][want.path]
		if len(rows) == 0 || !strings.Contains(strings.Join(rows, "\n"), want.evidence) {
			t.Errorf("%s %s: очікується «%s», отримано %q", want.key, want.path, want.evidence, rows)
		}
	}
	for key, count := range map[string]int{"broken_links": 1, "http_4xx": 0, "orphan": 1, "redirect_links": 1, "broken_resources": 3, "broken_external": 2, "thin_content": 1, "near_duplicates": 1, "hreflang": 1, "not_checked": 0} {
		if len(issues[key]) != count {
			t.Errorf("%s: рядків %d, очікується %d: %v", key, len(issues[key]), count, issues[key])
		}
	}
	if security := strings.Join(issues["security_headers"]["site.test/"], "\n"); strings.Contains(security, "nosniff") || strings.Contains(security, "HSTS") {
		t.Errorf("наявний заголовок або HSTS на HTTP не є проблемою: %s", security)
	}
	if blocked.Load() != 0 {
		t.Error("запит порушив robots.txt чужого сайту")
	}

	var body struct {
		Summary resourceSummary `json:"summary"`
		Items   []resourceRow   `json:"items"`
	}
	w := deleteTestCall(app, http.MethodGet, "/api/audits/"+cfg.RunID+"/resources")
	if err = json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("resources: HTTP %d %s", w.Code, w.Body.String())
	}
	states := map[string]string{}
	for _, item := range body.Items {
		u, _ := url.Parse(item.URL)
		states[u.Path] = item.State
		if item.Pages < 10 {
			t.Errorf("%s: лічильник сторінок %d", item.URL, item.Pages)
		}
	}
	if body.Summary.State != resourcesStateDone || states["/logo.png"] != resourceOK || states["/files/ok.pdf"] != resourceOK || states["/ok"] != resourceOK || states["/page"] != resourceBlocked {
		t.Fatalf("стани ресурсів: %+v %v", body.Summary, states)
	}
	if headRequests.Load() > 12 {
		t.Errorf("ресурс шаблону перевірено більше одного разу: HEAD %d", headRequests.Load())
	}
	page2, err := loadResultPage(ctx, pool, cfg.RunID, resultQuery{Limit: 200, Filter: "all"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range page2.Rows {
		if u, _ := url.Parse(row["safe_url"].(string)); u.Path == "/p/1" && (row["microdata"] != "Product" || row["rdfa"] != "BreadcrumbList" || row["own_words"] == nil || row["response_ms"] == nil || row["content_type"] != "text/html" || row["security_headers"] != "nosniff") {
			t.Fatalf("нові колонки: %v", row)
		}
	}
	var urls int
	if err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_resources WHERE run_id=$1 AND request_url<>''`, cfg.RunID).Scan(&urls); err != nil || urls != 0 {
		t.Fatalf("після аудиту лишилося повних адрес: %d %v", urls, err)
	}
	if err = deleteAuditRun(ctx, pool, cfg, cfg.RunID); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_resources WHERE run_id=$1`, cfg.RunID).Scan(&urls); err != nil || urls != 0 {
		t.Fatalf("видалений аудит лишив ресурси: %d %v", urls, err)
	}
}

func TestStoppingResourceCheckKeepsFinishedAudit(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	release := make(chan struct{})
	port := hostFixture(t, map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/robots.txt":
			_, _ = io.WriteString(w, "User-agent: *\nAllow: /\n")
		case strings.HasPrefix(r.URL.Path, "/slow"):
			select {
			case <-release:
			case <-r.Context().Done():
			}
		default:
			htmlPage(w, "<title>Сторінка</title>", `<img src="/slow1.png"><img src="/slow2.png">`)
		}
	}})
	t.Cleanup(func() { close(release) })
	app := siteApp(t, ctx, pool, cfg)
	app.web.AccessToken = deleteTestToken
	t.Cleanup(app.manager.shutdown)
	id, err := app.manager.start(ctx, nil, "", siteCrawlOptions{RootURL: "http://site.test:" + port + "/", MaxPages: 10, MaxDepth: 1, CheckResources: true})
	if err != nil {
		t.Fatal(err)
	}
	progress := waitProgress(t, ctx, app, id, func(p webProgress) bool { return p.Resources != nil })
	if progress.Resources.Total != 2 || progress.Run.Status != auditRunStatusRunning {
		t.Fatalf("етап ресурсів: %+v", progress)
	}
	if !app.manager.cancelRun(id) {
		t.Fatal("аудит не зупинився")
	}
	waitManager(t, ctx, app.manager)
	run, err := loadWebRun(ctx, pool, cfg, id)
	if err != nil || run.Status != auditRunStatusCompleted || run.Successful != 1 {
		t.Fatalf("перевірені сторінки мають лишитися завершеним аудитом: %+v %v", run, err)
	}
	summary, err := loadResourceSummary(ctx, pool, id)
	if err != nil || summary.State != resourcesStatePartial || summary.Counts["pending"] != 2 {
		t.Fatalf("ресурси: %+v %v", summary, err)
	}
}

// Посилання на інші сервери перевіряються, поки триває обхід, а сайт на тому
// самому сервері чекає, щоб не сповільнювати сторінки.
func TestExternalLinksAreCheckedDuringCrawl(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	allowPrivateExternals(t)
	farChecked, waitStarted := make(chan struct{}), make(chan struct{})
	var farOnce, waitOnce sync.Once
	var crawling, sister, early atomic.Int32
	var port string
	port = hostFixture(t, map[string]http.HandlerFunc{
		"site.test": func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				htmlPage(w, "<title>Головна</title>", `<a href="/wait">Чекає</a><a href="http://shop.far.test:`+port+`/ok">Далекий</a><a href="http://sister.test:`+port+`/ok">Сусід</a>`)
			case "/wait":
				crawling.Store(1)
				waitOnce.Do(func() { close(waitStarted) })
				defer crawling.Store(0)
				select {
				case <-farChecked:
				case <-time.After(20 * time.Second):
				}
				time.Sleep(200 * time.Millisecond)
				htmlPage(w, "<title>Чекає</title>", `<a href="http://shop.far.test:`+port+`/late">Пізнє</a>`)
			default:
				http.NotFound(w, r)
			}
		},
		"shop.far.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ok" {
				// Перевірка могла випередити обхід /wait: чекаємо, доки він почнеться.
				select {
				case <-waitStarted:
				case <-time.After(5 * time.Second):
				}
				if crawling.Load() == 1 {
					early.Add(1)
				}
			}
			if r.URL.Path == "/ok" {
				farOnce.Do(func() { close(farChecked) })
			} else {
				http.NotFound(w, r)
			}
		},
		"sister.test": func(w http.ResponseWriter, r *http.Request) {
			if crawling.Load() == 1 {
				t.Error("сусіда по серверу перевірено під час обходу")
			}
			sister.Add(1)
		},
	})
	if err := createSiteAuditRun(ctx, pool, &cfg, siteCrawlOptions{RootURL: "http://site.test:" + port + "/", MaxPages: 10, MaxDepth: 2, CheckResources: true}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatal(code)
	}
	if early.Load() == 0 || sister.Load() == 0 {
		t.Fatalf("під час обходу перевірено %d, сусіда після нього — %d", early.Load(), sister.Load())
	}
	summary, err := loadResourceSummary(ctx, pool, cfg.RunID)
	if err != nil || summary.State != resourcesStateDone || summary.Total != 3 || summary.Counts[resourceOK] != 2 || summary.Counts[resourceBroken] != 1 {
		t.Fatalf("ресурси: %+v %v", summary, err)
	}
}

func TestSlowPagesAreMeasuredAgainWithoutLoad(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	loopbackTestDNS(t)
	var port string
	var loaded atomic.Bool
	loaded.Store(true)
	var once sync.Once
	port = hostFixture(t, map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/always" || r.URL.Path == "/busy" && loaded.Load() {
			time.Sleep(1100 * time.Millisecond)
		}
		if r.URL.Path == "/hiccup" {
			once.Do(func() { time.Sleep(1100 * time.Millisecond) })
		}
		htmlPage(w, "<title>Сторінка</title>", "текст")
	}})
	base := "http://site.test:" + port
	if err := createExplicitAuditRun(ctx, pool, &cfg, []string{base + "/always", base + "/busy", base + "/fast", base + "/hiccup"}); err != nil {
		t.Fatal(err)
	}
	if code := executeCapturedAuditRun(ctx, pool, cfg, false); code != exitSuccess {
		t.Fatal(code)
	}
	// Один повільний вимір сторінки не є доказом: аудит уже перевірив її ще раз.
	if issues := issueRows(t, siteApp(t, ctx, pool, cfg), cfg.RunID)["slow_response"]; len(issues["site.test/hiccup"]) != 0 || len(issues["site.test/always"]) != 1 {
		t.Fatalf("випадкову затримку названо проблемою: %v", issues)
	}
	// Імітуємо обхід під власним навантаженням аудитора.
	if _, err := pool.Exec(ctx, `UPDATE audit_results SET geo_signals=jsonb_set(jsonb_set(geo_signals #- '{http,calm_ms}','{http,parallel}','16'),'{http,slow}','false') WHERE run_id=$1`, cfg.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE audit_run_targets SET request_url=r.safe_url FROM audit_results r WHERE audit_run_targets.run_id=$1 AND r.run_id=$1 AND r.target_id=audit_run_targets.target_id`, cfg.RunID); err != nil {
		t.Fatal(err)
	}
	loaded.Store(false)
	if err := measureCalmResponses(ctx, pool, cfg, http.DefaultClient); err != nil {
		t.Fatal(err)
	}
	issues := issueRows(t, siteApp(t, ctx, pool, cfg), cfg.RunID)["slow_response"]
	if len(issues) != 1 || len(issues["site.test/always"]) != 1 || !strings.Contains(issues["site.test/always"][0], "без навантаження") {
		t.Fatalf("повільною є лише сторінка, повільна без навантаження: %v", issues)
	}
	// Перший байт швидкий, але сторінка дочитується довго.
	if _, err := pool.Exec(ctx, `UPDATE audit_results SET geo_signals=jsonb_set(geo_signals,'{http}','{"response_ms":200,"load_ms":7000,"slow":true}') WHERE run_id=$1 AND safe_url LIKE '%/fast'`, cfg.RunID); err != nil {
		t.Fatal(err)
	}
	issues = issueRows(t, siteApp(t, ctx, pool, cfg), cfg.RunID)["slow_response"]
	if rows := strings.Join(issues["site.test/fast"], ""); !strings.Contains(rows, "Перший байт: 200 мс") || !strings.Contains(rows, "Уся сторінка: 7000 мс") {
		t.Fatalf("довге завантаження без пояснення: %q", rows)
	}
}

func TestFileMigrationConvertsOldFailures(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dsn, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.New(ctx, dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "files49_" + strings.ReplaceAll(newWebRunID(), "-", "")
	if _, err = admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	q := dsn.Query()
	q.Set("search_path", schema)
	dsn.RawQuery = q.Encode()
	db, err := sql.Open("pgx", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	goose.SetBaseFS(migrationFiles)
	goose.SetTableName(migrationVersionTable)
	goose.SetLogger(goose.NopLogger())
	if err = goose.SetDialect("pgx"); err != nil {
		t.Fatal(err)
	}
	if err = goose.UpToContext(ctx, db, migrationDir, 48); err != nil {
		t.Fatal(err)
	}
	only, mixed := newWebRunID(), newWebRunID()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for run, failed := range map[string]int{only: 1, mixed: 2} {
		exec(`INSERT INTO audit_runs(id,started_at,heartbeat_at,finished_at,status,total_urls,successful_urls,failed_urls) VALUES($1,now(),now(),now(),'completed_with_errors',3,$2,$3)`, run, 3-failed, failed)
		for target := 1; target <= 3; target++ {
			status, scan, code := "completed", "completed", ""
			if target == 1 {
				status, scan, code = "failed", "failed", "unsupported_content_type"
			} else if target == 2 && failed == 2 {
				status, scan, code = "failed", "failed", "request_failed"
			}
			exec(`INSERT INTO audit_run_targets(run_id,target_id,request_url,status,last_error) VALUES($1,$2,'',$3,$4)`, run, target, status, code)
			exec(`INSERT INTO audit_results(run_id,target_id,safe_url,target_fingerprint,scan_status,error_code,error_message) VALUES($1,$2,'https://example.com/',decode(repeat('00',32),'hex'),$3::TEXT,$4::TEXT,$4::TEXT)`, run, target, scan, code)
		}
	}
	state := func(run string) (result string) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT a.status||' '||a.successful_urls||'/'||a.failed_urls||' '||r.scan_status||' '||r.error_code||' '||t.status FROM audit_runs a
			JOIN audit_results r ON r.run_id=a.id AND r.target_id=1 JOIN audit_run_targets t ON t.run_id=a.id AND t.target_id=1 WHERE a.id=$1`, run).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if err = goose.UpToContext(ctx, db, migrationDir, 49); err != nil {
		t.Fatal(err)
	}
	if got := state(only); got != "completed 3/0 file  completed" {
		t.Fatalf("аудит лише з файлом: %q", got)
	}
	if got := state(mixed); got != "completed_with_errors 2/1 file  completed" {
		t.Fatalf("аудит зі справжньою помилкою: %q", got)
	}
	if err = goose.DownToContext(ctx, db, migrationDir, 48); err != nil {
		t.Fatal(err)
	}
	if got := state(only); got != "completed_with_errors 2/1 failed unsupported_content_type failed" {
		t.Fatalf("відкат: %q", got)
	}
}

func TestAuditRefreshesPlannerStatistics(t *testing.T) {
	started := time.Now()
	site := auditTestSite(t, siteCrawlOptions{CheckResources: true}, func(func() string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"site.test": func(w http.ResponseWriter, r *http.Request) {
			htmlPage(w, "<title>Сторінка</title>", `<a href="/a">a</a><a href="/b">b</a><img src="/x.png" alt="x">`)
		}}
	})
	var stale int
	if err := site.app.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM unnest(string_to_array($1,',')) name
		LEFT JOIN pg_stat_user_tables s ON s.relid=to_regclass(name) WHERE s.last_analyze IS NULL OR s.last_analyze<$2`, auditCrawlTables+",audit_resources", started).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Fatalf("таблиць без свіжої статистики: %d", stale)
	}
}
