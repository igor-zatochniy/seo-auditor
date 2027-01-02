package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/international"
	"github.com/jackc/pgx/v5"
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

var failureReasons = []struct{ mark, text string }{
	{errorCodeBotChallenge + ":", "Захист сайту показав аудитору перевірку на робота замість сторінки"},
	{errorCodeRateLimited + ":", "Сайт обмежив кількість запитів, тому сторінку не перевірено"},
	{errorCodeMissingContentType + ":", "Сервер не вказав тип документа (немає заголовка Content-Type)"},
	{"cannot parse HTML for ", "Сервер почав віддавати сторінку, але не віддав її до кінця: %s"},
	{"cannot verify robots.txt for ", "robots.txt: %s"},
}

var failureCauses = []struct{ mark, text string }{
	{"no such host", "такого домену не існує"}, {"deadline exceeded", "сервер не відповів вчасно"}, {"timeout", "сервер не відповів вчасно"},
	{"connection refused", "сервер відхилив з'єднання"}, {"connection reset", "сервер розірвав з'єднання"}, {"EOF", "сервер розірвав з'єднання"},
	{"x509:", "проблема із сертифікатом HTTPS"}, {"tls:", "не вдалося встановити захищене з'єднання HTTPS"},
	{"stopped after", "забагато редиректів"},
}

// failureReason пояснює, чому сторінку не перевірено. Невідому причину залишає
// як є, але без внутрішніх подробиць і повторення адреси.
func failureReason(message string) string {
	cause := message
	if _, rest, found := strings.Cut(message, " for http"); found {
		if _, tail, ok := strings.Cut(rest, ": "); ok {
			cause = tail
		}
	}
	known := false
	for _, reason := range failureCauses {
		if strings.Contains(cause, reason.mark) {
			cause, known = reason.text, true
			break
		}
	}
	for _, reason := range failureReasons {
		if !strings.Contains(message, reason.mark) {
			continue
		}
		if !strings.Contains(reason.text, "%s") {
			return reason.text
		}
		if known {
			return fmt.Sprintf(reason.text, cause)
		}
	}
	if known {
		return strings.ToUpper(cause[:len("с")]) + cause[len("с"):]
	}
	return cause
}

// countListedElsewhere рахує сторінки, які звіт уже показав в інших проблемах.
func countListedElsewhere(ctx context.Context, q reportQuerier, id, where, elsewhere string) (total, listed int, err error) {
	err = q.QueryRow(ctx, `SELECT COUNT(*),COUNT(*) FILTER(WHERE `+elsewhere+`) FROM audit_results r
		LEFT JOIN audit_site_nodes n ON n.run_id=r.run_id AND n.target_id=r.target_id LEFT JOIN audit_site_crawls sc ON sc.run_id=r.run_id
		WHERE r.run_id=$1 AND `+where, id).Scan(&total, &listed)
	return total, listed, err
}

func http4xxSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	total, listed, err := countListedElsewhere(ctx, q, id, resultFilters["4xx"], issue4xxElsewhere)
	if err != nil || listed == 0 {
		return "", err
	}
	return fmt.Sprintf("Сторінок із кодом 4xx: %d. Із них %d уже є в проблемах «Внутрішні посилання ведуть на неіснуючу сторінку», «Ланцюжки, петлі та редиректи на помилку» або «У sitemap помилкові адреси», тому тут їх не повторено.", total, listed), nil
}

func canonicalOtherSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	where := resultFilters["canonical_other"] + issueNotClosed
	total, listed, err := countListedElsewhere(ctx, q, id, where, issueCanonicalElsewhere)
	if err != nil {
		return "", err
	}
	_, variants, err := countListedElsewhere(ctx, q, id, where+" AND NOT "+issueCanonicalElsewhere, issueCanonicalVariant)
	if err != nil {
		return "", err
	}
	wrong, err := loadWrongCanonicals(ctx, q, id)
	if err != nil {
		return "", err
	}
	for _, page := range wrong {
		if !page.Sitemap && !page.Blocked {
			listed++
		}
	}
	if listed+variants == 0 {
		return "", nil
	}
	text := fmt.Sprintf("Сторінок із canonical на іншу адресу: %d.", total)
	if variants > 0 {
		text += fmt.Sprintf(" З них %d — адреси з параметрами, які вказують на ту саму сторінку без них: так і має бути.", variants)
	}
	if listed > 0 {
		text += fmt.Sprintf(" Ще %d уже є в інших проблемах про sitemap, пагінацію та canonical, тому тут їх не повторено.", listed)
	}
	return text, nil
}

