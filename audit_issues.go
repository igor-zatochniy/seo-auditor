package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"html/template"
	"io"
	"strconv"
	"time"
)

const maxIssueRowsInHTML = 200

const (
	issueCritical = "critical"
	issueHigh     = "high"
	issueMedium   = "medium"
	issueLow      = "low"
)

var issuePriorities = []struct{ Key, Label string }{
	{issueCritical, "Критичний"}, {issueHigh, "Високий"}, {issueMedium, "Середній"}, {issueLow, "Низький"},
}

func issuePriorityLabel(priority string) string {
	for _, p := range issuePriorities {
		if p.Key == priority {
			return p.Label
		}
	}
	return priority
}

// auditIssue описує одну перевірку: SQL-умову над audit_results r, доказ для
// конкретного URL та дію. Умови є константами коду, не вхідними даними.
type auditIssue struct {
	Key      string
	Priority string
	Title    string
	Fix      string
	where    string
	evidence string
	order    string
	// rows замінює SQL-умову, якщо проблему рахує код або вона стосується не сторінок.
	rows func(context.Context, reportQuerier, string, func(auditIssueRow) error) error
}

// Дублікати рахуються лише серед сторінок, які можуть конкурувати у видачі.
const issueIndexableScope = `%[1]s.scan_status='completed' AND %[1]s.status_code=200 AND COALESCE(%[1]s.geo_signals->'search'->>'google_indexing','')<>'blocked' AND (COALESCE(%[1]s.canonical_url,'')='' OR %[1]s.is_self_canonical)`

func duplicateIssueWhere(field string) string {
	return fmt.Sprintf(issueIndexableScope, "r") + ` AND COALESCE(r.` + field + `,'')<>'' AND r.` + field +
		` IN (SELECT d.` + field + ` FROM audit_results d WHERE d.run_id=$1 AND ` + fmt.Sprintf(issueIndexableScope, "d") +
		` AND COALESCE(d.` + field + `,'')<>'' GROUP BY d.` + field + ` HAVING COUNT(*)>1)`
}

// issueLinkSources пояснює, де саме стоїть посилання. Одне посилання в меню або
// підвалі є на всіх сторінках, тому це одна проблема, а не сотні рядків.
const issueLinkSources = `concat_ws(E'\n','Посилань зі сторінок: '||n.internal_inlinks_count||CASE WHEN n.internal_inlinks_count>=10
	 AND n.internal_inlinks_count*2>=(SELECT COUNT(*) FROM audit_results tr WHERE tr.run_id=r.run_id AND tr.scan_status='completed' AND tr.status_code=200)
	 THEN ' — більшість сайту, тож шукайте посилання в меню, підвалі або шаблоні' ELSE '' END,
	(SELECT string_agg(x.line,E'\n' ORDER BY x.id) FROM (SELECT DISTINCT ON (e.from_target_id) e.from_target_id id,
	 'зі сторінки '||src.safe_url||CASE WHEN e.anchor_text<>'' THEN ' («'||e.anchor_text||'»)' ELSE '' END line
	 FROM audit_site_edges e JOIN audit_site_nodes src ON src.run_id=e.run_id AND src.target_id=e.from_target_id
	 WHERE e.run_id=r.run_id AND e.to_fingerprint=n.url_fingerprint AND e.is_internal AND e.kind='link' AND e.from_target_id<>r.target_id
	 ORDER BY e.from_target_id,e.ordinal LIMIT 3) x),
	CASE WHEN n.in_sitemap THEN 'Є в sitemap' END)`

const issueLinked = `sc.graph_ready AND n.internal_inlinks_count>0`

const issueOwnWords = `(r.checks->'own'->>'words')::INT`

const issueInlinks = `concat_ws(E'\n',CASE WHEN sc.graph_ready THEN 'Внутрішніх сторінок із посиланням: '||COALESCE(n.internal_inlinks_count,0) END,CASE WHEN n.in_sitemap THEN 'Є в sitemap' END)`

const issueBrokenCanonical = `FROM audit_site_nodes cn JOIN audit_results cr ON cr.run_id=cn.run_id AND cr.target_id=cn.target_id
	WHERE cn.run_id=r.run_id AND cr.status_code<>200 AND cn.url_fingerprint IN (SELECT decode(f,'hex') FROM jsonb_array_elements_text(
	CASE WHEN jsonb_typeof(r.url_signals->'html'->'fingerprints')='array' THEN r.url_signals->'html'->'fingerprints' ELSE '[]'::JSONB END) f)`

