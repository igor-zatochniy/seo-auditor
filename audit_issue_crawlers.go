package main

import (
	"context"
	"fmt"
	"strings"
)

const googlebotBlockedEvidence = `concat_ws(E'\n','Правило robots.txt для Googlebot: '||` + googlebotRuleSQL + `,
	CASE WHEN n.crawl_depth=0 THEN 'Головна сторінка' END,
	CASE WHEN sc.graph_ready AND n.crawl_depth>0 THEN 'Внутрішніх сторінок із посиланням: '||COALESCE(n.internal_inlinks_count,0) END,
	CASE WHEN n.in_sitemap THEN 'Є в sitemap' END,
	CASE WHEN r.geo_signals->'search'->>'google_indexing'='blocked' THEN 'Сторінка й так має noindex, але Googlebot його не побачить' WHEN ` + canonicalElsewhereSQL + ` THEN 'Canonical веде на іншу адресу, тому заборона менш важлива' END)`

// siteSectionSQL — перша частина шляху. За нею видно, чи закрито цілий розділ.
const siteSectionSQL = `COALESCE('/'||NULLIF(split_part(split_part(regexp_replace(r.safe_url,'^https?://[^/]+',''),'?',1),'/',2),''),'/')`

const maxSectionsInSummary = 5

// sectionSummary групує сторінки за розділами: «/catalog — 40 із 40».
func sectionSummary(ctx context.Context, q reportQuerier, id, scope, where string) (affected, total int, sections string, err error) {
	rows, err := q.Query(ctx, `SELECT `+siteSectionSQL+` section,COUNT(*) FILTER(WHERE `+where+`),COUNT(*) FROM audit_results r
		WHERE r.run_id=$1 AND `+scope+` GROUP BY 1 ORDER BY 2 DESC,1`, id)
	if err != nil {
		return 0, 0, "", err
	}
	defer rows.Close()
	var parts []string
	hidden := 0
	for rows.Next() {
		var section string
		var found, pages int
		if err = rows.Scan(&section, &found, &pages); err != nil {
			return 0, 0, "", err
		}
		affected, total = affected+found, total+pages
		switch {
		case found == 0:
		case len(parts) == maxSectionsInSummary:
			hidden++
		default:
			parts = append(parts, fmt.Sprintf("%s — %d із %d", redactURL(section), found, pages))
		}
	}
	if hidden > 0 {
		parts = append(parts, fmt.Sprintf("ще розділів: %d", hidden))
	}
	return affected, total, strings.Join(parts, "; "), rows.Err()
}

func googlebotBlockedSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	affected, total, sections, err := sectionSummary(ctx, q, id, parsedPagePredicate, googlebotBlockedSQL)
	switch {
	case err != nil || affected == 0:
		return "", err
	case affected == total:
		return fmt.Sprintf("Для Googlebot закрито весь перевірений сайт: сторінок %d.", total), nil
	}
	return fmt.Sprintf("Закрито сторінок: %d із %d. Розділи: %s.", affected, total, sections), nil
}

const (
	snippetShortLimit = 50 // символів: такий фрагмент коротший за звичайний опис утричі
	noSnippetWordsSQL = `COALESCE((r.checks->>'nosnippet_words')::INT,0)`
	snippetFullBan    = `COALESCE(r.geo_signals->'search'->>'google_snippet','')='blocked'`
	snippetMostText   = `(r.word_count>0 AND ` + noSnippetWordsSQL + `*10>=r.word_count*8)`
	// Банер cookie чи службова примітка в data-nosnippet — звичайна практика.
	snippetPartOfText = `(r.word_count>0 AND ` + noSnippetWordsSQL + `*4>=r.word_count)`
)

var snippetShort = fmt.Sprintf(`COALESCE((r.geo_signals->'search'->>'max_snippet')::INT BETWEEN 1 AND %d,FALSE)`, snippetShortLimit)

var snippetBlockedWhere = fmt.Sprintf(issueIndexableScope, "r") + " AND NOT " + googlebotBlockedSQL + " AND (" + snippetFullBan + " OR " + snippetShort + " OR " + snippetPartOfText + ")"

var snippetBlockedEvidence = `concat_ws(E'\n',
	CASE WHEN ` + snippetFullBan + ` THEN 'Повна заборона: Google не покаже текст сторінки у видачі й не використає її у відповідях AI Overviews та AI Mode'
	 WHEN ` + snippetMostText + ` THEN 'Майже весь текст закрито атрибутом data-nosnippet: у видачі та відповідях Google AI показувати нічого'
	 ELSE 'Часткове обмеження: Google покаже лише дозволений текст' END,
	CASE WHEN ` + snippetShort + ` THEN 'Дозволена довжина фрагмента, символів: '||(r.geo_signals->'search'->>'max_snippet') END,
	CASE WHEN ` + snippetPartOfText + ` THEN 'Закрито data-nosnippet: '||` + noSnippetWordsSQL + `||' із '||r.word_count||' слів' END,
	CASE WHEN COALESCE(r.meta_robots,'') ~* 'snippet' THEN 'meta robots: '||r.meta_robots END,
	CASE WHEN COALESCE(r.x_robots_tag,'') ~* 'snippet' THEN 'HTTP-заголовок X-Robots-Tag: '||r.x_robots_tag END)`

func snippetBlockedSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	var full, partial, small int
	if err := q.QueryRow(ctx, `SELECT COUNT(*) FILTER(WHERE `+snippetFullBan+` OR `+snippetMostText+`),
		COUNT(*) FILTER(WHERE NOT (`+snippetFullBan+` OR `+snippetMostText+`) AND (`+snippetShort+` OR `+snippetPartOfText+`)),
		COUNT(*) FILTER(WHERE NOT (`+snippetFullBan+` OR `+snippetShort+` OR `+snippetPartOfText+`) AND `+noSnippetWordsSQL+`>0)
		FROM audit_results r WHERE r.run_id=$1 AND `+fmt.Sprintf(issueIndexableScope, "r")+` AND NOT `+googlebotBlockedSQL, id).Scan(&full, &partial, &small); err != nil {
		return "", err
	}
	var parts []string
	if full+partial > 0 {
		parts = append(parts, fmt.Sprintf("Повна заборона: %d. Часткове обмеження: %d.", full, partial))
	}
	if small > 0 {
		parts = append(parts, fmt.Sprintf("Сторінок, де закрито лише невеликий фрагмент (це не помилка): %d.", small))
	}
	return strings.Join(parts, " "), nil
}
