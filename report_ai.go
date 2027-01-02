package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/clientreport"
	"github.com/igor-zatochniy/seo-auditor/internal/geo"
	"github.com/jackc/pgx/v5"
)

// Сторінка звіту про AI-пошук: кого пускає robots.txt і на які запити на сайті немає сторінки.

type aiBotAccess struct {
	Token                string
	Open, Closed, Hidden int // Hidden — правила невідомі
	Sections             []countedText
}

type aiAccess struct {
	Pages    int
	Bots     []aiBotAccess
	Training []string // закриті боти для навчання моделей
	Queries  []clientreport.AIQuery
}

// aiServices — де люди бачать відповіді цих ботів. Порядок той самий, що й у aiSearchBots.
var aiServices = map[string][2]string{
	"OAI-SearchBot": {"ChatGPT", "ChatGPT"}, "PerplexityBot": {"Perplexity", "Perplexity"}, "Claude-SearchBot": {"Claude", "Claude"},
	"Googlebot": {"Google: пошук, AI Overviews, AI Mode", "Google: Search, AI Overviews, AI Mode"},
}

// loadAIAccess рахує сторінки, які Google може показати: закритий кошик втратою не є.
// Повертає nil, якщо аудит зроблено до появи цієї перевірки.
func loadAIAccess(ctx context.Context, tx pgx.Tx, id string) (*aiAccess, error) {
	blocks, _, pages, err := loadAIBotBlocks(ctx, tx, id)
	if err != nil || pages == 0 {
		return nil, err
	}
	open := map[string]int{}
	rows, err := tx.Query(ctx, `SELECT p->>'token',COUNT(*) FROM audit_results r CROSS JOIN LATERAL `+aiPoliciesSQL+` p
		WHERE r.run_id=$1 AND `+fmt.Sprintf(issueIndexableScope, "r")+` AND p->>'status'='allowed' GROUP BY 1`, id)
	if err != nil {
		return nil, err
	}
	var token string
	var count int
	if _, err = pgx.ForEachRow(rows, []any{&token, &count}, func() error { open[token] = count; return nil }); err != nil {
		return nil, err
	}
	result := &aiAccess{Pages: pages}
	known := 0
	for _, bot := range aiSearchBots {
		access := aiBotAccess{Token: bot.token, Open: open[bot.token]}
		for _, block := range blocks {
			if block.Token == bot.token {
				access.Closed += block.Pages
				for _, section := range block.Sections {
					access.Sections = addCount(access.Sections, section.Text, section.Count)
				}
			}
		}
		access.Hidden = max(0, pages-access.Open-access.Closed)
		known += access.Open + access.Closed
		result.Bots = append(result.Bots, access)
	}
	if known == 0 {
		return nil, nil
	}
	if result.Training, err = closedTrainingBots(ctx, tx, id); err != nil {
		return nil, err
	}
	result.Queries, err = loadAIQueries(ctx, tx, id)
	return result, err
}

// closedTrainingBots — боти для навчання моделей, яким закрито хоча б частину сторінок.
func closedTrainingBots(ctx context.Context, q reportQuerier, id string) ([]string, error) {
	var restricted, training []string
	if err := q.QueryRow(ctx, `SELECT COALESCE(array_agg(DISTINCT p->>'token'),'{}') FROM audit_results r CROSS JOIN LATERAL `+aiPoliciesSQL+` p
		WHERE r.run_id=$1 AND `+fmt.Sprintf(issueIndexableScope, "r")+` AND p->>'status'='blocked'`, id).Scan(&restricted); err != nil {
		return nil, err
	}
	for _, spec := range geo.SupportedAIPolicySpecs {
		if spec.Purpose != "search" && slices.Contains(restricted, spec.Token) {
			training = append(training, spec.Token)
		}
	}
	return training, nil
}