var auditIssues = []auditIssue{
	{Key: "http_5xx", Priority: issueCritical, Title: "Помилка сервера (5xx)",
		Fix:   "Знайдіть причину в журналах сервера або застосунку, виправте її та повторно перевірте сторінку. Тривалі 5xx призводять до випадіння сторінок з індексу.",
		where: resultFilters["5xx"], evidence: issueInlinks},
	{Key: "request_failed", Priority: issueCritical, Title: "Сторінка не відповідає",
		Fix:   "Перевірте доступність адреси, DNS, TLS-сертифікат і час відповіді сервера. Якщо сторінка відкривається у браузері, перевірте, чи не блокує crawler захист сайту.",
		where: "r.scan_status='failed' AND r.error_code='request_failed'", evidence: "r.error_message"},
	{Key: "robots_unavailable", Priority: issueCritical, Title: "robots.txt недоступний, сторінку не перевірено",
		Fix:   "robots.txt має повертати 200 або 404. За помилки сервера пошукові системи можуть призупинити обхід усього сайту.",
		where: "r.scan_status='failed' AND r.error_code='robots_unavailable'", evidence: "r.error_message"},
	{Key: "broken_links", Priority: issueHigh, Title: "Внутрішні посилання ведуть на неіснуючу сторінку (4xx)",
		Fix:   "Замініть або видаліть посилання на цю адресу. Якщо сторінка переїхала, налаштуйте 301 на нову. Посилання в меню чи підвалі достатньо виправити один раз у шаблоні.",
		where: resultFilters["4xx"] + " AND " + issueLinked, evidence: issueLinkSources, order: "n.internal_inlinks_count DESC,"},
	{Key: "http_4xx", Priority: issueHigh, Title: "Сторінка повертає 4xx",
		Fix:   "Приберіть адресу із sitemap, якщо сторінку видалено свідомо. Якщо вона потрібна, відновіть її або налаштуйте 301 на найближчий відповідник.",
		where: resultFilters["4xx"] + " AND (" + issueLinked + ") IS NOT TRUE", evidence: issueInlinks},
	{Key: "noindex", Priority: issueHigh, Title: "Сторінку закрито від індексації Google",
		Fix:      "Переконайтеся, що заборона свідома. Якщо сторінка має бути в пошуку, приберіть noindex/none з meta robots або X-Robots-Tag. Свідомо закриті сторінки приберіть із sitemap.",
		where:    parsedPagePredicate + " AND r.geo_signals->'search'->>'google_indexing'='blocked'",
		evidence: "concat_ws(E'\\n',NULLIF('meta robots: '||COALESCE(r.meta_robots,''),'meta robots: '),NULLIF('X-Robots-Tag: '||COALESCE(r.x_robots_tag,''),'X-Robots-Tag: '),CASE WHEN n.in_sitemap THEN 'Є в sitemap' END)"},
	{Key: "broken_resources", Priority: issueHigh, Title: "Не відкриваються картинки, файли, стилі або скрипти сайту",
		Fix:  "Поверніть файл на місце або замініть адресу на сторінках. Файл із шаблону достатньо виправити один раз.",
		rows: resourceIssueRows("x.state='broken' AND x.internal")},
	{Key: "title_missing", Priority: issueHigh, Title: "Немає title",
		Fix:   "Додайте унікальний title, який описує зміст сторінки. Орієнтир ширини — до 580 px.",
		where: parsedPagePredicate + " AND " + resultFilters["title_missing"], evidence: "CASE WHEN r.h1_count>0 THEN 'H1: '||r.h1 END"},
	{Key: "canonical_broken", Priority: issueHigh, Title: "Canonical веде на адресу, яка не повертає 200",
		Fix:   "Вкажіть у canonical кінцеву робочу адресу без редиректів і помилок.",
		where: parsedPagePredicate + " AND EXISTS(SELECT 1 " + issueBrokenCanonical + ")", evidence: "(SELECT cr.status_code||' '||COALESCE(r.canonical_url,'') " + issueBrokenCanonical + " LIMIT 1)"},
	{Key: "canonical_conflict", Priority: issueHigh, Title: "Canonical у HTML і в HTTP-заголовку різні",
		Fix:   "Залиште один canonical: або в HTML, або в заголовку Link, з однаковою адресою. За двох різних Google може проігнорувати обидва.",
		where: resultFilters["canonical_conflict"], evidence: "concat_ws(E'\\n','У HTML: '||COALESCE(NULLIF(r.canonical_url,''),r.url_signals->'html'->>'url'),(SELECT string_agg('У заголовку: '||(h->>'url'),E'\\n') FROM jsonb_array_elements(r.url_signals->'http') h))"},
	{Key: "googlebot_size", Priority: issueHigh, Title: "HTML перевищує 2 MiB",
		Fix:   "Зменште HTML: винесіть вбудовані стилі, скрипти, SVG та дані. Google може не прочитати частину сторінки після ліміту.",
		where: resultFilters["googlebot_size_risk"], evidence: "'HTML: '||r.html_raw_bytes||' bytes'"},
	{Key: "main_content_js", Priority: issueMedium, Title: "Основний текст з'являється лише після JavaScript",
		Fix:   "Віддавайте основний вміст у HTML сервера: SSR, попередня генерація або статична версія.",
		where: resultFilters["main_content_js_risk"], evidence: "'Ризик: '||(r.rendering->'main_content_dependency'->>'status')"},
	{Key: "hreflang", Priority: issueMedium, Title: "Помилки hreflang",
		Fix:  "Кожна мовна версія має посилатися на себе та на всі інші версії повними адресами, а вони — назад. Подробиці по кожній адресі є у вкладці hreflang.",
		rows: hreflangIssueRows},
	{Key: "near_duplicates", Priority: issueMedium, Title: "Майже однаковий текст на кількох сторінках",
		Fix:  "Допишіть кожній сторінці власний текст, об'єднайте їх через 301 або вкажіть canonical на головну версію. Меню та підвал у порівнянні не враховано.",
		rows: duplicateIssueRows},
	{Key: "thin_content", Priority: issueMedium, Title: "Мало власного тексту",
		Fix:   "Додайте корисний опис саме цієї сторінки або закрийте її від індексації, якщо вона службова. Меню, підвал та інші спільні блоки не враховано.",
		where: resultFilters["thin_content"], evidence: "'Власних слів: '||COALESCE(" + issueOwnWords + ",r.word_count)||CASE WHEN " + issueOwnWords + " IS NOT NULL THEN ' (усього на сторінці: '||r.word_count||')' ELSE '' END", order: "COALESCE(" + issueOwnWords + ",r.word_count),"},
	{Key: "slow_response", Priority: issueMedium, Title: "Сервер відповідає довше за секунду",
		Fix:   "Увімкніть кеш сторінок, перевірте повільні запити до бази та потужність хостингу. Час виміряно без навантаження від аудитора.",
		where: resultFilters["slow_response"], evidence: "'Перший байт: '||COALESCE(r.geo_signals->'http'->>'calm_ms',r.geo_signals->'http'->>'response_ms')||' мс'||CASE WHEN r.geo_signals->'http'->>'calm_ms' IS NOT NULL THEN ' без навантаження; '||(r.geo_signals->'http'->>'response_ms')||' мс під час обходу' ELSE '' END", order: "COALESCE((r.geo_signals->'http'->>'calm_ms')::BIGINT,(r.geo_signals->'http'->>'response_ms')::BIGINT) DESC,"},
	{Key: "broken_external", Priority: issueMedium, Title: "Не відкриваються адреси інших сайтів",
		Fix:  "Замініть адресу на робочу або приберіть посилання, скрипт чи картинку.",
		rows: resourceIssueRows("x.state='broken' AND NOT x.internal")},
	{Key: "title_duplicate", Priority: issueMedium, Title: "Однаковий title на кількох сторінках",
		Fix:   "Зробіть title унікальними або об'єднайте сторінки з однаковим призначенням.",
		where: duplicateIssueWhere("title"), evidence: "r.title", order: "r.title,"},
	{Key: "description_missing", Priority: issueMedium, Title: "Немає meta description",
		Fix:   "Додайте опис із суттю сторінки та причиною перейти на неї. Орієнтир ширини — до 920 px.",
		where: parsedPagePredicate + " AND " + resultFilters["description_missing"], evidence: "COALESCE(r.title,'')"},
	{Key: "h1_missing", Priority: issueMedium, Title: "Немає H1",
		Fix:   "Додайте один видимий H1, який називає тему сторінки.",
		where: resultFilters["h1_missing"], evidence: "COALESCE(r.title,'')"},
	{Key: "soft_404", Priority: issueMedium, Title: "Можливий soft 404",
		Fix:   "Перевірте сторінку вручну: якщо вмісту немає, сервер має повертати 404 або 410, а не 200.",
		where: resultFilters["possible_soft_404"], evidence: "concat_ws(' / ',NULLIF(r.title,''),CASE WHEN r.h1_count>0 THEN r.h1 END)"},
	{Key: "redirect_links", Priority: issueMedium, Title: "Внутрішні посилання ведуть через редирект",
		Fix:   "Замініть адреси в посиланнях на кінцеві.",
		where: resultFilters["redirects"] + " AND " + issueLinked, evidence: "'Веде на: '||COALESCE(r.redirect_url,'')||E'\\n'||" + issueLinkSources, order: "n.internal_inlinks_count DESC,"},
	{Key: "robots_blocked", Priority: issueMedium, Title: "Сторінку заблоковано robots.txt",
		Fix:   "Перевірте, чи заборона свідома. Блокування robots.txt не гарантує відсутності в індексі: для цього потрібен noindex на доступній сторінці.",
		where: resultFilters["robots_blocked"], evidence: issueInlinks},
	{Key: "orphan", Priority: issueMedium, Title: "Є в sitemap, але внутрішніх посилань не знайдено",
		Fix:   "Додайте посилання з відповідних розділів або приберіть застарілу адресу із sitemap. За неповного обходу спершу збільште ліміт сторінок.",
		where: resultFilters["orphan_candidates"] + " AND r.status_code=200", evidence: "''"},
	{Key: "viewport_missing", Priority: issueMedium, Title: "Немає meta viewport",
		Fix:   `Додайте <meta name="viewport" content="width=device-width, initial-scale=1">.`,
		where: resultFilters["viewport_absent"], evidence: "''"},
	{Key: "images_alt", Priority: issueMedium, Title: "Зображення без атрибута alt",
		Fix:   `Опишіть змістові зображення в alt; для декоративних залиште порожній alt="".`,
		where: resultFilters["images_alt"], evidence: "'Без alt: '||r.images_missing_alt||' із '||r.total_images"},
	{Key: "jsonld", Priority: issueMedium, Title: "Застереження у JSON-LD",
		Fix:   "Виправте розмітку за переліком у деталях сторінки та перевірте її валідатором.",
		where: resultFilters["jsonld_issues"], evidence: "'Застережень: '||jsonb_array_length(r.structured_data->'issues')"},
	{Key: "title_short", Priority: issueLow, Title: "Закороткий title",
		Fix:   "Доповніть title: назва товару чи послуги, важлива ознака, місто або бренд. У видачі зазвичай видно до 580 px.",
		where: parsedPagePredicate + " AND " + resultFilters["title_short"], evidence: "r.title_width_px||' px: '||r.title"},
	{Key: "images_empty_alt", Priority: issueLow, Title: "Зображення з порожнім alt",
		Fix:   `Порожній alt правильний лише для декоративних картинок. Фотографіям товарів, схемам та ілюстраціям додайте короткий опис.`,
		where: resultFilters["images_empty_alt"], evidence: "'Порожній alt: '||(r.checks->>'images_empty_alt')||' із '||r.total_images"},
	{Key: "security_headers", Priority: issueLow, Title: "Немає заголовків безпеки",
		Fix:  "Додайте заголовок у налаштуваннях вебсервера, CDN або плагіна. CSP спершу ввімкніть у режимі Report-Only, щоб не зламати сайт.",
		rows: securityIssueRows},
	{Key: "description_duplicate", Priority: issueLow, Title: "Однаковий meta description на кількох сторінках",
		Fix:   "Напишіть окремі описи хоча б для важливих сторінок.",
		where: duplicateIssueWhere("description"), evidence: "r.description", order: "r.description,"},
	{Key: "h1_multiple", Priority: issueLow, Title: "Декілька H1",
		Fix:   "Залиште один головний заголовок, решту зробіть H2–H6, якщо цього потребує структура.",
		where: resultFilters["h1_multiple"], evidence: "'H1: '||r.h1_count"},
	{Key: "title_wide", Priority: issueLow, Title: "Title, ймовірно, буде обрізано у видачі",
		Fix:   "Скоротіть title або перенесіть головне на початок.",
		where: resultFilters["title_high_risk"], evidence: "r.title_width_px||' px: '||r.title"},
	{Key: "description_wide", Priority: issueLow, Title: "Description, ймовірно, буде обрізано у видачі",
		Fix:   "Перенесіть головне на початок або скоротіть опис.",
		where: resultFilters["description_desktop_risk"], evidence: "r.description_width_px||' px'"},
	{Key: "canonical_missing", Priority: issueLow, Title: "Немає canonical",
		Fix:   "Додайте self-canonical, якщо сторінка доступна за кількома адресами або з параметрами.",
		where: resultFilters["canonical_missing"], evidence: "''"},
	{Key: "canonical_other", Priority: issueLow, Title: "Canonical вказує на іншу сторінку",
		Fix:   "Перевірте намір: така сторінка просить індексувати іншу адресу замість себе.",
		where: resultFilters["canonical_other"], evidence: "r.canonical_url"},
	{Key: "deep_page", Priority: issueLow, Title: "Понад 3 кліки від старту",
		Fix:   "Додайте посилання на важливі сторінки з головної або розділів.",
		where: resultFilters["deep_pages"], evidence: "'Кліків: '||n.crawl_depth"},
	{Key: "not_checked", Priority: issueLow, Title: "Не вдалося перевірити",
		Fix: "Це не підтверджена помилка сайту. Повторіть перевірку сторінки. За bot_challenge додайте IP-адресу аудитора у винятки захисту сайту, наприклад Cloudflare.",
		where: "r.scan_status='failed' AND r.error_code IN ('" + errorCodeRateLimited + "','" + errorCodeBotChallenge + "','" + errorCodeStorageRejected + "','" + errorCodeResponseParseFailed + "','" +
			errorCodeMissingContentType + "','" + errorCodeInvalidTargetURL + "','" + errorCodeRequestCreationFailed + "','" + errorCodeInternal + "')",
		evidence: "r.error_code||': '||r.error_message"},
}