// resourceIssueRows дає один рядок на битий файл або посилання, а не на
// кожну сторінку, де він трапляється.
func resourceIssueRows(where string) issueSource {
	return func(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
		rows, err := q.Query(ctx, `SELECT COALESCE(x.sample_pages[1],0),x.safe_url,x.status_code,x.kind,x.error,x.anchor,x.pages,x.sample_pages,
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
			if err = rows.Scan(&row.TargetID, &row.URL, &code, &kind, &reason, &anchor, &pages, &row.Pages, &samples); err != nil {
				return err
			}
			row.Reach = pages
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

// siteVariantResource — адреса того самого сайту з іншим протоколом або www.
const siteVariantResource = `COALESCE(regexp_replace(substring(x.safe_url FROM '^https?://([^/?#]+)'),'^www\.','')=
	(SELECT regexp_replace(substring(v.origin FROM '^https?://([^/?#]+)'),'^www\.','') FROM audit_site_crawls v WHERE v.run_id=$1),FALSE)`

// Однотипні посилання перевіряються вибірково: інша версія сайту відповідає однаково.
const redirectedSiteVariant = `x.state='redirect' OR x.state='unverified' AND x.error='similar' AND EXISTS(SELECT 1 FROM audit_resources y
	WHERE y.run_id=$1 AND y.kind='external' AND y.state='redirect' AND y.safe_url LIKE substring(x.safe_url FROM '^https?://[^/?#]+')||'/%')`

// Видалену сторінку, яку аудит перевірив за основною адресою, вже є у списку.
const brokenSiteVariant = `x.state='broken' AND NOT EXISTS(SELECT 1 FROM audit_site_nodes n JOIN audit_results r ON r.run_id=n.run_id AND r.target_id=n.target_id
	WHERE n.run_id=$1 AND n.safe_url=s.origin||regexp_replace(x.safe_url,'^https?://[^/?#]+','') AND r.status_code BETWEEN 400 AND 499)`

// siteVariantRows показує посилання на іншу версію адреси сайту. Саму сторінку
// перевірено за основною адресою, але посилання веде до неї через зайвий крок.
func siteVariantRows(where string) issueSource {
	return func(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
		rows, err := q.Query(ctx, `SELECT COALESCE(x.sample_pages[1],0),x.safe_url,x.status_code,x.error,x.anchor,x.pages,x.sample_pages,s.origin,
			x.pages>=10 AND x.pages*2>=(SELECT COUNT(*) FROM audit_results t WHERE t.run_id=$1 AND t.scan_status='completed' AND t.status_code=200),
			ARRAY(SELECT n.safe_url FROM unnest(x.sample_pages[1:3]) WITH ORDINALITY p(id,position) JOIN audit_site_nodes n ON n.run_id=x.run_id AND n.target_id=p.id ORDER BY p.position)
			FROM audit_resources x JOIN audit_site_crawls s ON s.run_id=x.run_id
			WHERE x.run_id=$1 AND x.kind='external' AND `+siteVariantResource+` AND (`+where+`) ORDER BY x.pages DESC,x.safe_url`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row auditIssueRow
			var code *int
			var reason, anchor, origin string
			var pages int
			var mostly bool
			var samples []string
			if err = rows.Scan(&row.TargetID, &row.URL, &code, &reason, &anchor, &pages, &row.Pages, &origin, &mostly, &samples); err != nil {
				return err
			}
			row.Reach = pages
			if code != nil {
				row.HTTP = strconv.Itoa(*code)
			}
			lines := []string{"Інша версія адреси сайту: основна — " + origin, fmt.Sprintf("Посилань зі сторінок: %d", pages)}
			if label := resourceReasonLabels[reason]; label != "" && reason != "similar" {
				lines[0] += ". Перевірка: " + label
			}
			if mostly {
				lines[1] += " — більшість сайту, тож шукайте посилання в меню, підвалі або шаблоні"
			}
			for i, sample := range samples {
				line := "зі сторінки " + redactURL(sample)
				if i == 0 && anchor != "" {
					line += " («" + anchor + "»)"
				}
				lines = append(lines, line)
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
// canonical поступилися іншій адресі або мають noindex, пропускаємо: Google їх не показує.
func hreflangIssueRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	var declared bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM audit_results WHERE run_id=$1 AND jsonb_array_length(COALESCE(international->'links','[]'::JSONB))>0)
		OR EXISTS(SELECT 1 FROM audit_sitemap_hreflang WHERE run_id=$1)`, id).Scan(&declared); err != nil || !declared {
		return err
	}
	hidden, err := q.Query(ctx, `SELECT r.target_id FROM audit_results r WHERE r.run_id=$1 AND `+parsedPagePredicate+` AND r.geo_signals->'search'->>'google_indexing'='blocked'`, id)
	if err != nil {
		return err
	}
	noindex := map[int64]bool{}
	var target int64
	if _, err = pgx.ForEachRow(hidden, []any{&target}, func() error { noindex[target] = true; return nil }); err != nil {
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
			if page.HTTP == nil || *page.HTTP != 200 || noindex[page.TargetID] || page.HTML != nil && page.HTML.CanonicalFingerprint != "" && page.HTML.CanonicalFingerprint != page.Fingerprint {
				continue
			}
			if evidence := hreflangEvidence(page.Issues); evidence != "" {
				if err = visit(auditIssueRow{TargetID: page.TargetID, URL: page.URL, HTTP: "200", Evidence: evidence}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// hreflangEvidence починає з помилки на самій сторінці, а однакові помилки мовних версій збирає в один рядок:
// коли сторінка забула вказати себе, назад на неї не посилається жодна з десятка версій.
func hreflangEvidence(issues []international.Issue) string {
	type version struct{ language, url string }
	var messages []string
	versions := map[string][]version{}
	for _, own := range [...]bool{true, false} {
		for _, issue := range issues {
			if issue.Severity != "error" || (issue.Language == "") != own {
				continue
			}
			if !slices.Contains(messages, issue.Message) {
				messages = append(messages, issue.Message)
			}
			if v := (version{issue.Language, issue.URL}); !own && !slices.Contains(versions[issue.Message], v) {
				versions[issue.Message] = append(versions[issue.Message], v)
			}
		}
	}
	var lines []string
	for _, message := range messages {
		found := versions[message]
		if len(found) <= 2 {
			for _, v := range found {
				lines = append(lines, message+" "+v.language+": "+v.url)
			}
			if len(found) == 0 {
				lines = append(lines, message)
			}
			continue
		}
		languages := make([]string, 0, len(found))
		for _, v := range found {
			languages = append(languages, v.language)
		}
		more := ""
		if len(languages) > 12 {
			languages, more = languages[:12], fmt.Sprintf(" та ще %d", len(languages)-12)
		}
		lines = append(lines, fmt.Sprintf("%s Мови: %s%s. Наприклад, %s: %s", message, strings.Join(languages, ", "), more, found[0].language, found[0].url))
	}
	if hidden := len(lines) - maxIssueRowDetails; hidden > 0 {
		lines = append(lines[:maxIssueRowDetails], fmt.Sprintf("Ще помилок: %d", hidden))
	}
	return strings.Join(lines, "\n")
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
		if err = visit(auditIssueRow{TargetID: competing[0], URL: urls[competing[0]], HTTP: "200", Evidence: strings.Join(lines, "\n"), Pages: competing}); err != nil {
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
