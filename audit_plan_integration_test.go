//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Шлях користувача: аудит, план, правка, швидка перевірка змінених сторінок,
// повний повторний аудит і порівняння.
func TestPlanFromFirstAuditToConfirmedFix(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	var fixed atomic.Int32 // 0 — усе зламано, 1 — виправлено дві сторінки з трьох, 2 — усе
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		page := 0
		if _, err := fmt.Sscanf(path, "/item-%d", &page); err != nil && path != "/" {
			http.NotFound(w, r)
			return
		}
		state := int(fixed.Load())
		title := fmt.Sprintf("<title>Сторінка номер %d: чай із доставкою</title>", page)
		if page >= 1 && page <= 3 && (state == 0 || state == 1 && page == 3) {
			title = ""
		}
		links, viewport := "", ""
		if state == 2 {
			viewport = `<meta name="viewport" content="width=device-width">`
		}
		if page == 0 {
			for i := 1; i <= 12; i++ {
				links += fmt.Sprintf(`<a href="/item-%d">%d</a>`, i, i)
			}
			if state < 2 {
				links += `<a href="/gone">стара</a>`
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html lang="uk"><head>%s%s</head><body><h1>Сторінка %d</h1><p>%s</p>%s</body></html>`, title, viewport, page, words(fmt.Sprintf("слово%d-", page), 150), links)
	}))
	defer site.Close()

	app := siteApp(t, ctx, pool, cfg)
	app.web.AccessToken = deleteTestToken
	app.manager = newAuditManager(ctx, pool, cfg)
	t.Cleanup(app.manager.shutdown)
	call := func(method, path string, body any, want int) map[string]json.RawMessage {
		t.Helper()
		w := extensionAPI(t, app, method, path, body)
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != want {
			t.Fatalf("%s %s: HTTP %d %v %.400s", method, path, w.Code, err, w.Body)
		}
		return answer
	}
	read := func(raw json.RawMessage, into any) {
		t.Helper()
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
	}
	finish := func(answer map[string]json.RawMessage) string {
		t.Helper()
		var id string
		read(answer["id"], &id)
		for {
			run, err := loadWebRun(ctx, pool, cfg, id)
			if err != nil {
				t.Fatal(err)
			}
			app.manager.mu.Lock()
			busy := len(app.manager.active) > 0
			app.manager.mu.Unlock()
			if run.Status != auditRunStatusRunning && !busy {
				if run.Status != auditRunStatusCompleted {
					t.Fatalf("run = %+v", run)
				}
				return id
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	since := func(id string) *auditSince {
		t.Helper()
		var result *auditSince
		read(call("GET", "/api/audits/"+id+"/overview", nil, 200)["since"], &result)
		return result
	}
	siteCardOf := func(id string) siteCard {
		t.Helper()
		var sites []siteCard
		read(call("GET", "/api/sites", nil, 200)["sites"], &sites)
		for _, card := range sites {
			if card.Latest != nil && card.Latest.ID == id {
				return card
			}
		}
		t.Fatalf("no site with the latest audit %s: %+v", id, sites)
		return siteCard{}
	}
	overview := func(id string) (*siteOverview, map[string]planItem) {
		t.Helper()
		answer := call("GET", "/api/audits/"+id+"/overview", nil, 200)
		var o siteOverview
		var items []planItem
		read(answer["overview"], &o)
		read(answer["plan"], &items)
		plan := map[string]planItem{}
		for _, item := range items {
			plan[item.ID] = item
		}
		return &o, plan
	}

	if answer := call("GET", "/api/sites", nil, 200); string(answer["sites"]) == "null" {
		t.Fatal("an empty list of sites must be an array")
	}
	first := finish(call("POST", "/api/audits", map[string]any{"mode": "site", "site": map[string]any{"root_url": site.URL, "max_pages": 50, "max_depth": 5}}, 202))
	live := call("GET", "/api/audits/"+first+"/live", nil, 200)
	if !strings.Contains(string(live["found"]), "title_missing") || !strings.Contains(string(live["label"]), "127.0.0.1") {
		t.Fatalf("live = %s %s", live["found"], live["label"])
	}
	// Кубик карти — одна сторінка: тон, позначки проблем і адреса йдуть в одному порядку.
	var tiles, marks, levels []int
	var urls []string
	var checked, clean, flagged int
	var found []liveFinding
	read(live["tiles"], &tiles)
	read(live["marks"], &marks)
	read(live["levels"], &levels)
	read(live["urls"], &urls)
	read(live["checked"], &checked)
	read(live["found"], &found)
	if len(tiles) != checked || len(marks) != checked || len(urls) != checked || len(levels) != len(issuePriorities)+1 {
		t.Fatalf("live map: %d tiles, %d marks, %d urls, levels %v for %d pages", len(tiles), len(marks), len(urls), levels, checked)
	}
	missing := found[slices.IndexFunc(found, func(f liveFinding) bool { return f.Key == "title_missing" })]
	for i, tone := range tiles {
		if (tone == liveClean) != (marks[i] == 0) {
			t.Fatalf("page %s has tone %d and marks %b", urls[i], tone, marks[i])
		}
		if tone == liveClean {
			clean++
		}
		if marks[i]&missing.Mark != 0 {
			flagged++
		}
	}
	if levels[len(issuePriorities)] != clean || flagged != missing.Count || missing.Fix == "" {
		t.Fatalf("levels %v for %d clean pages, %d of %d pages without title", levels, clean, flagged, missing.Count)
	}
	var routes [][2]int
	read(call("GET", "/api/audits/"+first+"/live/links", nil, 200)["links"], &routes)
	perPage := map[int]int{}
	for _, link := range routes {
		if link[0] == link[1] || min(link[0], link[1]) < 0 || max(link[0], link[1]) >= checked {
			t.Fatalf("link %v is outside of %d pages", link, checked)
		}
		if perPage[link[0]]++; perPage[link[0]] > livePageLinks {
			t.Fatalf("too many links from %s", urls[link[0]])
		}
	}
	if len(routes) == 0 {
		t.Fatal("the map shows no links between pages")
	}
	o, plan := overview(first)
	title, links := o.issue("title_missing"), o.issue("broken_links")
	if title == nil || title.Count != 3 || !title.Local || title.Who != workerContent || links == nil || links.Local || len(plan) != 0 {
		t.Fatalf("title = %+v, links = %+v, plan = %v", title, links, plan)
	}
	if title.Snippet == nil || title.Snippet.Field != "title" || title.Snippet.Shown != "" || title.Snippet.URL != title.Rows[0].URL || links.Route == nil || routeLine(links.Route.Now) != "1 сторінка → "+site.URL+"/gone 404!" {
		t.Fatalf("evidence: snippet %+v, route %+v", title.Snippet, links.Route)
	}
	if want := 100 - func() (lost float64) {
		for _, issue := range o.Issues {
			lost += issue.Points
		}
		return lost
	}(); o.Score == nil || *o.Score < want-.01 || *o.Score > want+.01 {
		t.Fatalf("score = %v, want %v", o.Score, want)
	}
	if viewport := o.issue("viewport_missing"); viewport == nil || viewport.Once != "template" || viewport.Points != 5 {
		t.Fatalf("viewport = %+v", viewport)
	}
	if o.PageLimit != 0 || o.Partial != "" {
		t.Fatalf("a whole site is not limited: %d %q", o.PageLimit, o.Partial)
	}
	if again, _ := overview(first); *again.Score != *o.Score || len(again.Issues) != len(o.Issues) {
		t.Fatal("the saved overview differs from the built one")
	}

	if got := since(first); got != nil || siteCardOf(first).Fresh {
		t.Fatalf("the first audit has nothing to compare with: %+v", got)
	}

	planPath := "/api/audits/" + first + "/plan"
	call("POST", planPath, map[string]any{"items": []any{}}, 400)
	call("POST", planPath, map[string]any{"items": []any{map[string]any{"id": "title_missing", "state": "done"}}}, 400)
	call("POST", planPath, map[string]any{"items": []any{map[string]any{"id": "http_5xx", "state": "todo"}}}, 409)
	call("POST", "/api/audits/"+first+"/recheck", map[string]any{}, 409)
	call("POST", planPath, map[string]any{"items": []any{map[string]any{"id": "title_missing", "state": "todo", "note": "Запитати назви"}, map[string]any{"id": "viewport_missing", "state": "todo"}, map[string]any{"id": "broken_links", "state": "todo"}}}, 200)
	call("POST", planPath, map[string]any{"items": []any{map[string]any{"id": "title_missing", "state": "fixed"}}}, 200)

	// Одна правка: досить перевірити три сторінки, а не весь сайт.
	fixed.Store(1)
	answer := call("POST", "/api/audits/"+first+"/recheck", map[string]any{}, 202)
	if string(answer["quick"]) != "true" || string(answer["pages"]) != "3" {
		t.Fatalf("recheck = %s", answer)
	}
	check := finish(answer)
	before := *o.Score
	o, plan = overview(first)
	if title = o.issue("title_missing"); title == nil || title.Count != 1 || !strings.HasSuffix(title.Rows[0].URL, "/item-3") || *o.Score <= before {
		t.Fatalf("after a partial fix: %+v, score %v", title, *o.Score)
	}
	if title.Snippet == nil || !strings.HasSuffix(title.Snippet.URL, "/item-3") {
		t.Fatalf("the snippet must show a page that is still broken: %+v", title.Snippet)
	}
	if item := plan["title_missing"]; item.State != planLeft || item.Left != 1 || item.Note != "Запитати назви" || plan["viewport_missing"].State != planTodo {
		t.Fatalf("plan = %+v", plan)
	}
	if answer = call("GET", "/api/audits/"+check+"/overview", nil, 200); string(answer["parent"]) != `"`+first+`"` {
		t.Fatalf("the recheck must lead to its audit: %s", answer["parent"])
	}
	var diff overviewDiff
	answer = call("GET", "/api/audits/"+first+"/compare", nil, 200)
	read(answer["diff"], &diff)
	if diff.Closed != 2 || diff.Fresh != 0 || !strings.Contains(string(answer["before"]), `"before_fixes":true`) {
		t.Fatalf("diff = %+v, before = %s", diff, answer["before"])
	}

	// Правки в шаблоні й посиланнях доводить лише повний обхід.
	fixed.Store(2)
	call("POST", planPath, map[string]any{"items": []any{map[string]any{"id": "title_missing", "state": "fixed"}, map[string]any{"id": "viewport_missing", "state": "fixed"}, map[string]any{"id": "broken_links", "state": "fixed"}}}, 200)
	answer = call("POST", "/api/audits/"+first+"/recheck", map[string]any{}, 202)
	if string(answer["quick"]) != "false" {
		t.Fatalf("recheck = %s", answer)
	}
	second := finish(answer)
	o, plan = overview(second)
	for _, id := range []string{"title_missing", "viewport_missing", "broken_links"} {
		if o.issue(id) != nil || plan[id].State != planConfirmed {
			t.Errorf("%s: %+v, plan %+v", id, o.issue(id), plan[id])
		}
	}
	answer = call("GET", "/api/audits/"+second+"/compare", nil, 200)
	read(answer["diff"], &diff)
	if diff.Closed < 3+13+1 || diff.Fresh != 0 || !strings.Contains(string(answer["before"]), first) {
		t.Fatalf("diff = %+v, before = %s", diff, answer["before"])
	}
	call("GET", "/api/audits/"+second+"/compare?with="+newWebRunID(), nil, 404)

	if card := siteCardOf(second); len(card.Scores) != 2 || card.Scores[1].ID != second || card.Plan[planConfirmed] != 3 || card.Runs != 2 || card.Fresh {
		t.Fatalf("site = %+v", card)
	}
	if got := since(second); got == nil || got.ID != first || got.Closed < 3+13+1-2 || len(got.Fresh) != 0 || got.Gone != nil {
		t.Fatalf("after the fixes: %+v", got)
	}
	if history := call("GET", "/api/audits", nil, 200); !strings.Contains(string(history["runs"]), `"recheck":true`) || !strings.Contains(string(history["runs"]), `"label":"127.0.0.1:`) {
		t.Fatalf("history = %.600s", history["runs"])
	}

	// Проблема повернулася: план має сказати про це сам.
	fixed.Store(0)
	third := finish(call("POST", "/api/audits/"+second+"/repeat", map[string]any{}, 202))
	if _, plan = overview(third); plan["title_missing"].State != planLeft || plan["title_missing"].Reason == "" {
		t.Fatalf("returned problem = %+v", plan["title_missing"])
	}
	if got := since(third); got == nil || got.Fresh["title_missing"] != 3 || got.Fresh["viewport_missing"] != 0 {
		t.Fatalf("since the second audit: %+v", got)
	}
	if answer = call("GET", "/api/audits/"+first+"/overview", nil, 200); string(answer["newer"]) != `"`+third+`"` {
		t.Fatalf("newer = %s, want %s", answer["newer"], third)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM audit_overviews WHERE run_id=$1`, second); err != nil {
		t.Fatal(err)
	}
	if _, plan = overview(second); plan["title_missing"].State != planLeft {
		t.Fatalf("rebuilding an old overview changed the plan: %+v", plan["title_missing"])
	}

	// Ліміт сторінок: перевірки без знахідок чесно кажуть, що бачили лише частину сайту,
	// а повтор із більшим лімітом доходить до решти.
	call("POST", "/api/audits/"+first+"/repeat", map[string]any{"max_pages": -1000000}, 400)
	limited := finish(call("POST", "/api/audits/"+first+"/repeat", map[string]any{"max_pages": 5}, 202))
	o, _ = overview(limited)
	states := map[string]int{}
	for _, state := range o.States {
		states[state.Key] = state.Count
	}
	if o.PageLimit != 5 || !strings.Contains(o.Partial, "ліміт сторінок (5)") || o.Checked > 5 || states[checkPartial] < 20 || states[checkInsufficient] > 15 {
		t.Fatalf("limited audit: limit %d, %q, pages %d, states %v", o.PageLimit, o.Partial, o.Checked, states)
	}
	whole := finish(call("POST", "/api/audits/"+limited+"/repeat", map[string]any{"max_pages": 50}, 202))
	if o, _ = overview(whole); o.PageLimit != 0 || o.Partial != "" || o.Checked <= 5 {
		t.Fatalf("whole site: limit %d, %q, pages %d", o.PageLimit, o.Partial, o.Checked)
	}
	if w := extensionAPI(t, app, "DELETE", "/api/audits/"+first, map[string]any{}); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if _, plan = overview(third); len(plan) != 3 {
		t.Fatalf("the plan must survive the deletion of the first audit: %v", plan)
	}
}

// Рішення «не критично» діє і в наступних аудитах, а нове серед старого меню помічає саме.
func TestNewProblemsAndIgnoredFindings(t *testing.T) {
	ctx, pool, cfg := webIntegration(t)
	var month atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := 0
		if _, err := fmt.Sscanf(r.URL.Path, "/tea-%d", &page); err != nil && r.URL.Path != "/" || page > 20 || month.Load() > 0 && page >= 1 && page <= 3 {
			http.NotFound(w, r)
			return
		}
		links := ""
		for i := 1; i <= 20; i++ {
			links += fmt.Sprintf(`<a href="/tea-%d">%d</a>`, i, i)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html lang="uk"><head><meta name="viewport" content="width=device-width"><title>Чай номер %d із гір ┋ Купити справжній китайський чай у Києві з доставкою по Україні</title></head><body><h1>Чай %d</h1><p>%s</p>%s</body></html>`,
			page, page, words(fmt.Sprintf("слово%d-", page), 150), links)
	}))
	defer site.Close()
	app := siteApp(t, ctx, pool, cfg)
	app.web.AccessToken = deleteTestToken
	app.manager = newAuditManager(ctx, pool, cfg)
	// Підсумок готується вже після аудиту, тож чекаємо на нього, а не на останню сторінку.
	summarized := make(chan string, 1)
	app.manager.finished = func(ctx context.Context, id string) {
		app.afterAudit(ctx, id)
		summarized <- id
	}
	t.Cleanup(app.manager.shutdown)
	type answer struct {
		ID       string        `json:"id"`
		Overview siteOverview  `json:"overview"`
		Plan     []planItem    `json:"plan"`
		Since    *auditSince   `json:"since"`
		Sites    []siteCard    `json:"sites"`
		Before   *compareSide  `json:"before"`
		Diff     *overviewDiff `json:"diff"`
	}
	call := func(method, path string, body any, want int) (result answer) {
		t.Helper()
		w := extensionAPI(t, app, method, path, body)
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != want {
			t.Fatalf("%s %s: HTTP %d %v %.400s", method, path, w.Code, err, w.Body)
		}
		return result
	}
	audit := func() string {
		t.Helper()
		id := call("POST", "/api/audits", map[string]any{"mode": "site", "site": map[string]any{"root_url": site.URL, "max_pages": 50, "max_depth": 5}}, 202).ID
		select {
		case <-summarized:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return id
	}
	plan := func(id, issue, state string) {
		t.Helper()
		call("POST", "/api/audits/"+id+"/plan", map[string]any{"items": []any{map[string]any{"id": issue, "state": state}}}, 200)
	}
	fresh := func() bool {
		t.Helper()
		for _, card := range call("GET", "/api/sites", nil, 200).Sites {
			if card.Label == siteLabel(site.URL) {
				return card.Fresh
			}
		}
		t.Fatal("the site is not listed")
		return false
	}

	first := audit()
	o := call("GET", "/api/audits/"+first+"/overview", nil, 200).Overview
	wide := o.issue("title_wide")
	if wide == nil || wide.Who != workerDeveloper || wide.Once != "template" || wide.Snippet == nil || !wide.Snippet.Template || wide.Snippet.Fit != wide.Count || len(wide.Snippet.Tails) != 1 || wide.Snippet.Tails[0].Pages != wide.Count {
		t.Fatalf("a shared tail must be one fix: %+v %+v", wide, wide.Snippet)
	}
	plan(first, "title_wide", planIgnored)
	if after := call("GET", "/api/audits/"+first+"/overview", nil, 200); *after.Overview.Score != *o.Score || len(after.Plan) != 1 || after.Plan[0].State != planIgnored {
		t.Fatalf("ignoring must not change the score: %+v", after.Plan)
	}
	call("POST", "/api/audits/"+first+"/recheck", map[string]any{}, 409)
	if fresh() {
		t.Fatal("nothing is new after the first audit")
	}

	month.Store(1)
	second := audit()
	now := call("GET", "/api/audits/"+second+"/overview", nil, 200)
	if len(now.Plan) != 1 || now.Plan[0].State != planIgnored || now.Overview.issue("title_wide") == nil {
		t.Fatalf("the decision must survive the next audit: %+v", now.Plan)
	}
	if since := now.Since; since == nil || since.ID != first || since.Gone == nil || since.Gone.Count != 3 || since.Gone.Linked != 18 || len(since.Gone.Rows) != 3 || len(since.Gone.Issues) != 1 || since.Gone.Issues[0] != "broken_links" {
		t.Fatalf("since = %+v, gone = %+v", since, since.Gone)
	}
	if compared := call("GET", "/api/audits/"+second+"/compare", nil, 200); compared.Before == nil || compared.Before.ID != first || compared.Diff.Fresh < 3 {
		t.Fatalf("compare = %+v", compared)
	}
	if !fresh() {
		t.Fatal("three pages are gone: the site list must show it")
	}
	plan(second, "broken_links", planTodo)
	if fresh() {
		t.Fatal("the new problem is already in work")
	}
	plan(second, "broken_links", "none")
	plan(second, "broken_links", planIgnored)
	if fresh() {
		t.Fatal("the new problem was dismissed")
	}
	if _, err := pool.Exec(ctx, `UPDATE site_plan_items SET changed_at=changed_at-INTERVAL '1 day' WHERE issue_id='broken_links'`); err != nil {
		t.Fatal(err)
	}
	if !fresh() {
		t.Fatal("an old decision must not hide new problems")
	}
}
