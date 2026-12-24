package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/international"
)

const (
	thinContentWords   = 100
	maxIssueRowDetails = 5
)

var resourceKindLabels = map[string]string{"image": "Картинка", "script": "Скрипт", "style": "Стиль", "file": "Файл", "external": "Посилання"}

var resourceReasonLabels = map[string]string{
	"dns": "такого домену не існує", "dns_local": "домен існує, але ваша мережа його не знаходить: відкрийте посилання вручну",
	"dns_unconfirmed": "домен не знайдено, але підтвердити це не вдалося: відкрийте посилання вручну", "html_instead": "замість файлу відкривається HTML-сторінка",
	"timeout": "сервер не відповів вчасно", "tls": "проблема із сертифікатом HTTPS", "connection": "з'єднання не вдалося",
	"refused": "сайт не дозволяє автоматичну перевірку", "http_error": "нестандартна відповідь сервера",
	"robots": "заборонено robots.txt", "robots_unavailable": "robots.txt недоступний",
	"similar": "однотипне посилання: перевірено лише кілька таких", "redirect_loop": "забагато редиректів", "redirect_invalid": "некоректний редирект",
	"request_failed": "запит не вдався",
}

// resourceIssueRows дає один рядок на битий файл або посилання, а не на
// кожну сторінку, де він трапляється.
func resourceIssueRows(where string) func(context.Context, reportQuerier, string, func(auditIssueRow) error) error {
	return func(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
		rows, err := q.Query(ctx, `SELECT COALESCE(x.sample_pages[1],0),x.safe_url,x.status_code,x.kind,x.error,x.anchor,x.pages,
			ARRAY(SELECT n.safe_url FROM unnest(x.sample_pages[1:3]) WITH ORDINALITY s(id,position) JOIN audit_site_nodes n ON n.run_id=x.run_id AND n.target_id=s.id ORDER BY s.position)
			FROM audit_resources x WHERE x.run_id=$1 AND (`+where+`) ORDER BY x.pages DESC,x.safe_url`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row auditIssueRow
			var code *int
			var kind, reason, anchor string
			var pages int
			var samples []string
			if err = rows.Scan(&row.TargetID, &row.URL, &code, &kind, &reason, &anchor, &pages, &samples); err != nil {
				return err
			}
			if code != nil {
				row.HTTP = strconv.Itoa(*code)
			}
			lines := []string{resourceKindLabels[kind]}
			if label := resourceReasonLabels[reason]; label != "" {
				lines[0] += ": " + label
			}
			if anchor != "" {
				lines = append(lines, "Текст посилання: "+anchor)
			}
			lines = append(lines, fmt.Sprintf("На скількох сторінках: %d", pages))
			for _, sample := range samples {
				lines = append(lines, "на сторінці "+redactURL(sample))
			}
			row.Evidence = strings.Join(lines, "\n")
			if err = visit(row); err != nil {
				return err
			}
		}
		return rows.Err()
	}
}

