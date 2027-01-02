package main

import (
	"cmp"
	"context"
	"encoding/csv"
	"fmt"
	"html/template"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/clientreport"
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
type issueSource func(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error

type auditIssue struct {
	Key      string
	Priority string
	Title    string
	Fix      string
	where    string
	evidence string
	order    string
	// priority — SQL-вираз, якщо серйозність залежить від сторінки. NULL лишає Priority.
	priority string
	// also — інші рівні серйозності, які можуть мати окремі рядки.
	also []string
	// rows замінює SQL-умову, якщо проблему рахує код або вона стосується не сторінок.
	rows issueSource
	// extra додає рядки, яких немає серед перевірених сторінок.
	extra issueSource
	// skip — сторінки, про які вже каже точніша перевірка.
	skip func(context.Context, reportQuerier, string) (map[int64]bool, error)
	// summary коротко описує масштаб проблеми, наприклад частку сторінок sitemap.
	summary func(context.Context, reportQuerier, string) (string, error)
	// explain перетворює технічний запис про збій на зрозумілу причину.
	explain func(string) string
	// needs називає дані, без яких відсутність проблем нічого не доводить.
	needs checkNeed
}

// Дублікати рахуються лише серед сторінок, які можуть конкурувати у видачі.
const issueIndexableScope = `%[1]s.scan_status='completed' AND %[1]s.status_code=200 AND COALESCE(%[1]s.geo_signals->'search'->>'google_indexing','')<>'blocked' AND (COALESCE(%[1]s.canonical_url,'')='' OR %[1]s.is_self_canonical)`

// Сторінку з noindex Google не показує, тож і її canonical ні на що не впливає.
const issueNotClosed = ` AND COALESCE(r.geo_signals->'search'->>'google_indexing','')<>'blocked'`

// Опис, заголовок чи розмітка сторінки, якої Google не показує, ні на що не впливають.
var issueIndexable = fmt.Sprintf(issueIndexableScope, "r")

// Спершу помилки, потім необов'язкові поради.
const jsonLDEvidence = `(SELECT string_agg(v.line,E'\n' ORDER BY v.position) FROM (SELECT CASE WHEN i.position=6 THEN 'Ще застережень: '||jsonb_array_length(r.structured_data->'issues')-5
	 ELSE concat_ws(': ',NULLIF(concat_ws(', ',CASE WHEN r.structured_data->>'blocks'<>'1' THEN 'Блок '||(i.value->>'block') END,NULLIF(NULLIF(i.value->>'path',''),'$')),''),i.value->>'message') END line,i.position
	FROM (SELECT x.value,ROW_NUMBER() OVER(ORDER BY x.value->>'severity'='notice',x.place) position
	 FROM jsonb_array_elements(r.structured_data->'issues') WITH ORDINALITY x(value,place)) i WHERE i.position<=6) v)`

// Сторінкам одного списку Google дозволяє однакові title і description.
const issueNotPagination = `%s.checks->'pagination' IS NULL`

// duplicateIssueWhere порівнює сторінки однієї мови: назва товару чи розділу
// в перекладах часто однакова, а версії для різних мов між собою не змагаються.
func duplicateIssueWhere(field string) string {
	page := func(row string) string {
		return fmt.Sprintf(issueIndexableScope+" AND "+issueNotPagination, row, row) + ` AND COALESCE(` + row + `.` + field + `,'')<>''`
	}
	return page("r") + ` AND (r.` + field + `,COALESCE(r.content_signature->>'language','')) IN (SELECT d.` + field + `,COALESCE(d.content_signature->>'language','')
		FROM audit_results d WHERE d.run_id=$1 AND ` + page("d") + ` GROUP BY 1,2 HAVING COUNT(*)>1)`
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

// noindexLooksIntended: сайт має sitemap, але сторінки там немає, і в меню вона не стоїть.
const noindexLooksIntended = `(NOT COALESCE(n.in_sitemap,FALSE) AND sc.sitemap_state='done' AND sc.graph_ready
	AND EXISTS(SELECT 1 FROM audit_site_nodes sm WHERE sm.run_id=$1 AND sm.in_sitemap)
	AND n.internal_inlinks_count*2<(SELECT COUNT(*) FROM audit_results tr WHERE tr.run_id=$1 AND tr.scan_status='completed' AND tr.status_code=200))`

const slowResponseEvidence = `concat_ws(E'\n','Перший байт: '||COALESCE(r.geo_signals->'http'->>'calm_ms',r.geo_signals->'http'->>'response_ms')||' мс'||
	CASE WHEN r.geo_signals->'http'->>'calm_ms' IS NOT NULL THEN ' без навантаження; '||(r.geo_signals->'http'->>'response_ms')||' мс під час обходу' ELSE '' END,
	CASE WHEN COALESCE(r.geo_signals->'http'->>'calm_load_ms',r.geo_signals->'http'->>'load_ms')::BIGINT>5000
	 THEN 'Уся сторінка: '||COALESCE(r.geo_signals->'http'->>'calm_load_ms',r.geo_signals->'http'->>'load_ms')||' мс'||
	  CASE WHEN COALESCE(r.geo_signals->'http'->>'calm_ms',r.geo_signals->'http'->>'response_ms')::BIGINT<=1000 THEN '. Сервер починає відповідь вчасно, але довго готує решту' ELSE '' END END)`

const issueLinked = `sc.graph_ready AND n.internal_inlinks_count>0`

// Одну видалену сторінку не варто показувати двічі: посилання на неї, редирект і
// місце в sitemap виправляють в окремих проблемах.
const issue4xxElsewhere = `COALESCE((` + issueLinked + `) OR n.in_sitemap OR EXISTS(SELECT 1 FROM audit_site_edges e
	WHERE e.run_id=r.run_id AND e.to_fingerprint=n.url_fingerprint AND e.kind='redirect'),FALSE)`

const issueOwnWords = `(r.checks->'own'->>'words')::INT`

// Адресу із sitemap і сторінку пагінації з таким canonical уже описано окремо.
const issueCanonicalElsewhere = `COALESCE(n.in_sitemap OR r.checks->'pagination'->>'canonical_to_first'='true',FALSE)`

// issueCanonicalAddress показує canonical="/page" повною адресою.
const issueCanonicalAddress = `(CASE WHEN r.canonical_url LIKE '/%' AND r.canonical_url NOT LIKE '//%' THEN substring(r.safe_url FROM '^https?://[^/?#]+') ELSE '' END||r.canonical_url)`

// Фільтр, сортування чи utm-мітка мають указувати на ту саму сторінку без
// параметрів: це правильне налаштування, а не проблема.
const issueCanonicalVariant = `COALESCE(r.safe_url LIKE '%?%' AND r.checks->'pagination' IS NULL
	AND lower(rtrim(split_part(r.safe_url,'?',1),'/'))=lower(rtrim(split_part(` + issueCanonicalAddress + `,'?',1),'/')),FALSE)`

const issueInlinks = `concat_ws(E'\n',CASE WHEN sc.graph_ready THEN 'Внутрішніх сторінок із посиланням: '||COALESCE(n.internal_inlinks_count,0) END,CASE WHEN n.in_sitemap THEN 'Є в sitemap' END)`

const issueBrokenCanonical = `FROM audit_site_nodes cn JOIN audit_results cr ON cr.run_id=cn.run_id AND cr.target_id=cn.target_id
	WHERE cn.run_id=r.run_id AND cr.status_code<>200 AND cn.url_fingerprint IN (SELECT decode(f,'hex') FROM jsonb_array_elements_text(
	CASE WHEN jsonb_typeof(r.url_signals->'html'->'fingerprints')='array' THEN r.url_signals->'html'->'fingerprints' ELSE '[]'::JSONB END) f)`

var auditIssues = []auditIssue{
	{Key: "http_5xx", needs: needResults, Priority: issueCritical, Title: "Помилка сервера (5xx)",
		Fix:   "Знайдіть причину в журналах сервера або застосунку, виправте її та повторно перевірте сторінку. Тривалі 5xx призводять до випадіння сторінок з індексу.",
		where: resultFilters["5xx"], evidence: issueInlinks},
	{Key: "request_failed", needs: needResults, Priority: issueCritical, Title: "Сторінка не відповідає",
		Fix:   "Перевірте доступність адреси, DNS, TLS-сертифікат і час відповіді сервера. Якщо сторінка відкривається у браузері, перевірте, чи не блокує crawler захист сайту.",
		where: "r.scan_status='failed' AND r.error_code='request_failed'", evidence: "r.error_message", explain: failureReason},
	{Key: "robots_unavailable", needs: needResults, Priority: issueCritical, Title: "robots.txt недоступний, сторінку не перевірено",
		Fix:   "robots.txt має повертати 200 або 404. За помилки сервера пошукові системи можуть призупинити обхід усього сайту.",
		where: "r.scan_status='failed' AND r.error_code='robots_unavailable'", evidence: "r.error_message", explain: failureReason},
	{Key: "sitemap_errors", needs: needSitemap | ownScope, Priority: issueCritical, Title: "У sitemap помилкові адреси",
		Fix:  "Приберіть із sitemap те, що сторінкою вже не є: помилки, редиректи, копії. Якщо закрита сторінка потрібна в пошуку, не прибирайте її, а відкрийте для індексації.",
		rows: sitemapIssueRows, summary: sitemapIssueSummary},
	{Key: "googlebot_blocked", Priority: issueCritical, also: []string{issueLow}, Title: "Сторінка відкривається, але закрита для Googlebot",
		Fix:   "Приберіть зайву заборону з групи Googlebot у robots.txt. Перевірка дивиться саме на Googlebot, тому сторінка може бути видимою для людей та інших роботів і водночас не потрапляти в Google.",
		where: parsedPagePredicate + " AND " + googlebotBlockedSQL, evidence: googlebotBlockedEvidence, order: "COALESCE(n.crawl_depth,99)>0,COALESCE(n.internal_inlinks_count,0) DESC,",
		priority: "CASE WHEN r.geo_signals->'search'->>'google_indexing'='blocked' OR " + canonicalElsewhereSQL + " THEN '" + issueLow + "' END",
		summary:  googlebotBlockedSummary},
	{Key: "traffic_loss", needs: needSearch | ownScope, Priority: issueCritical, also: []string{issueHigh, issueMedium}, Title: "Сторінки з пошуковим трафіком більше не доступні",
		Fix:  "Почніть зі сторінок, де найбільше кліків. Поверніть сторінку або зніміть заборону. Якщо її замінено, поставте редирект 301 на найближчу за змістом сторінку, а не на головну.",
		rows: trafficLossRows, summary: trafficLossSummary},
	{Key: "redirect_chain", needs: needResults, Priority: issueCritical, also: []string{issueHigh}, Title: "Ланцюжки, петлі та редиректи на помилку",
		Fix:  "Спрямуйте першу адресу одразу на кінцеву сторінку одним постійним редиректом 301 або 308. Петлю розірвіть, а редирект на помилку замініть на живу сторінку або код 410.",
		rows: redirectChainRows, summary: redirectChainSummary},
	{Key: "broken_links", needs: needGraph, Priority: issueHigh, Title: "Внутрішні посилання ведуть на неіснуючу сторінку (4xx)",
		Fix:   "Замініть або видаліть посилання на цю адресу. Якщо сторінка переїхала, налаштуйте 301 на нову. Посилання в меню чи підвалі достатньо виправити один раз у шаблоні.",
		where: resultFilters["4xx"] + " AND " + issueLinked, evidence: issueLinkSources, order: "n.internal_inlinks_count DESC,", extra: siteVariantRows(brokenSiteVariant)},
	{Key: "http_4xx", needs: needResults, Priority: issueHigh, Title: "Сторінка повертає 4xx",
		Fix:   "Приберіть адресу із sitemap, якщо сторінку видалено свідомо. Якщо вона потрібна, відновіть її або налаштуйте 301 на найближчий відповідник.",
		where: resultFilters["4xx"] + " AND NOT " + issue4xxElsewhere, evidence: issueInlinks, summary: http4xxSummary},
	{Key: "noindex", Priority: issueHigh, also: []string{issueMedium, issueLow}, Title: "Сторінку закрито від індексації Google",
		Fix:      "Переконайтеся, що заборона свідома. Якщо сторінка має бути в пошуку, приберіть noindex/none з meta robots або X-Robots-Tag. Свідомо закриті сторінки приберіть із sitemap.",
		where:    parsedPagePredicate + " AND r.geo_signals->'search'->>'google_indexing'='blocked'",
		evidence: "concat_ws(E'\\n',NULLIF('meta robots: '||COALESCE(r.meta_robots,''),'meta robots: '),NULLIF('X-Robots-Tag: '||COALESCE(r.x_robots_tag,''),'X-Robots-Tag: '),CASE WHEN n.in_sitemap THEN 'Є в sitemap' WHEN " + noindexLooksIntended + " THEN 'У sitemap її немає, тож заборона схожа на свідому' END)",
		// Фільтри, сортування та пагінацію закривають свідомо; у sitemap такій сторінці не місце.
		priority: "CASE WHEN NOT COALESCE(n.in_sitemap,FALSE) AND (r.safe_url LIKE '%?%' OR r.checks->'pagination' IS NOT NULL) THEN '" + issueLow +
			"' WHEN " + noindexLooksIntended + " THEN '" + issueMedium + "' END"},
	{Key: "canonical_wrong", needs: needResults, Priority: issueHigh, Title: "Canonical веде на сторінку з іншим вмістом",
		Fix:  "Вкажіть на кожній із цих сторінок canonical на неї саму. Найчастіше адресу головної чи категорії записано в шаблоні або в налаштуваннях SEO-модуля, тоді досить однієї правки. Із sitemap такі сторінки не прибирайте: вони потрібні в пошуку.",
		rows: wrongCanonicalRows},
	{Key: "broken_resources", needs: needResources, Priority: issueHigh, Title: "Не відкриваються картинки, файли, стилі або скрипти сайту",
		Fix:  "Поверніть файл на місце або замініть адресу на сторінках. Файл із шаблону достатньо виправити один раз.",
		rows: resourceIssueRows("x.state='broken' AND (x.internal OR x.kind<>'external' AND " + siteVariantResource + ")")},
	{Key: "unknown_url_ok", needs: needUnknownURLs | ownScope, Priority: issueHigh, also: []string{issueMedium}, Title: "Неіснуючі адреси відповідають як справжні сторінки",
		Fix:  "Для неіснуючих адрес сервер має відповідати 404 або 410. Сторінку з підказками лишіть, але з кодом 404. Не перенаправляйте такі адреси на головну: Google вважає це прихованою помилкою 404.",
		rows: unknownURLRows, summary: unknownURLSummary},
	{Key: "host_variants", needs: needHosts | ownScope, Priority: issueHigh, also: []string{issueMedium, issueLow}, Title: "Сайт відкривається за кількома адресами: HTTP, HTTPS, www",
		Fix:  "Оберіть одну основну версію, бажано HTTPS. З решти поставте постійний редирект 301 або 308 на таку саму сторінку основної версії, а не на головну.",
		rows: hostVariantRows, summary: hostVariantSummary},
	{Key: "canonical_multiple", needs: needMarkup, Priority: issueHigh, also: []string{issueLow}, Title: "Кілька canonical на одній сторінці",
		Fix:   "Залиште в <head> один canonical. Найчастіше другий додає SEO-плагін або модуль поверх шаблону. Коли адреси різні, Google може проігнорувати їх усі.",
		where: parsedPagePredicate + " AND r.checks->'canonicals' IS NOT NULL" + issueNotClosed,
		evidence: `CASE WHEN r.checks->'canonicals'->>'differ'='true' THEN 'Різні адреси:' ELSE 'Однакова адреса повторюється, разів: '||(r.checks->'canonicals'->>'count')||'.' END||E'\n'||
			(SELECT string_agg(v,E'\n') FROM jsonb_array_elements_text(r.checks->'canonicals'->'urls') v)`,
		priority: "CASE WHEN r.checks->'canonicals'->>'differ'='false' THEN '" + issueLow + "' END"},
	{Key: "head_broken", needs: needMarkup, Priority: issueHigh, also: []string{issueLow}, Title: "Зайвий елемент завчасно закриває <head>",
		Fix:   "Перенесіть цей елемент у <body>. У <head> дозволені лише title, meta, link, script, style, base, noscript і template: після будь-якого іншого тегу чи тексту Google читає решту як <body>.",
		where: parsedPagePredicate + " AND r.checks->'head_break' IS NOT NULL", evidence: headBreakEvidence, order: "jsonb_array_length(COALESCE(r.checks->'head_break'->'lost','[]'::JSONB)) DESC,",
		priority: "CASE WHEN r.checks->'head_break'->'lost' IS NULL THEN '" + issueLow + "' END", summary: headBreakSummary},
	{Key: "pagination_canonical", needs: needMarkup, Priority: issueHigh, also: []string{issueMedium}, Title: "Сторінки пагінації вказують canonical на першу",
		Fix:  "Вкажіть на кожній сторінці пагінації canonical на неї саму. Інакше Google не враховує другу й наступні сторінки, і товари з них важче знайти.",
		rows: paginationCanonicalRows, summary: paginationCanonicalSummary},
	{Key: "title_missing", Priority: issueHigh, Title: "Немає title",
		Fix:   "Додайте унікальний title, який описує зміст сторінки. Орієнтир ширини — до 580 px.",
		where: issueIndexable + " AND " + resultFilters["title_missing"], evidence: "CASE WHEN r.h1_count>0 THEN 'H1: '||r.h1 END"},
	{Key: "canonical_broken", Priority: issueHigh, Title: "Canonical веде на адресу, яка не повертає 200",
		Fix:   "Вкажіть у canonical кінцеву робочу адресу без редиректів і помилок.",
		where: parsedPagePredicate + " AND EXISTS(SELECT 1 " + issueBrokenCanonical + ")" + issueNotClosed, evidence: "(SELECT cr.status_code||' '||COALESCE(r.canonical_url,'') " + issueBrokenCanonical + " LIMIT 1)"},
	{Key: "canonical_conflict", Priority: issueHigh, Title: "Canonical у HTML і в HTTP-заголовку різні",
		Fix:   "Залиште один canonical: або в HTML, або в заголовку Link, з однаковою адресою. За двох різних Google може проігнорувати обидва.",
		where: resultFilters["canonical_conflict"] + issueNotClosed, evidence: "concat_ws(E'\\n','У HTML: '||COALESCE(NULLIF(r.canonical_url,''),r.url_signals->'html'->>'url'),(SELECT string_agg('У заголовку: '||(h->>'url'),E'\\n') FROM jsonb_array_elements(r.url_signals->'http') h))"},
	{Key: "googlebot_size", Priority: issueHigh, Title: "HTML перевищує 2 MiB",
		Fix:   "Зменште HTML: винесіть вбудовані стилі, скрипти, SVG та дані. Google може не прочитати частину сторінки після ліміту.",
		where: resultFilters["googlebot_size_risk"], evidence: "'HTML: '||r.html_raw_bytes||' bytes'"},
	{Key: "mobile_differs", needs: needMobile | ownScope, Priority: issueHigh, also: []string{issueMedium}, Title: "Мобільна версія відрізняється від версії для комп'ютера",
		Fix:  "Google індексує мобільну версію. Віддавайте телефону той самий текст, title, H1, canonical, robots, структуровані дані та посилання, що й комп'ютеру.",
		rows: mobileRows, summary: mobileSummary},
	{Key: "javascript_indexing", needs: needRendering, Priority: issueHigh, also: []string{issueMedium}, Title: "JavaScript змінює заборону індексації або canonical",
		Fix:  "Віддавайте остаточні meta robots і canonical одразу у вихідному HTML, а не змінюйте їх скриптом. Перевірте також теги, які додає менеджер тегів або плагін.",
		rows: javascriptIndexingRows, summary: javascriptIndexingSummary},
	{Key: "main_content_js", needs: needRendering, Priority: issueMedium, Title: "Основний текст з'являється лише після JavaScript",
		Fix:   "Віддавайте основний вміст у HTML сервера: SSR, попередня генерація або статична версія.",
		where: resultFilters["main_content_js_risk"], evidence: "'Ризик: '||(r.rendering->'main_content_dependency'->>'status')"},
	{Key: "hreflang", Priority: issueMedium, Title: "Помилки hreflang",
		Fix:  "Кожна мовна версія має посилатися на себе та на всі інші версії повними адресами, а вони — назад. Подробиці по кожній адресі є в «Усіх даних», вкладка «Міжнародне SEO».",
		rows: hreflangIssueRows},
	{Key: "near_duplicates", Priority: issueMedium, Title: "Майже однаковий текст на кількох сторінках",
		Fix:  "Допишіть кожній сторінці власний текст, об'єднайте їх через 301 або вкажіть canonical на головну версію. Меню та підвал у порівнянні не враховано.",
		rows: duplicateIssueRows},
	{Key: "snippet_blocked", needs: needMarkup, Priority: issueMedium, also: []string{issueLow}, Title: "Google заборонено показувати текст сторінки",
		Fix:   "Якщо заборона не свідома, приберіть nosnippet або max-snippet:0 з meta robots чи X-Robots-Tag, а data-nosnippet залиште лише на службових фрагментах. Без тексту Google показує порожній опис і не бере сторінку у відповіді AI Overviews та AI Mode.",
		where: snippetBlockedWhere, evidence: snippetBlockedEvidence, priority: "CASE WHEN NOT (" + snippetFullBan + " OR " + snippetMostText + ") THEN '" + issueLow + "' END",
		summary: snippetBlockedSummary},
	{Key: "ai_search_blocked", Priority: issueMedium, Title: "Пошуковим ШІ-ботам закрито доступ",
		Fix:  "Дозвольте цим ботам сторінки, які мають знаходити в ChatGPT, Perplexity, Claude та Google. Заборона ботів для навчання моделей (GPTBot, ClaudeBot, Google-Extended) на пошук не впливає, тому її можна залишити.",
		rows: aiSearchBlockedRows, summary: aiSearchBlockedSummary},
	{Key: "thin_content", Priority: issueMedium, Title: "Мало власного тексту",
		Fix:   "Додайте корисний опис саме цієї сторінки або закрийте її від індексації, якщо вона службова. Меню, підвал та інші спільні блоки не враховано.",
		where: resultFilters["thin_content"] + " AND " + fmt.Sprintf(issueNotPagination, "r"), evidence: "'Власних слів: '||COALESCE(" + issueOwnWords + ",r.word_count)||CASE WHEN " + issueOwnWords + " IS NOT NULL THEN ' (усього на сторінці: '||r.word_count||')' ELSE '' END", order: "COALESCE(" + issueOwnWords + ",r.word_count),"},
	{Key: "slow_response", Priority: issueMedium, Title: "Повільна відповідь сервера",
		Fix:   "Увімкніть кеш сторінок, перевірте повільні запити до бази та потужність хостингу. Час виміряно без навантаження від аудитора.",
		where: resultFilters["slow_response"], evidence: slowResponseEvidence,
		order: "COALESCE((r.geo_signals->'http'->>'calm_ms')::BIGINT,(r.geo_signals->'http'->>'response_ms')::BIGINT) DESC,"},
	{Key: "broken_external", needs: needResources, Priority: issueMedium, Title: "Не відкриваються адреси інших сайтів",
		Fix:  "Замініть адресу на робочу або приберіть посилання, скрипт чи картинку.",
		rows: resourceIssueRows("x.state='broken' AND NOT x.internal AND NOT " + siteVariantResource)},
	{Key: "title_duplicate", Priority: issueMedium, Title: "Однаковий title на кількох сторінках",
		Fix:   "Зробіть title унікальними або об'єднайте сторінки з однаковим призначенням.",
		where: duplicateIssueWhere("title"), evidence: "r.title", order: "r.title,"},
	{Key: "description_missing", Priority: issueMedium, Title: "Немає meta description",
		Fix:   "Додайте опис із суттю сторінки та причиною перейти на неї. Орієнтир ширини — до 920 px.",
		where: issueIndexable + " AND " + resultFilters["description_missing"], evidence: "COALESCE(r.title,'')"},
	{Key: "h1_missing", Priority: issueMedium, Title: "Немає H1",
		Fix:   "Додайте один видимий H1, який називає тему сторінки.",
		where: issueIndexable + " AND " + resultFilters["h1_missing"], evidence: "COALESCE(r.title,'')"},
	{Key: "soft_404", Priority: issueMedium, Title: "Можливий soft 404",
		Fix:   "Перевірте сторінку вручну: якщо вмісту немає, сервер має повертати 404 або 410, а не 200.",
		where: resultFilters["possible_soft_404"], evidence: "concat_ws(' / ',NULLIF(r.title,''),CASE WHEN r.h1_count>0 THEN r.h1 END)"},
	{Key: "redirect_links", needs: needGraph, Priority: issueMedium, Title: "Внутрішні посилання ведуть через редирект",
		Fix:   "Замініть адреси в посиланнях на кінцеві.",
		where: resultFilters["redirects"] + " AND " + issueLinked, evidence: "'Веде на: '||COALESCE(r.redirect_url,'')||E'\\n'||" + issueLinkSources, order: "n.internal_inlinks_count DESC,", extra: siteVariantRows(redirectedSiteVariant)},
	{Key: "robots_blocked", needs: needResults, Priority: issueMedium, also: []string{issueLow}, Title: "Сторінку заблоковано robots.txt",
		Fix:   "Перевірте, чи заборона свідома. Блокування robots.txt не гарантує відсутності в індексі: для цього потрібен noindex на доступній сторінці.",
		where: resultFilters["robots_blocked"], evidence: issueInlinks,
		priority: "CASE WHEN sc.run_id IS NOT NULL AND NOT COALESCE(n.in_sitemap,FALSE) THEN '" + issueLow + "' END"},
	{Key: "orphan", needs: needGraph | needSitemap, Priority: issueMedium, Title: "Є в sitemap, але внутрішніх посилань не знайдено",
		Fix:   "Додайте посилання з відповідних розділів або приберіть застарілу адресу із sitemap. За неповного обходу спершу збільште ліміт сторінок.",
		where: resultFilters["orphan_candidates"] + " AND " + issueIndexable, evidence: "''"},
	{Key: "viewport_missing", Priority: issueMedium, Title: "Немає meta viewport",
		Fix:   `Додайте <meta name="viewport" content="width=device-width, initial-scale=1">.`,
		where: resultFilters["viewport_absent"], evidence: "''"},
	{Key: "images_alt", Priority: issueMedium, Title: "Зображення без атрибута alt",
		Fix:  `Опишіть змістові зображення в alt; для декоративних залиште порожній alt="".`,
		rows: altIssueRows("missing_alt", "r.images_missing_alt", "Без alt")},
	{Key: "jsonld", Priority: issueMedium, also: []string{issueLow}, Title: "Застереження у JSON-LD",
		Fix:   "Виправте розмітку за переліком у деталях сторінки та перевірте її валідатором.",
		where: issueIndexable + " AND " + resultFilters["jsonld_issues"], evidence: jsonLDEvidence,
		// Необов'язкові властивості та «хлібні крихти» з одного пункту на головній розмітку не псують.
		priority: `CASE WHEN NOT EXISTS(SELECT 1 FROM jsonb_array_elements(r.structured_data->'issues') i WHERE i->>'severity'<>'notice'
			AND NOT (i->>'code'='breadcrumb_items' AND COALESCE(n.crawl_depth=0,FALSE))) THEN '` + issueLow + `' END`},
	{Key: "title_short", Priority: issueLow, Title: "Закороткий title",
		Fix:   "Доповніть title: назва товару чи послуги, важлива ознака, місто або бренд. У видачі зазвичай видно до 580 px.",
		where: issueIndexable + " AND " + resultFilters["title_short"], evidence: "r.title_width_px||' px: '||r.title"},
	{Key: "images_empty_alt", Priority: issueLow, Title: "Зображення з порожнім alt",
		Fix:  `Порожній alt правильний лише для декоративних картинок. Фотографіям товарів, схемам та ілюстраціям додайте короткий опис.`,
		rows: altIssueRows("empty_alt", "COALESCE(r.checks->>'images_empty_alt','0')", "Порожній alt")},
	{Key: "security_headers", Priority: issueLow, Title: "Немає заголовків безпеки",
		Fix:  "Додайте заголовок у налаштуваннях вебсервера, CDN або плагіна. CSP спершу ввімкніть у режимі Report-Only, щоб не зламати сайт.",
		rows: securityIssueRows},
	{Key: "description_duplicate", Priority: issueLow, Title: "Однаковий meta description на кількох сторінках",
		Fix:   "Напишіть окремі описи хоча б для важливих сторінок.",
		where: duplicateIssueWhere("description"), evidence: "r.description", order: "r.description,"},
	{Key: "h1_multiple", Priority: issueLow, Title: "Декілька H1",
		Fix:   "Залиште один головний заголовок, решту зробіть H2–H6, якщо цього потребує структура.",
		where: issueIndexable + " AND " + resultFilters["h1_multiple"], evidence: `'H1: '||r.h1_count||COALESCE(E'\nПерший: '||NULLIF(r.h1,''),'')`},
	{Key: "title_wide", Priority: issueLow, Title: "Title, ймовірно, буде обрізано у видачі",
		Fix:   "Скоротіть title або перенесіть головне на початок.",
		where: issueIndexable + " AND " + resultFilters["title_high_risk"], evidence: "r.title_width_px||' px: '||r.title"},
	{Key: "description_wide", Priority: issueLow, Title: "Description, ймовірно, буде обрізано у видачі",
		Fix:   "Перенесіть головне на початок або скоротіть опис.",
		where: issueIndexable + " AND " + resultFilters["description_desktop_risk"], evidence: "r.description_width_px||' px: '||r.description"},
	{Key: "canonical_missing", Priority: issueLow, Title: "Немає canonical",
		Fix:   "Додайте self-canonical, якщо сторінка доступна за кількома адресами або з параметрами.",
		where: issueIndexable + " AND " + resultFilters["canonical_missing"], evidence: "''"},
	{Key: "canonical_other", Priority: issueLow, Title: "Canonical вказує на іншу сторінку",
		Fix:   "Перевірте намір: така сторінка просить індексувати іншу адресу замість себе.",
		where: resultFilters["canonical_other"] + issueNotClosed + " AND NOT " + issueCanonicalElsewhere + " AND NOT " + issueCanonicalVariant, evidence: issueCanonicalAddress, summary: canonicalOtherSummary, skip: wrongCanonicalPages},
	{Key: "deep_page", needs: needGraph, Priority: issueLow, Title: "Понад 3 кліки від старту",
		Fix:   "Додайте посилання на важливі сторінки з головної або розділів.",
		where: issueIndexable + " AND " + fmt.Sprintf(issueNotPagination, "r") + " AND " + resultFilters["deep_pages"], evidence: "'Кліків: '||n.crawl_depth"},
	{Key: issueNotChecked, needs: needResults, Priority: issueLow, Title: "Не вдалося перевірити",
		Fix: "Це не підтверджена помилка сайту. Повторіть перевірку сторінки. Якщо сторінку закрив захист сайту, наприклад Cloudflare, додайте IP-адресу аудитора у його винятки.",
		where: "r.scan_status='failed' AND r.error_code IN ('" + errorCodeRateLimited + "','" + errorCodeBotChallenge + "','" + errorCodeStorageRejected + "','" + errorCodeResponseParseFailed + "','" +
			errorCodeMissingContentType + "','" + errorCodeInvalidTargetURL + "','" + errorCodeRequestCreationFailed + "','" + errorCodeInternal + "')",
		evidence: "r.error_code||': '||r.error_message", explain: failureReason},
}

func (i auditIssue) has(priority string) bool {
	return i.Priority == priority || slices.Contains(i.also, priority)
}

const issueNotChecked = "not_checked"

type auditIssueRow struct {
	TargetID int64
	URL      string
	HTTP     string
	Evidence string
	Priority string
	// Pages — сторінки, яких стосується рядок, якщо це не лише TargetID. Reach —
	// скільки їх усього, коли перелік неповний.
	Pages []int64
	Reach int
	// Route — куди веде адреса: сама вона й наступні зупинки з кодами відповідей.
	Route []probeHop
}

func visitIssueRows(ctx context.Context, q reportQuerier, id string, issue auditIssue, visit func(auditIssueRow) error) error {
	fromCode := func(source issueSource) error {
		if err := source(ctx, q, id, func(row auditIssueRow) error {
			row.URL, row.Evidence = redactURL(row.URL), redactText(row.Evidence)
			if row.Priority == "" {
				row.Priority = issue.Priority
			}
			if !issue.has(row.Priority) {
				return fmt.Errorf("unexpected priority %q", row.Priority)
			}
			return visit(row)
		}); err != nil {
			return fmt.Errorf("read audit issue %s: %w", issue.Key, err)
		}
		return nil
	}
	if issue.rows != nil {
		return fromCode(issue.rows)
	}
	priority := issue.priority
	if priority == "" {
		priority = "NULL"
	}
	var skipped map[int64]bool
	if issue.skip != nil {
		var err error
		if skipped, err = issue.skip(ctx, q, id); err != nil {
			return fmt.Errorf("read audit issue %s: %w", issue.Key, err)
		}
	}
	rows, err := q.Query(ctx, `SELECT r.target_id,r.safe_url,r.status_code,LEFT(COALESCE((`+issue.evidence+`)::TEXT,''),2000),COALESCE((`+priority+`)::TEXT,'`+issue.Priority+`'),
		CASE WHEN r.scan_status='redirect' THEN COALESCE(r.redirect_url,'') ELSE '' END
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
		var next string
		if err = rows.Scan(&row.TargetID, &row.URL, &code, &row.Evidence, &row.Priority, &next); err != nil {
			return fmt.Errorf("scan audit issue %s: %w", issue.Key, err)
		}
		if skipped[row.TargetID] {
			continue
		}
		row.URL, row.Evidence = redactURL(row.URL), redactText(row.Evidence)
		if issue.explain != nil {
			row.Evidence = issue.explain(row.Evidence)
		}
		if code != nil {
			row.HTTP = strconv.Itoa(*code)
		}
		if next != "" {
			row.Route = []probeHop{{URL: row.URL}, {URL: next}}
		}
		if !issue.has(row.Priority) {
			return fmt.Errorf("audit issue %s: unexpected priority %q", issue.Key, row.Priority)
		}
		if err = visit(row); err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("read audit issue %s: %w", issue.Key, err)
	}
	if issue.extra != nil {
		rows.Close()
		return fromCode(issue.extra)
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
	// Рядки однієї перевірки можуть мати різну серйозність, а файл читають згори.
	for _, priority := range issuePriorities {
		for _, issue := range auditIssues {
			if !issue.has(priority.Key) {
				continue
			}
			if err := visitIssueRows(ctx, q, id, issue, func(row auditIssueRow) error {
				if row.Priority != priority.Key {
					return nil
				}
				return writer.Write([]string{issuePriorityLabel(row.Priority), issue.Title, safeCSVCell(row.URL), row.HTTP, safeCSVCell(row.Evidence), issue.Fix, issue.Key, strconv.FormatInt(row.TargetID, 10)})
			}); err != nil {
				return err
			}
		}
	}
	writer.Flush()
	return writer.Error()
}

type auditIssueGroup struct {
	auditIssue
	// Anchor відрізняє групи однієї перевірки з різною серйозністю.
	Anchor        string
	Summary       string
	PriorityLabel string
	// Gain — скільки балів додасть правка.
	Gain   string
	Count  int
	Hidden int
	Rows   []auditIssueRow
}

type auditIssueTotal struct {
	Key, Label    string
	Issues, Pages int
}

type auditIssuesReport struct {
	Run       webRun
	Plan      *reportPlan
	Status    string
	Started   string
	Generated string
	Coverage  *reportCoverage
	Notice    *siteNotice
	Totals    []auditIssueTotal
	Groups    []auditIssueGroup
	Checks    []auditCheck
	States    []auditCheckTotal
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
	facts, err := loadCheckFacts(ctx, q, run.ID)
	if err != nil {
		return report, err
	}
	found := map[string][]auditIssueGroup{}
	for _, issue := range auditIssues {
		groups := map[string]*auditIssueGroup{}
		count := 0
		if err = visitIssueRows(ctx, q, run.ID, issue, func(row auditIssueRow) error {
			group := groups[row.Priority]
			if group == nil {
				group = &auditIssueGroup{auditIssue: issue, PriorityLabel: issuePriorityLabel(row.Priority), Anchor: issue.Key}
				group.Priority = row.Priority
				if row.Priority != issue.Priority {
					group.Anchor += "-" + row.Priority
				}
				groups[row.Priority] = group
			}
			count++
			group.Count++
			if len(group.Rows) < maxIssueRowsInHTML {
				group.Rows = append(group.Rows, row)
			}
			return nil
		}); err != nil {
			return report, err
		}
		check, err := describeCheck(ctx, q, run.ID, issue, count, facts)
		if err != nil {
			return report, err
		}
		// Збій самого запиту — не перевірка сайту, тому в переліку перевірок його немає.
		if issue.Key != issueNotChecked {
			report.Checks = append(report.Checks, check)
		}
		for priority, group := range groups {
			group.Hidden = group.Count - len(group.Rows)
			group.Summary = check.Summary
			found[priority] = append(found[priority], *group)
		}
	}
	for _, priority := range issuePriorities {
		total := auditIssueTotal{Key: priority.Key, Label: priority.Label}
		for _, group := range found[priority.Key] {
			total.Issues++
			total.Pages += group.Count
			report.Groups = append(report.Groups, group)
		}
		report.Totals = append(report.Totals, total)
	}
	report.States = checkTotals(report.Checks)
	return report, nil
}

// follow ставить проблеми в порядку плану: його людина бачить у програмі та в PDF.
func (r *auditIssuesReport) follow(plan *reportPlan) {
	r.Plan = plan
	place, gain := map[string]int{}, map[string]string{}
	for i, item := range slices.Concat(plan.Fixes, plan.Reviews) {
		for _, id := range item.IDs {
			place[id] = i + 1
		}
	}
	for _, issue := range plan.Overview.Issues {
		gain[issue.ID] = clientreport.Gain(issue.Points)
	}
	for i := range r.Groups {
		r.Groups[i].Gain = gain[r.Groups[i].Anchor]
	}
	// Відкладене людиною й те, чого не вдалося перевірити, стоїть у кінці.
	slices.SortStableFunc(r.Groups, func(a, b auditIssueGroup) int {
		rank := func(group auditIssueGroup) int { return cmp.Or(place[group.Anchor], len(place)+1) }
		return cmp.Compare(rank(a), rank(b))
	})
}

var issuesReportTemplate = template.Must(reportHeadTemplate().New("audit-issues").Parse(`<!doctype html>
<html lang="uk"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>SEO-аудит {{.Plan.Site}} · {{.Plan.Date}}</title>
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
{{template "head-style"}}nav col.gain{width:80px}table.checks{background:#fff;border:1px solid var(--line)}col.state{width:170px}.passed .label{color:#1d6b45}.failed .label{color:var(--critical)}.partial .label,.insufficient .label{color:var(--muted)}
@media(max-width:640px){main{padding:20px 14px 40px}}@media print{body{background:#fff}main{max-width:none;padding:0}.issue{break-inside:auto}}
</style></head><body><main>
{{template "head" .Plan}}
{{with .Notice}}{{if eq .Kind "redirect_followed"}}<p class="note">Адреса <span class="url">{{.From}}</span> перенаправляє на <span class="url">{{.To}}</span>. Обхід виконано з кінцевої адреси.</p>{{end}}
{{if eq .Kind "redirect_external"}}<p class="note"><strong>Перевірено лише редирект.</strong> <span class="url">{{.From}}</span> веде на інший сайт: <span class="url">{{.To}}</span>. Запустіть аудит кінцевої адреси.</p>{{end}}
{{if eq .Kind "rate_limited"}}<p class="note"><strong>Обхід зупинено достроково:</strong> сервер обмежував запити. Список стосується лише перевірених сторінок.</p>{{end}}
{{if eq .Kind "unreachable"}}<p class="note"><strong>Обхід зупинено достроково:</strong> зник зв'язок із сайтом. Список стосується лише перевірених сторінок.</p>{{end}}{{end}}
{{with .Coverage}}{{if .Partial}}<p class="note">Перевірено не весь сайт{{if .Reasons}}: {{range $i, $reason := .Reasons}}{{if $i}}; {{end}}{{$reason}}{{end}}{{end}}. На неперевірених сторінках можуть бути інші проблеми.</p>{{end}}{{end}}
<div class="totals">{{range .Totals}}<div class="{{.Key}}"><span class="label">{{.Label}} пріоритет</span><strong>{{.Issues}}</strong><span class="muted">типів проблем · випадків: {{.Pages}}</span></div>{{end}}</div>
{{if .Groups}}<nav aria-label="Перелік проблем"><table><colgroup><col class="priority"><col><col class="count"><col class="gain"></colgroup><thead><tr><th>Пріоритет</th><th>Проблема</th><th>Адрес</th><th>Балів</th></tr></thead><tbody>
{{range .Groups}}<tr class="{{.Priority}}"><td><span class="label">{{.PriorityLabel}}</span></td><td><a href="#{{.Anchor}}">{{.Title}}</a></td><td>{{.Count}}</td><td>{{if .Gain}}{{.Gain}}{{else}}—{{end}}</td></tr>{{end}}</tbody></table></nav>
<h2>Що виправити</h2>
{{range .Groups}}<section class="issue {{.Priority}}" id="{{.Anchor}}"><span class="label">{{.PriorityLabel}} пріоритет · адрес: {{.Count}}{{with .Gain}} · {{.}} до оцінки{{end}}</span><h3>{{.Title}}</h3>{{if .Summary}}<p class="fix"><strong>{{.Summary}}</strong></p>{{end}}<p class="fix">{{.Fix}}</p>
<table><colgroup><col><col class="http"><col></colgroup><thead><tr><th>URL</th><th>HTTP</th><th>Деталі</th></tr></thead><tbody>
{{range .Rows}}<tr><td>{{.URL}}</td><td>{{if .HTTP}}{{.HTTP}}{{else}}—{{end}}</td><td class="detail">{{if .Evidence}}{{.Evidence}}{{else}}—{{end}}</td></tr>{{end}}</tbody></table>
{{if .Hidden}}<p class="muted">Показано перші {{len .Rows}} URL. Ще {{.Hidden}} — у CSV-списку проблем.</p>{{end}}</section>{{end}}
{{else}}<p class="note">Серед перевірених сторінок проблем із цього переліку не знайдено.</p>{{end}}
<h2 id="checks">Усі перевірки: {{len .Checks}}</h2>
<p class="muted">{{range $i, $s := .States}}{{if $i}}; {{end}}{{$s.Label}}: {{$s.Count}}{{end}}. Два останні стани означають, що відсутність знахідок ще не доводить відсутність проблеми на всьому сайті.</p>
<table class="checks"><colgroup><col><col class="state"><col></colgroup><thead><tr><th>Перевірка</th><th>Стан</th><th>Пояснення</th></tr></thead><tbody>
{{range .Checks}}<tr class="{{.State}}"><td>{{.Title}}</td><td><span class="label">{{.StateLabel}}</span></td><td>{{.Detail}}</td></tr>{{end}}</tbody></table>
<p class="muted">Пріоритети — робочий порядок, а не оцінка Google. Перед змінами перевірте намір для noindex, canonical і robots.txt: частина таких налаштувань може бути свідомою.</p>
<p class="muted"><small>Оцінку рахує програма SEO Auditor, це не оцінка Google. Аудит {{.Started}}, {{.Status}}, адрес: {{.Run.Total}}. Звіт створено {{.Generated}}. Номер аудиту в програмі: {{.Run.ID}}.</small></p>
</main></body></html>
`))
