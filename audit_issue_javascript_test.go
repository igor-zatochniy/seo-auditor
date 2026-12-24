package main

import (
	"strings"
	"testing"
)

func TestJavascriptChangesThatMatterForIndexing(t *testing.T) {
	const page = "https://site.ua/a"
	for name, test := range map[string]struct {
		change   javascriptChange
		evidence string // порожньо — не проблема
		priority string
	}{
		"прибирає noindex":            {javascriptChange{RawRobots: "noindex, follow", Robots: "index, follow"}, "JavaScript намагається його прибрати", issueHigh},
		"прибирає none":               {javascriptChange{RawRobots: "none"}, "намагається його прибрати", issueHigh},
		"прибирає для googlebot":      {javascriptChange{RawRobots: "googlebot: noindex"}, "намагається його прибрати", issueHigh},
		"додає noindex":               {javascriptChange{RawRobots: "index", Robots: "noindex"}, "JavaScript додає noindex", issueHigh},
		"додає nosnippet":             {javascriptChange{Robots: "max-snippet:0"}, "JavaScript додає nosnippet", issueMedium},
		"змінює canonical":            {javascriptChange{RawCanonical: "/a", Canonical: "/b"}, "Canonical після JavaScript: /b", issueHigh},
		"прибирає canonical":          {javascriptChange{RawCanonical: "/a"}, "JavaScript прибирає canonical", issueMedium},
		"додає чужий canonical":       {javascriptChange{Canonical: "https://site.ua/"}, "JavaScript додає canonical на іншу адресу", issueMedium},
		"додає власний canonical":     {javascriptChange{Canonical: "https://site.ua/a"}, "", ""},
		"та сама адреса інакше":       {javascriptChange{RawCanonical: "/a", Canonical: "https://SITE.ua/a#x"}, "", ""},
		"порядок і дозволи":           {javascriptChange{RawRobots: "index, follow", Robots: "max-image-preview:large"}, "", ""},
		"інший бот":                   {javascriptChange{Robots: "googlebot-news: noindex"}, "", ""},
		"noindex лишився в заголовку": {javascriptChange{RawRobots: "noindex", Header: "noindex"}, "X-Robots-Tag теж забороняє", issueHigh},
	} {
		t.Run(name, func(t *testing.T) {
			change := test.change
			change.URL, change.RawComplete, change.DOMComplete = page, true, true
			if found := change.classify(); found != (test.evidence != "") {
				t.Fatalf("знайдено %v: %+v", found, change)
			}
			if test.evidence != "" && (!strings.Contains(change.evidence(), test.evidence) || change.priority() != test.priority) {
				t.Fatalf("%s: %s", change.priority(), change.evidence())
			}
		})
	}
	// Обірваний DOM не доводить, що тег зник.
	partial := javascriptChange{URL: page, RawRobots: "noindex", RawCanonical: "/a", RawComplete: true}
	if partial.classify() {
		t.Fatalf("неповний DOM: %+v", partial)
	}
}
