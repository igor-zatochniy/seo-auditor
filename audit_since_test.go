package main

import (
	"reflect"
	"testing"
	"time"
)

func TestWhatIsNewSinceThePreviousAudit(t *testing.T) {
	links := func(count int, keys ...uint32) overviewIssue {
		issue := overviewIssue{ID: "broken_links", Key: "broken_links", Priority: issueHigh, Count: count, Keys: keys}
		for page := range count {
			issue.Rows = append(issue.Rows, overviewRow{Page: int64(page + 1), URL: "https://a.test/", HTTP: "404", Found: "Посилань зі сторінок: 3\nзі сторінки https://a.test/"})
		}
		return issue
	}
	titles := func(targets ...int64) overviewIssue {
		return overviewIssue{ID: "title_missing", Key: "title_missing", Priority: issueHigh, Count: len(targets), Pages: len(targets), Targets: targets}
	}
	site := func(issues ...overviewIssue) *siteOverview {
		o := overviewFor("", []string{"/a", "/b", "/c", "/d"}, issues...)
		o.Checked = 4
		return o
	}
	gone := func(o *siteOverview, pages ...int) *siteOverview {
		for _, page := range pages {
			o.Sections[0].Pages[page].Code, o.Sections[0].Pages[page].Main = 404, false
		}
		return o
	}

	since := compareWithPrevious(site(titles(1, 2)), site(titles(2, 3)))
	if !reflect.DeepEqual(since.Fresh, map[string]int{"title_missing": 1}) || since.Gone != nil || since.Closed != 1 {
		t.Fatalf("since = %+v", since)
	}
	medium := titles(1)
	medium.Priority = issueMedium
	review := titles(1)
	review.Review = true
	for name, tt := range map[string]struct{ before, after *siteOverview }{
		"середня важливість": {site(), site(medium)}, "свідоме рішення": {site(), site(review)}, "нічого не змінилося": {site(titles(1)), site(titles(1))},
		"раніше не перевіряли": {func() *siteOverview {
			o := site()
			o.Unknown = []auditCheck{{Key: "title_missing", State: checkInsufficient}}
			return o
		}(), site(titles(1))},
		"минулого разу бачили менше сайту": {func() *siteOverview {
			o := overviewFor("не весь сайт", []string{"/a"})
			o.Checked = 1
			return o
		}(), site(titles(2, 3), links(1, 5))},
		"доказ змінився, а кількість ні": {site(links(2, 1, 2)), site(links(2, 1, 3))},
	} {
		if since = compareWithPrevious(tt.before, tt.after); len(since.news()) != 0 {
			t.Errorf("%s: %+v", name, since)
		}
	}
	// Дві з трьох битих адрес минулого разу відкривалися.
	since = compareWithPrevious(site(), gone(site(links(3, 1, 2, 3)), 0, 1))
	if since.Gone == nil || since.Gone.Count != 2 || since.Gone.Linked != 3 || len(since.Gone.Rows) != 2 || !reflect.DeepEqual(since.Gone.Issues, []string{"broken_links"}) || !reflect.DeepEqual(since.news(), []string{"broken_links"}) {
		t.Fatalf("gone = %+v", since.Gone)
	}
	// Одна нова серед багатьох старих не робить стару проблему новою причиною.
	before := gone(site(links(3, 1, 2, 3)), 0, 1)
	if since = compareWithPrevious(before, gone(site(links(4, 1, 2, 3, 4)), 0, 1, 2)); since.Gone != nil || since.Fresh["broken_links"] != 1 {
		t.Fatalf("one of many = %+v", since)
	}
	if got := (*auditSince)(nil).news(); got == nil || len(got) != 0 {
		t.Fatalf("news of the first audit = %v", got)
	}

	audited := time.Now()
	for _, tt := range []struct {
		state   string
		changed time.Duration
		want    bool
	}{{planTodo, -time.Hour, true}, {planLeft, -time.Hour, true}, {planConfirmed, time.Hour, false}, {planIgnored, -time.Hour, false}, {planIgnored, time.Hour, true}} {
		if got := handled(tt.state, audited.Add(tt.changed), audited); got != tt.want {
			t.Errorf("%s, %s: handled = %v", tt.state, tt.changed, got)
		}
	}
}
