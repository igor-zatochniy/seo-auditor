//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
			busy := app.manager.active != ""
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
	o, plan := overview(first)
	title, links := o.issue("title_missing"), o.issue("broken_links")
	if title == nil || title.Count != 3 || !title.Local || !title.Main || title.Who != workerContent || links == nil || links.Local || len(plan) != 0 {
		t.Fatalf("title = %+v, links = %+v, plan = %v", title, links, plan)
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

	var sites []siteCard
	read(call("GET", "/api/sites", nil, 200)["sites"], &sites)
	card := -1
	for i, item := range sites {
		if item.Latest != nil && item.Latest.ID == second {
			card = i
		}
	}
	if card < 0 || len(sites[card].Scores) != 2 || sites[card].Scores[1].ID != second || sites[card].Plan[planConfirmed] != 3 || sites[card].Runs != 2 {
		t.Fatalf("sites = %+v", sites)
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
