package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// javascriptChange — різниця між відповіддю сервера та сторінкою після JavaScript.
type javascriptChange struct {
	ID                       int64
	URL                      string
	RawRobots, Robots        string
	RawCanonical, Canonical  string
	Header                   string
	RawComplete, DOMComplete bool
	removed, added           bool
	canonical                string
	directives               []string
}

// indexRestrictions залишає лише заборони, які стосуються Google. Порядок і
// дозволи на кшталт index чи follow нічого не змінюють.
func indexRestrictions(robots string) map[string]bool {
	found := map[string]bool{}
	for _, part := range strings.Split(strings.ToLower(robots), ",") {
		directive := strings.TrimSpace(part)
		if scope, rest, scoped := strings.Cut(directive, ":"); scoped && strings.HasPrefix(scope, "googlebot") {
			if strings.TrimSpace(scope) != "googlebot" {
				continue
			}
			directive = strings.TrimSpace(rest)
		}
		switch strings.ReplaceAll(directive, " ", "") {
		case "noindex", "nofollow", "nosnippet":
			found[directive] = true
		case "none":
			found["noindex"], found["nofollow"] = true, true
		case "max-snippet:0":
			found["nosnippet"] = true
		}
	}
	return found
}

func (c *javascriptChange) classify() bool {
	raw, rendered := indexRestrictions(c.RawRobots), indexRestrictions(c.Robots)
	c.removed = raw["noindex"] && !rendered["noindex"] && c.DOMComplete
	c.added = !raw["noindex"] && rendered["noindex"]
	for _, name := range []string{"nofollow", "nosnippet"} {
		if raw[name] && !rendered[name] && c.DOMComplete {
			c.directives = append(c.directives, "JavaScript прибирає "+name)
		} else if !raw[name] && rendered[name] {
			c.directives = append(c.directives, "JavaScript додає "+name)
		}
	}
	before, after := canonicalKey(c.URL, c.RawCanonical), canonicalKey(c.URL, c.Canonical)
	switch {
	case before == after:
	case before != "" && after != "":
		c.canonical = "JavaScript змінює canonical"
	case after == "" && c.DOMComplete:
		c.canonical = "JavaScript прибирає canonical"
	case before == "" && after != canonicalKey(c.URL, c.URL):
		// Canonical на саму сторінку, доданий JavaScript, нічого не псує.
		c.canonical = "JavaScript додає canonical на іншу адресу"
	}
	return c.removed || c.added || c.canonical != "" || len(c.directives) > 0
}

func canonicalKey(page, canonical string) string {
	if strings.TrimSpace(canonical) == "" {
		return ""
	}
	return resolveListing(page, canonical)
}

func (c javascriptChange) priority() string {
	if c.removed || c.added || c.canonical == "JavaScript змінює canonical" {
		return issueHigh
	}
	return issueMedium
}

func (c javascriptChange) evidence() string {
	var lines []string
	if c.removed {
		lines = append(lines, "noindex є у вихідному HTML, а JavaScript намагається його прибрати. Побачивши noindex, Google може не виконувати JavaScript, і сторінка лишиться поза пошуком.")
	}
	if c.added {
		lines = append(lines, "У вихідному HTML заборони немає, але JavaScript додає noindex. Після обробки сторінки Google прибере її з пошуку.")
	}
	lines = append(lines, c.directives...)
	if c.canonical != "" {
		lines = append(lines, c.canonical)
	}
	if c.removed || c.added || len(c.directives) > 0 {
		lines = append(lines, "Robots у вихідному HTML: "+orDash(c.RawRobots), "Robots після JavaScript: "+orDash(c.Robots))
	}
	if c.canonical != "" {
		lines = append(lines, "Canonical у вихідному HTML: "+orDash(c.RawCanonical), "Canonical після JavaScript: "+orDash(c.Canonical))
	}
	if c.removed && indexRestrictions(c.Header)["noindex"] {
		lines = append(lines, "HTTP-заголовок X-Robots-Tag теж забороняє індексацію: "+c.Header)
	}
	return strings.Join(lines, "\n")
}

func orDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "немає"
	}
	return value
}

func loadJavascriptChanges(ctx context.Context, q reportQuerier, id string) ([]javascriptChange, error) {
	rows, err := q.Query(ctx, `SELECT r.target_id,r.safe_url,COALESCE(r.rendering->'raw'->>'robots',''),COALESCE(r.rendering->'rendered'->>'robots',''),
		COALESCE(r.rendering->'raw'->>'canonical',''),COALESCE(r.rendering->'rendered'->>'canonical',''),COALESCE(r.x_robots_tag,''),
		COALESCE((r.rendering->'raw'->>'complete')::BOOLEAN,FALSE),COALESCE((r.rendering->'rendered'->>'complete')::BOOLEAN,FALSE)
		FROM audit_results r WHERE r.run_id=$1 AND `+parsedPagePredicate+` AND r.rendering->>'status' IN ('completed','partial')
		AND r.rendering->'raw' IS NOT NULL AND r.rendering->'rendered' IS NOT NULL
		AND (r.rendering->'raw'->>'robots' IS DISTINCT FROM r.rendering->'rendered'->>'robots' OR r.rendering->'raw'->>'canonical' IS DISTINCT FROM r.rendering->'rendered'->>'canonical')
		ORDER BY r.target_id`, id)
	if err != nil {
		return nil, err
	}
	var changes []javascriptChange
	var c javascriptChange
	_, err = pgx.ForEachRow(rows, []any{&c.ID, &c.URL, &c.RawRobots, &c.Robots, &c.RawCanonical, &c.Canonical, &c.Header, &c.RawComplete, &c.DOMComplete}, func() error {
		change := c
		if change.RawComplete && change.classify() {
			changes = append(changes, change)
		}
		return nil
	})
	return changes, err
}

func javascriptIndexingRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	changes, err := loadJavascriptChanges(ctx, q, id)
	if err != nil {
		return err
	}
	for _, change := range changes {
		if err = visit(auditIssueRow{TargetID: change.ID, URL: change.URL, HTTP: "200", Evidence: change.evidence(), Priority: change.priority()}); err != nil {
			return err
		}
	}
	return nil
}

func javascriptIndexingSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	changes, err := loadJavascriptChanges(ctx, q, id)
	if err != nil || len(changes) == 0 {
		return "", err
	}
	var removed, added, canonical, other int
	for _, change := range changes {
		switch {
		case change.removed:
			removed++
		case change.added:
			added++
		case change.canonical != "":
			canonical++
		default:
			other++
		}
	}
	return fmt.Sprintf("Прибирає noindex: %d. Додає noindex: %d. Змінює canonical: %d. Інші заборони: %d.", removed, added, canonical, other), nil
}
