package main

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
)

// Кожна перевірка має пояснити, що зробити й навіщо, інакше в плані з'явиться порожня правка.
func TestEveryCheckHasAdvice(t *testing.T) {
	keys := map[string]bool{}
	for _, issue := range auditIssues {
		keys[issue.Key] = true
		if issue.Key == issueNotChecked {
			continue
		}
		advice, ok := issueAdvices[issue.Key]
		if !ok || advice.Act == "" || advice.Why == "" || advice.Want == "" || advice.Who != workerDeveloper && advice.Who != workerContent {
			t.Errorf("%s: incomplete advice %+v", issue.Key, advice)
		}
		for _, n := range []int{1, 2, 5, 21} {
			if text := advice.action(n, "https://site.test/a/file.png?v=1", false); text == "" || strings.Contains(text, "%!") {
				t.Errorf("%s: action for %d rows is %q", issue.Key, n, text)
			}
		}
	}
	for key := range issueAdvices {
		if !keys[key] {
			t.Errorf("advice for an unknown check %s", key)
		}
	}
	for _, list := range []map[string][]string{issueReviews} {
		for key := range list {
			if !keys[key] {
				t.Errorf("review of an unknown check %s", key)
			}
		}
	}
	for key := range scoreWeightsByIssue {
		if !keys[key] {
			t.Errorf("weight of an unknown check %s", key)
		}
	}
	for key := range reachSQL {
		if !keys[key] {
			t.Errorf("pages of an unknown check %s", key)
		}
	}
	if got := issueAdvices["broken_resources"].action(1, "https://site.test/a/i.png?v=2", false); got != "Повернути файл i.png" {
		t.Errorf("single file: %q", got)
	}
	if got := issueAdvices["broken_links"].action(21, "", false); got != "Прибрати посилання на 21 неіснуючу сторінку" {
		t.Errorf("plural: %q", got)
	}
}

func TestSiteScore(t *testing.T) {
	if siteScore(0, nil) != nil {
		t.Fatal("an audit without pages must not have a score")
	}
	if got := siteScore(0, []overviewIssue{{Points: 100}}); got == nil || *got != 0 {
		t.Fatalf("an unreachable site: %v", got)
	}
	if got := siteScore(10, []overviewIssue{{Points: 10}, {Points: 2.505}}); *got != 87.5 && *got != 87.49 {
		t.Fatalf("score = %v", *got)
	}
	if got := siteScore(10, []overviewIssue{{Points: 80}, {Points: 70}}); *got != 0 {
		t.Fatalf("the score must not be negative: %v", *got)
	}
	for _, tt := range []struct {
		key, priority string
		share, want   float64
	}{
		{"title_missing", issueHigh, 1, 10}, {"title_missing", issueHigh, .5, 5}, {"title_missing", issueHigh, 7, 10}, {"title_missing", issueHigh, -1, 0},
		{"http_5xx", issueCritical, .5, 50}, {"noindex", issueHigh, 1, 50}, {"noindex", issueMedium, 1, 0}, {"noindex", issueLow, 1, 0}, {"canonical_other", issueLow, 1, 0},
		{"googlebot_blocked", issueLow, 1, 0}, {"viewport_missing", issueMedium, 1, 5}, {"title_wide", issueLow, 1, 2}, {"security_headers", issueLow, 1, .5}, {"canonical_wrong", issueHigh, 1, 30},
	} {
		if got := issuePoints(tt.key, tt.priority, tt.share); math.Abs(got-tt.want) > 1e-9 {
			t.Errorf("%s %s %v = %v, want %v", tt.key, tt.priority, tt.share, got, tt.want)
		}
	}
	base := map[int64]bool{1: true, 2: true, 3: true}
	if got := pageShare(map[int64]bool{1: true, 9: true}, base, nil); got != .5 {
		t.Errorf("a page outside the base must widen it: %v", got)
	}
}