type auditIssueRow struct {
	TargetID int64
	URL      string
	HTTP     string
	Evidence string
}

func visitIssueRows(ctx context.Context, q reportQuerier, id string, issue auditIssue, visit func(auditIssueRow) error) error {
	if issue.rows != nil {
		if err := issue.rows(ctx, q, id, func(row auditIssueRow) error {
			row.URL, row.Evidence = redactURL(row.URL), redactText(row.Evidence)
			return visit(row)
		}); err != nil {
			return fmt.Errorf("read audit issue %s: %w", issue.Key, err)
		}
		return nil
	}
	rows, err := q.Query(ctx, `SELECT r.target_id,r.safe_url,r.status_code,LEFT(COALESCE((`+issue.evidence+`)::TEXT,''),2000)
		FROM audit_results r LEFT JOIN audit_site_nodes n ON n.run_id=r.run_id AND n.target_id=r.target_id
		LEFT JOIN audit_site_crawls sc ON sc.run_id=r.run_id
		WHERE r.run_id=$1 AND (`+issue.where+`) ORDER BY `+issue.order+`r.target_id`, id)
	if err != nil {
		return fmt.Errorf("read audit issue %s: %w", issue.Key, err)
	}
	defer rows.Close()
	for rows.Next() {
		var row auditIssueRow
		var code *int
		if err = rows.Scan(&row.TargetID, &row.URL, &code, &row.Evidence); err != nil {
			return fmt.Errorf("scan audit issue %s: %w", issue.Key, err)
		}
		row.URL, row.Evidence = redactURL(row.URL), redactText(row.Evidence)
		if code != nil {
			row.HTTP = strconv.Itoa(*code)
		}
		if err = visit(row); err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("read audit issue %s: %w", issue.Key, err)
	}
	return nil
}