// loadAIQueries бере запити з останньої перевірки AI-видимості, зробленої за цим аудитом.
func loadAIQueries(ctx context.Context, tx pgx.Tx, id string) ([]clientreport.AIQuery, error) {
	var report string
	err := tx.QueryRow(ctx, `SELECT id::text FROM geo_reports WHERE source_run_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, id).Scan(&report)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := loadEffectiveGEORows(ctx, tx, report)
	if err != nil {
		return nil, err
	}
	queries := make([]clientreport.AIQuery, 0, len(rows))
	for _, row := range rows {
		query := clientreport.AIQuery{Text: row.Result.Query}
		if row.Result.TargetID != nil {
			query.Page = row.Result.TargetURL
		}
		queries = append(queries, query)
	}
	return queries, nil
}

// aiRelated — правки плану, без яких сторінка не потрапить у відповіді зі ШІ.
var aiRelated = []string{"ai_search_blocked", "googlebot_blocked", "snippet_blocked", "main_content_js"}

func (p *reportPlan) aiSearch(lang clientreport.Language) *clientreport.AISearch {
	if p.AI == nil {
		return nil
	}
	result := &clientreport.AISearch{Queries: p.AI.Queries}
	var closed []string
	unknown := 0
	for _, bot := range p.AI.Bots {
		names := aiServices[bot.Token]
		item := clientreport.AIBot{Service: say(lang, names[0], names[1]), Token: bot.Token, Access: clientreport.AccessOpen}
		service, _, _ := strings.Cut(item.Service, ":")
		switch {
		case bot.Closed == 0 && bot.Open == 0:
			item.Access, unknown = clientreport.AccessUnknown, unknown+1
		case bot.Closed >= p.AI.Pages:
			item.Access, closed = clientreport.AccessClosed, append(closed, service)
		case bot.Closed > 0:
			item.Access, closed = clientreport.AccessPartly, append(closed, service)
			item.Detail = say(lang, "Закрито ", "Closed: ") + lang.Count(bot.Closed, clientreport.Page) + say(lang, " із ", " of ") + lang.Number(p.AI.Pages) + aiSections(bot.Sections)
		}
		result.Bots = append(result.Bots, item)
	}
	switch {
	case len(closed) > 0:
		list := strings.Join(closed, ", ")
		result.Summary = say(lang, "Закрито для: "+list+". Сторінок, куди бот не може зайти, у відповідях цього пошуку не буде.",
			"Closed for: "+list+". The pages that a bot cannot open will not appear in the answers of that search.")
	case unknown > 0:
		result.Summary = say(lang, "Заборон не знайдено, але правила для частини ботів перевірити не вдалося.", "No bans were found, but the rules for some bots could not be checked.")
	default:
		result.Summary = say(lang, "Сайт відкрито для всіх чотирьох пошуків зі штучним інтелектом.", "The site is open for all four AI searches.")
	}
	missing := 0
	for _, query := range p.AI.Queries {
		if query.Page == "" {
			missing++
		}
	}
	if total := len(p.AI.Queries); total > 0 {
		result.Summary += " " + say(lang, "Перевірено запитів: "+lang.Number(total)+", без сторінки: "+lang.Number(missing)+".", "Queries checked: "+lang.Number(total)+", with no page: "+lang.Number(missing)+".")
	}
	result.Notes = p.aiNotes(lang)
	return result
}

func aiSections(sections []countedText) string {
	var names []string
	for _, section := range sections {
		if section.Text != "" && section.Text != "/" {
			names = append(names, section.Text)
		}
	}
	if len(names) == 0 {
		return ""
	}
	more := ""
	if len(names) > maxSectionsInSummary {
		names, more = names[:maxSectionsInSummary], ", …"
	}
	return " (" + strings.Join(names, ", ") + more + ")"
}

// aiNotes: що з цього вже є в плані і чому заборона ботів для навчання — не помилка.
func (p *reportPlan) aiNotes(lang clientreport.Language) []string {
	var notes, plan []string
	for i := range p.Fixes {
		fix := &p.Fixes[i]
		if !slices.Contains(aiRelated, fix.Key) {
			continue
		}
		act := fix.Act
		if lang == clientreport.English {
			act = englishAdvices[fix.Key].action(fix.Count, "", fix.Review)
		}
		if i < p.Starters {
			act += say(lang, " (правка ", " (fix ") + strconv.Itoa(i+1) + ")"
		}
		plan = append(plan, lowerFirst(act))
	}
	if len(plan) > 0 {
		notes = append(notes, say(lang, "Що з цим робити, є в плані: ", "The plan says what to do: ")+strings.Join(plan, "; ")+".")
	}
	if len(p.AI.Training) > 0 {
		list := strings.Join(p.AI.Training, ", ")
		notes = append(notes, say(lang, "Закрито ботів, які збирають тексти для навчання моделей: "+list+". На пошук це не впливає.",
			"The bots that collect texts to train models are closed: "+list+". This does not affect search."))
	}
	return notes
}

// reportLanguage читає мову звіту із запиту. Без неї звіт український.
func reportLanguage(value string) (clientreport.Language, bool) {
	lang := clientreport.Language(cmp.Or(value, string(clientreport.Ukrainian)))
	return lang, lang == clientreport.Ukrainian || lang == clientreport.English
}
