# SEO Auditor

[![CI](https://github.com/igor-zatochniy/seo-auditor/actions/workflows/ci.yml/badge.svg)](https://github.com/igor-zatochniy/seo-auditor/actions/workflows/ci.yml) [![Release](https://img.shields.io/github/v/release/igor-zatochniy/seo-auditor)](https://github.com/igor-zatochniy/seo-auditor/releases/latest) [![License: MIT](https://img.shields.io/badge/license-MIT-265343)](LICENSE)

**Shows what to fix on a website first.** It crawls the site, runs 51 technical checks and turns the findings into an ordered plan: what to change, who does it and how much the score will grow.

**[Download for Windows](https://github.com/igor-zatochniy/seo-auditor/releases/latest)** · **[Try the demo](https://igor-zatochniy.github.io/portfolio/seo-auditor/)** · **[Sample client report, PDF](docs/sample-report-en.pdf)** · [Telegram bot](https://t.me/seoauditor_ua_bot?start=auditor)

![Fix plan: score 86, eleven fixes raise it to 99, a category closed from Google comes first](docs/images/plan.webp)

- **A plan instead of a list.** First come the pages that Google or a visitor cannot open: a closed category, a server error, broken links. Images without alt text wait. Every fix comes with proof and a ready task for a developer or an editor.
- **A report you can send to a client,** in English or Ukrainian. PDF with the score before and after, a map of the site, the fixes, access for AI search and your contact on every page.
- **Proof that the work is done.** Mark fixes as done, and the program checks the changed pages or the whole site again and shows what is closed and what is left.
- **AI visibility.** Which search bots of ChatGPT, Perplexity, Claude and Google may read each page, which page answers each query and what it lacks. Citations are only counted when you import real observations.
- **Runs on your computer.** Free, no sign-up, no paid APIs. Obeys robots.txt and slows down when the site does.

## Tested on a shop with known mistakes

| | |
| --- | --- |
| Site | Demo shop, 257 pages, 17 kinds of planted mistakes |
| Found | All 17 kinds, with the right number of addresses for each |
| Time | 10 seconds for a local site |
| First in the plan | The category closed with `noindex`, then four products whose canonical points to the home page, a server error and broken links |
| Result | The PDF report of this audit [in English](docs/sample-report-en.pdf) and [in Ukrainian](docs/sample-report.pdf) |

More than 650 automated tests cover the crawler, the checks, PostgreSQL and the browser part. The interface is in Ukrainian.

## Run it

**Windows:** [download](https://github.com/igor-zatochniy/seo-auditor/releases/latest), install, open. Docker is not needed.

**Docker on Windows:** clone the repository and open `start-auditor.cmd`. It creates the keys, starts PostgreSQL and the program, and opens the browser.

Built with Go, PostgreSQL and optional Chromium: a bounded worker pool, a request rate for each host, protection against requests to private networks, and audits that continue after a restart.

Documentation, in Ukrainian: [guide](docs/guide.md) · [all checks](docs/problem-checks.md) · [score and plan](docs/plan-and-score.md) · [AI bot access](docs/ai-discoverability-policy.md) · [Windows program](docs/windows-app.md) · [security](docs/security.md)

[MIT](LICENSE) © Igor Zatochniy