func TestSectionsOfTheMap(t *testing.T) {
	for raw, want := range map[string]string{
		"https://a.test/": "/", "https://a.test/about": "/", "https://a.test/blog/": "/blog/", "https://a.test/blog/post?x=1": "/blog/",
		"https://a.test/uk/": "/uk/", "https://a.test/uk/shop/tea": "/uk/shop/", "https://a.test/uk/contacts": "/uk/", "https://a.test/%D1%87%D0%B0%D0%B9/1": "/чай/", "https://a.test/pt-br/x/y": "/pt-br/x/",
	} {
		if got := sectionName(raw, false); got != want {
			t.Errorf("%s → %q, want %q", raw, got, want)
		}
	}
	var pages []overviewPage
	var urls []string
	for i := range 40 {
		pages, urls = append(pages, overviewPage{ID: int64(i), Path: "/p"}), append(urls, "https://a.test/s"+string(rune('a'+i%20))+"/x")
	}
	sections := groupOverviewPages(pages, urls)
	total := 0
	for _, section := range sections {
		total += len(section.Pages)
	}
	if len(sections) != overviewSections || sections[len(sections)-1].Name != otherSectionName || total != 40 {
		t.Fatalf("sections = %d, pages = %d", len(sections), total)
	}
	raw, err := json.Marshal(overviewPage{ID: 7, Path: "/x", Code: 200, Main: true})
	var back overviewPage
	if err != nil || string(raw) != `[7,"/x",200,1]` || json.Unmarshal(raw, &back) != nil || back != (overviewPage{ID: 7, Path: "/x", Code: 200, Main: true}) {
		t.Fatalf("page = %s, %+v, %v", raw, back, err)
	}
}

func overviewFor(partial string, paths []string, issues ...overviewIssue) *siteOverview {
	section := overviewSection{Name: "/"}
	for i, path := range paths {
		section.Pages = append(section.Pages, overviewPage{ID: int64(i + 1), Path: path, Code: 200, Main: true})
	}
	o := &siteOverview{Sections: []overviewSection{section}, Issues: issues, Partial: partial}
	return o
}

func TestDiffOverviews(t *testing.T) {
	titles := func(count int, targets ...int64) overviewIssue {
		return overviewIssue{ID: "title_missing", Key: "title_missing", Priority: issueHigh, Act: "Написати title", Count: count, Pages: count, Targets: targets, Points: float64(count)}
	}
	files := func(keys ...uint32) overviewIssue {
		return overviewIssue{ID: "broken_resources", Key: "broken_resources", Priority: issueHigh, Count: len(keys), Keys: keys}
	}
	before := overviewFor("", []string{"/a", "/b", "/c"}, titles(3, 1, 2, 3), files(10, 20))
	// Номери сторінок у різних аудитах різні, тому порівнюємо адреси.
	after := overviewFor("обхід неповний", []string{"/b", "/a", "/new"}, titles(2, 1, 3), files(20, 30), overviewIssue{ID: "noindex-low", Key: "noindex", Priority: issueLow, Review: true, Count: 5})
	diff := diffOverviews(before, after)
	got := map[string][3]int{}
	for _, item := range diff.Issues {
		got[item.ID] = [3]int{item.Closed, item.Fresh, item.Unseen}
	}
	// /a виправлено, /c не перевірено, /new — нова проблема. Один файл замінився іншим.
	if want := map[string][3]int{"title_missing": {1, 1, 1}, "broken_resources": {0, 0, 0}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("diff = %v, want %v", got, want)
	}
	if diff.Left[issueHigh] != 4 || diff.Left[issueLow] != 0 {
		t.Fatalf("left = %v", diff.Left)
	}
	complete := overviewFor("", []string{"/a", "/b"}, overviewIssue{ID: "x"})
	complete.Issues = nil
	complete.Unknown = []auditCheck{{Key: "broken_resources"}}
	diff = diffOverviews(before, complete)
	if diff.Closed != 3 || diff.Unseen != 2 {
		t.Fatalf("closed = %d, unseen = %d: a check without data must not count as fixed", diff.Closed, diff.Unseen)
	}
}

func TestPlanVerdict(t *testing.T) {
	o := overviewFor("", []string{"/a"}, overviewIssue{ID: "title_missing", Key: "title_missing", Pages: 1, Count: 1}, overviewIssue{ID: "noindex-medium", Key: "noindex"})
	o.Unknown = []auditCheck{{Key: "main_content_js", Detail: "Аудит виконано без JavaScript."}}
	for _, tt := range []struct{ id, state, want string }{
		{"title_missing", planFixed, planLeft}, {"title_missing", planTodo, planTodo}, {"title_missing", planConfirmed, planLeft}, {"h1_missing", planTodo, planConfirmed},
		{"noindex", planFixed, planConfirmed}, {"main_content_js", planFixed, planUnverified},
	} {
		if state, _, reason := o.verdict(planItem{ID: tt.id, State: tt.state}); state != tt.want || state == planUnverified && reason == "" {
			t.Errorf("%s %s → %s (%s), want %s", tt.id, tt.state, state, reason, tt.want)
		}
	}
}
