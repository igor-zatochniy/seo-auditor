package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/geo"
)

// aiSearchBots — боти, без яких сторінка не з'явиться у відповідях пошуку зі ШІ.
var aiSearchBots = []struct{ token, where string }{
	{"OAI-SearchBot", "пошук у ChatGPT"}, {"PerplexityBot", "пошук Perplexity"},
	{"Claude-SearchBot", "пошук у Claude"}, {"Googlebot", "Google Пошук, AI Overviews та AI Mode"},
}

type aiBotBlock struct {
	Token, RobotsURL string
	Pages            int
	Rules, Sections  []countedText
}

type countedText struct {
	Text  string
	Count int
}

func addCount(list []countedText, text string, count int) []countedText {
	for i := range list {
		if list[i].Text == text {
			list[i].Count += count
			return list
		}
	}
	return append(list, countedText{text, count})
}

const aiPoliciesSQL = `jsonb_array_elements(CASE WHEN jsonb_typeof(r.geo_signals->'search'->'ai_policies')='array' THEN r.geo_signals->'search'->'ai_policies' ELSE '[]'::JSONB END)`

// loadAIBotBlocks рахує лише сторінки, відкриті для індексації: закритий кошик не є втратою.
func loadAIBotBlocks(ctx context.Context, q reportQuerier, id string) (blocks []aiBotBlock, totals []countedText, pages int, err error) {
	scope := fmt.Sprintf(issueIndexableScope, "r")
	rows, err := q.Query(ctx, `SELECT `+siteSectionSQL+`,COUNT(*) FROM audit_results r WHERE r.run_id=$1 AND `+scope+` GROUP BY 1`, id)
	if err != nil {
		return nil, nil, 0, err
	}
	for rows.Next() {
		var section string
		var count int
		if err = rows.Scan(&section, &count); err != nil {
			rows.Close()
			return nil, nil, 0, err
		}
		totals, pages = addCount(totals, section, count), pages+count
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, nil, 0, err
	}
	tokens := make([]string, len(aiSearchBots))
	for i, bot := range aiSearchBots {
		tokens[i] = bot.token
	}
	rows, err = q.Query(ctx, `SELECT p->>'token',COALESCE(p->>'robots_url',''),COALESCE(NULLIF(p->>'directive',''),'правило не збережено'),`+siteSectionSQL+`,COUNT(*)
		FROM audit_results r CROSS JOIN LATERAL `+aiPoliciesSQL+` p WHERE r.run_id=$1 AND `+scope+` AND p->>'status'='blocked' AND p->>'token'=ANY($2::TEXT[])
		GROUP BY 1,2,3,4 ORDER BY 5 DESC,2,3,4`, id, tokens)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var token, robotsURL, rule, section string
		var count int
		if err = rows.Scan(&token, &robotsURL, &rule, &section, &count); err != nil {
			return nil, nil, 0, err
		}
		at := slices.IndexFunc(blocks, func(b aiBotBlock) bool { return b.Token == token && b.RobotsURL == robotsURL })
		if at < 0 {
			blocks, at = append(blocks, aiBotBlock{Token: token, RobotsURL: robotsURL}), len(blocks)
		}
		block := &blocks[at]
		block.Pages += count
		block.Rules, block.Sections = addCount(block.Rules, rule, count), addCount(block.Sections, section, count)
	}
	slices.SortStableFunc(blocks, func(a, b aiBotBlock) int { return slices.Index(tokens, a.Token) - slices.Index(tokens, b.Token) })
	return blocks, totals, pages, rows.Err()
}

func aiSearchBlockedRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	blocks, totals, pages, err := loadAIBotBlocks(ctx, q, id)
	if err != nil {
		return err
	}
	total := map[string]int{}
	for _, section := range totals {
		total[section.Text] = section.Count
	}
	for _, block := range blocks {
		purpose := ""
		for _, bot := range aiSearchBots {
			if bot.token == block.Token {
				purpose = bot.where
			}
		}
		scope := fmt.Sprintf("Закрито сторінок: %d із %d", block.Pages, pages)
		if block.Pages == pages {
			scope += " — увесь перевірений сайт"
		}
		lines := []string{fmt.Sprintf("%s: %s", block.Token, purpose), scope}
		var rules, sections []string
		for _, rule := range block.Rules {
			rules = append(rules, fmt.Sprintf("%s (сторінок: %d)", rule.Text, rule.Count))
		}
		lines = append(lines, "Правила: "+strings.Join(shorten(rules), "; "))
		if block.Pages < pages {
			for _, section := range block.Sections {
				sections = append(sections, fmt.Sprintf("%s — %d із %d", section.Text, section.Count, total[section.Text]))
			}
			lines = append(lines, "Розділи: "+strings.Join(shorten(sections), "; "))
		}
		if err = visit(auditIssueRow{URL: block.RobotsURL, Evidence: strings.Join(lines, "\n"), Reach: block.Pages}); err != nil {
			return err
		}
	}
	return nil
}

func shorten(items []string) []string {
	if len(items) <= maxSectionsInSummary {
		return items
	}
	return append(slices.Clone(items[:maxSectionsInSummary]), fmt.Sprintf("ще: %d", len(items)-maxSectionsInSummary))
}

func aiSearchBlockedSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	blocks, _, pages, err := loadAIBotBlocks(ctx, q, id)
	if err != nil || pages == 0 {
		return "", err
	}
	var blocked, open, training []string
	for _, bot := range aiSearchBots {
		if slices.ContainsFunc(blocks, func(b aiBotBlock) bool { return b.Token == bot.token }) {
			blocked = append(blocked, bot.token)
		} else {
			open = append(open, bot.token)
		}
	}
	var restricted []string
	if err = q.QueryRow(ctx, `SELECT COALESCE(array_agg(DISTINCT p->>'token'),'{}') FROM audit_results r CROSS JOIN LATERAL `+aiPoliciesSQL+` p
		WHERE r.run_id=$1 AND `+fmt.Sprintf(issueIndexableScope, "r")+` AND p->>'status'='blocked'`, id).Scan(&restricted); err != nil {
		return "", err
	}
	for _, spec := range geo.SupportedAIPolicySpecs {
		if spec.Purpose != "search" && slices.Contains(restricted, spec.Token) {
			training = append(training, spec.Token)
		}
	}
	var parts []string
	if len(blocked) > 0 {
		parts = append(parts, "Обмежено: "+strings.Join(blocked, ", ")+".")
	}
	if len(open) > 0 {
		parts = append(parts, "Доступ до всіх перевірених сторінок мають: "+strings.Join(open, ", ")+".")
	}
	if len(training) > 0 {
		parts = append(parts, "Окремо закрито ботів для навчання моделей: "+strings.Join(training, ", ")+". На пошук це не впливає.")
	}
	return strings.Join(parts, " "), nil
}