// hreflangIssueRows показує лише доведені помилки. Сторінки, які через
// canonical поступилися іншій адресі, пропускаємо: Google їх не показує.
func hreflangIssueRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	var declared bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM audit_results WHERE run_id=$1 AND jsonb_array_length(COALESCE(international->'links','[]'::JSONB))>0)
		OR EXISTS(SELECT 1 FROM audit_sitemap_hreflang WHERE run_id=$1)`, id).Scan(&declared); err != nil || !declared {
		return err
	}
	for after, more := int64(0), true; more; {
		var pages []international.Page
		var err error
		if pages, more, err = loadInternationalPages(ctx, q, id, after); err != nil {
			return err
		}
		for _, page := range pages {
			after = page.TargetID
			if page.HTTP == nil || *page.HTTP != 200 || page.HTML != nil && page.HTML.CanonicalFingerprint != "" && page.HTML.CanonicalFingerprint != page.Fingerprint {
				continue
			}
			lines, seen, hidden := []string{}, map[string]bool{}, 0
			for _, issue := range page.Issues {
				if issue.Severity != "error" {
					continue
				}
				line := issue.Message
				if issue.Language != "" {
					line += " " + issue.Language + ": " + issue.URL
				}
				if seen[line] {
					continue
				}
				seen[line] = true
				if len(lines) == maxIssueRowDetails {
					hidden++
					continue
				}
				lines = append(lines, line)
			}
			if len(lines) == 0 {
				continue
			}
			if hidden > 0 {
				lines = append(lines, fmt.Sprintf("Ще помилок: %d", hidden))
			}
			if err = visit(auditIssueRow{TargetID: page.TargetID, URL: page.URL, HTTP: "200", Evidence: strings.Join(lines, "\n")}); err != nil {
				return err
			}
		}
	}
	return nil
}

// duplicateIssueRows дає один рядок на групу схожих сторінок.
func duplicateIssueRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	_, clusters, err := loadDuplicateAnalysis(ctx, q, id)
	if err != nil {
		return err
	}
	wanted := []int64{}
	for _, cluster := range clusters {
		if duplicateClusterIsIssue(cluster) {
			wanted = append(wanted, cluster.TargetIDs...)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	urls := map[int64]string{}
	rows, err := q.Query(ctx, `SELECT r.target_id,r.safe_url FROM audit_results r WHERE r.run_id=$1 AND r.target_id=ANY($2::BIGINT[]) AND `+fmt.Sprintf(issueIndexableScope, "r"), id, wanted)
	if err != nil {
		return err
	}
	for rows.Next() {
		var target int64
		var address string
		if err = rows.Scan(&target, &address); err != nil {
			rows.Close()
			return err
		}
		urls[target] = redactURL(address)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, cluster := range clusters {
		if !duplicateClusterIsIssue(cluster) {
			continue
		}
		// Закриті від індексації та поступлені через canonical копії не конкурують.
		competing := slices.DeleteFunc(slices.Clone(cluster.TargetIDs), func(target int64) bool { return urls[target] == "" })
		if len(competing) < 2 {
			continue
		}
		title := "Схожий текст"
		if cluster.Kind == "exact" {
			title = "Однаковий текст"
		}
		if cluster.Similarity > 0 {
			title += fmt.Sprintf(" (збіг від %d%%)", cluster.Similarity)
		}
		lines := []string{fmt.Sprintf("%s, сторінок у групі: %d", title, len(competing))}
		shown := competing[1:min(len(competing), maxIssueRowDetails+1)]
		for _, target := range shown {
			lines = append(lines, urls[target])
		}
		if rest := len(competing) - 1 - len(shown); rest > 0 {
			lines = append(lines, fmt.Sprintf("Ще сторінок: %d", rest))
		}
		if err = visit(auditIssueRow{TargetID: competing[0], URL: urls[competing[0]], HTTP: "200", Evidence: strings.Join(lines, "\n")}); err != nil {
			return err
		}
	}
	return nil
}

var securityHeaderChecks = []struct{ key, title, explain string }{
	{"hsts", "Strict-Transport-Security (HSTS)", "браузер завжди відкриватиме сайт через HTTPS"},
	{"csp", "Content-Security-Policy (CSP)", "обмежує сторонні скрипти, які може вставити зловмисник"},
	{"nosniff", "X-Content-Type-Options: nosniff", "забороняє браузеру вгадувати тип файлу"},
	{"frame", "X-Frame-Options або frame-ancestors", "не дає вбудувати сайт у чужу сторінку"},
	{"referrer", "Referrer-Policy", "обмежує, що чужі сайти дізнаються про ваші адреси"},
}

// securityIssueRows дає один рядок на заголовок: він налаштовується для всього
// сайту разом, а не для кожної сторінки.
func securityIssueRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	for _, check := range securityHeaderChecks {
		scope := ""
		if check.key == "hsts" {
			// На HTTP браузер цей заголовок ігнорує.
			scope = " AND r.safe_url LIKE 'https://%'"
		}
		var total, missing int
		var target *int64
		var address *string
		if err := q.QueryRow(ctx, `SELECT COUNT(*),COUNT(*) FILTER(WHERE v.missing),MIN(v.target_id) FILTER(WHERE v.missing),
			(ARRAY_AGG(v.safe_url ORDER BY v.target_id) FILTER(WHERE v.missing))[1]
			FROM (SELECT r.target_id,r.safe_url,r.checks->'security'->>$2='false' missing FROM audit_results r
			 WHERE r.run_id=$1 AND `+parsedPagePredicate+` AND r.checks->'security'->>$2 IS NOT NULL`+scope+`) v`, id, check.key).Scan(&total, &missing, &target, &address); err != nil {
			return err
		}
		if missing == 0 || target == nil || address == nil {
			continue
		}
		evidence := fmt.Sprintf("Немає %s — %s.\nСторінок без заголовка: %d із %d", check.title, check.explain, missing, total)
		if err := visit(auditIssueRow{TargetID: *target, URL: *address, HTTP: "200", Evidence: evidence}); err != nil {
			return err
		}
	}
	return nil
}
