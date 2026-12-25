module github.com/igor-zatochniy/seo-auditor

go 1.26.12

// v0.14.2 with a per-browser transport hook; see third_party/chromedp/SECURITY-PATCH.md.
replace github.com/chromedp/chromedp => ./third_party/chromedp

require (
	github.com/chromedp/cdproto v0.0.0-20250724212937-08a3db8b4327
	github.com/chromedp/chromedp v0.14.2
	github.com/go-json-experiment/json v0.0.0-20250725192818-e39067aee2d2
	github.com/gobwas/ws v1.5.0
	github.com/jackc/pgx/v5 v5.11.0
	github.com/mfonda/simhash v0.0.0-20151007195837-79f94a1100d6
	github.com/pressly/goose/v3 v3.28.0
	github.com/wailsapp/go-webview2 v1.0.23
	golang.org/x/image v0.46.0
	golang.org/x/net v0.64.0
	golang.org/x/sys v0.50.0
	golang.org/x/text v0.44.0
	golang.org/x/time v0.16.0
)

require (
	github.com/chromedp/sysutil v1.1.0 // indirect
	github.com/gobwas/httphead v0.1.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/jchv/go-winloader v0.0.0-20210711035445-715c2860da7e // indirect
	github.com/mfridman/interpolate v0.0.2 // indirect
	github.com/sethvargo/go-retry v0.4.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
)