func writeIssuesCSV(ctx context.Context, w io.Writer, q reportQuerier, id string) error {
	// BOM потрібен Excel, щоб прочитати кирилицю як UTF-8.
	if _, err := io.WriteString(w, "\ufeff"); err != nil {
		return err
	}
	writer := csv.NewWriter(w)
	if err := writer.Write([]string{"Пріоритет", "Проблема", "URL", "HTTP", "Деталі", "Рекомендація", "Код проблеми", "Target ID"}); err != nil {
		return err
	}
	for _, issue := range auditIssues {
		if err := visitIssueRows(ctx, q, id, issue, func(row auditIssueRow) error {
			return writer.Write([]string{issuePriorityLabel(issue.Priority), issue.Title, safeCSVCell(row.URL), row.HTTP, safeCSVCell(row.Evidence), issue.Fix, issue.Key, strconv.FormatInt(row.TargetID, 10)})
		}); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

type auditIssueGroup struct {
	auditIssue
	PriorityLabel string
	Count         int
	Hidden        int
	Rows          []auditIssueRow
}

type auditIssueTotal struct {
	Key, Label    string
	Issues, Pages int
}

type auditIssuesReport struct {
	Run       webRun
	Status    string
	Started   string
	Generated string
	Coverage  *reportCoverage
	Notice    *siteNotice
	Totals    []auditIssueTotal
	Groups    []auditIssueGroup
}

func loadIssuesReport(ctx context.Context, q reportQuerier, run webRun) (auditIssuesReport, error) {
	report := auditIssuesReport{Run: run, Status: reportStatusLabel(run.Status), Started: formatReportTime(run.StartedAt), Generated: formatReportTime(time.Now())}
	var err error
	if report.Coverage, err = loadReportCoverage(ctx, q, run.ID); err != nil {
		return report, err
	}
	if report.Notice, err = loadSiteNotice(ctx, q, run.ID); err != nil {
		return report, err
	}
	for _, priority := range issuePriorities {
		total := auditIssueTotal{Key: priority.Key, Label: priority.Label}
		for _, issue := range auditIssues {
			if issue.Priority != priority.Key {
				continue
			}
			group := auditIssueGroup{auditIssue: issue, PriorityLabel: priority.Label}
			if err = visitIssueRows(ctx, q, run.ID, issue, func(row auditIssueRow) error {
				group.Count++
				if len(group.Rows) < maxIssueRowsInHTML {
					group.Rows = append(group.Rows, row)
				}
				return nil
			}); err != nil {
				return report, err
			}
			if group.Count == 0 {
				continue
			}
			group.Hidden = group.Count - len(group.Rows)
			total.Issues++
			total.Pages += group.Count
			report.Groups = append(report.Groups, group)
		}
		report.Totals = append(report.Totals, total)
	}
	return report, nil
}

var issuesReportTemplate = template.Must(template.New("audit-issues").Parse(`<!doctype html>
<html lang="uk"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>SEO-проблеми · {{.Run.ID}}</title>
<style>
:root{color-scheme:light;--ink:#222b31;--muted:#5d6b73;--line:#dde5e7;--critical:#ae2e3a;--high:#8b5913;--medium:#256bbb;--low:#5d6b73}
*{box-sizing:border-box}body{margin:0;background:#f6f8f9;color:var(--ink);font:14px/1.55 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:1160px;margin:0 auto;padding:32px 24px 64px}h1{font-size:26px;margin:0 0 6px}h2{font-size:18px;margin:36px 0 12px}h3{font-size:16px;margin:0}
.muted{color:var(--muted)}.url{overflow-wrap:anywhere}.totals{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px;margin:24px 0}
.totals div,.issue,.note{background:#fff;border:1px solid var(--line);border-radius:6px;padding:16px 18px}.totals strong{display:block;font-size:24px;line-height:1.3}
.issue{margin:0 0 18px;border-left-width:4px;break-inside:avoid-page}.issue.critical{border-left-color:var(--critical)}.issue.high{border-left-color:var(--high)}.issue.medium{border-left-color:var(--medium)}.issue.low{border-left-color:var(--low)}
.label{font-size:12px;font-weight:650}.critical .label{color:var(--critical)}.high .label{color:var(--high)}.medium .label{color:var(--medium)}.low .label{color:var(--low)}
table{width:100%;border-collapse:collapse;font-size:13px;margin-top:12px;table-layout:fixed}th,td{text-align:left;vertical-align:top;padding:8px 10px;border-bottom:1px solid var(--line);overflow-wrap:anywhere}th{color:var(--muted);font-weight:600}
td.detail{white-space:pre-wrap}col.http{width:64px}a{color:inherit}.fix{margin:8px 0 0}nav table{background:#fff;border:1px solid var(--line)}nav col.count{width:90px}nav col.priority{width:120px}
@media(max-width:640px){main{padding:20px 14px 40px}}@media print{body{background:#fff}main{max-width:none;padding:0}.issue{break-inside:auto}}
</style></head><body><main>
<h1>Список SEO-проблем</h1>
<p class="muted">{{with .Coverage}}<span class="url">{{.Root}}</span> · {{end}}Аудит {{.Run.ID}} · {{.Started}} · {{.Status}} · URL в аудиті: {{.Run.Total}}</p>
{{with .Notice}}{{if eq .Kind "redirect_followed"}}<p class="note">Адреса <span class="url">{{.From}}</span> перенаправляє на <span class="url">{{.To}}</span>. Обхід виконано з кінцевої адреси.</p>{{end}}
{{if eq .Kind "redirect_external"}}<p class="note"><strong>Перевірено лише редирект.</strong> <span class="url">{{.From}}</span> веде на інший сайт: <span class="url">{{.To}}</span>. Запустіть аудит кінцевої адреси.</p>{{end}}
{{if eq .Kind "rate_limited"}}<p class="note"><strong>Обхід зупинено достроково:</strong> сервер обмежував запити. Список стосується лише перевірених сторінок.</p>{{end}}
{{if eq .Kind "unreachable"}}<p class="note"><strong>Обхід зупинено достроково:</strong> зник зв'язок із сайтом. Список стосується лише перевірених сторінок.</p>{{end}}{{end}}
{{with .Coverage}}{{if .Partial}}<p class="note">Перевірено не весь сайт{{if .Reasons}}: {{range $i, $reason := .Reasons}}{{if $i}}; {{end}}{{$reason}}{{end}}{{end}}. На неперевірених сторінках можуть бути інші проблеми.</p>{{end}}{{end}}
<div class="totals">{{range .Totals}}<div class="{{.Key}}"><span class="label">{{.Label}} пріоритет</span><strong>{{.Issues}}</strong><span class="muted">типів проблем · випадків: {{.Pages}}</span></div>{{end}}</div>
{{if .Groups}}<nav aria-label="Перелік проблем"><table><colgroup><col class="priority"><col><col class="count"></colgroup><thead><tr><th>Пріоритет</th><th>Проблема</th><th>URL</th></tr></thead><tbody>
{{range .Groups}}<tr class="{{.Priority}}"><td><span class="label">{{.PriorityLabel}}</span></td><td><a href="#{{.Key}}">{{.Title}}</a></td><td>{{.Count}}</td></tr>{{end}}</tbody></table></nav>
<h2>Що виправити</h2>
{{range .Groups}}<section class="issue {{.Priority}}" id="{{.Key}}"><span class="label">{{.PriorityLabel}} пріоритет · {{.Count}} URL</span><h3>{{.Title}}</h3><p class="fix">{{.Fix}}</p>
<table><colgroup><col><col class="http"><col></colgroup><thead><tr><th>URL</th><th>HTTP</th><th>Деталі</th></tr></thead><tbody>
{{range .Rows}}<tr><td>{{.URL}}</td><td>{{if .HTTP}}{{.HTTP}}{{else}}—{{end}}</td><td class="detail">{{if .Evidence}}{{.Evidence}}{{else}}—{{end}}</td></tr>{{end}}</tbody></table>
{{if .Hidden}}<p class="muted">Показано перші {{len .Rows}} URL. Ще {{.Hidden}} — у CSV-списку проблем.</p>{{end}}</section>{{end}}
{{else}}<p class="note">Серед перевірених сторінок проблем із цього переліку не знайдено.</p>{{end}}
<p class="muted">Пріоритети — робочий порядок, а не оцінка Google. Перед змінами перевірте намір для noindex, canonical і robots.txt: частина таких налаштувань може бути свідомою. Створено {{.Generated}}.</p>
</main></body></html>
`))
