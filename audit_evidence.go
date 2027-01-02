package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/igor-zatochniy/seo-auditor/internal/seo"
	"github.com/jackc/pgx/v5"
)

// routeStep — одна зупинка на шляху відвідувача й бота: адреса або місце з кодом відповіді.
type routeStep struct {
	Text string `json:"text"`
	Code string `json:"code,omitempty"`
	Bad  bool   `json:"bad,omitempty"`
}

// issueRoute показує першу знахідку як маршрут: що відбувається зараз і що має бути.
type issueRoute struct {
	Now  []routeStep `json:"now"`
	Want []routeStep `json:"want"`
	Note string      `json:"note,omitempty"`
}

const (
	sitemapStep  = "sitemap.xml"
	linkCount    = "Посилань зі сторінок: "
	clickCount   = "Кліків: "
	everyPage    = 0.95 // з такої частки пишемо «усі сторінки»
	workingPage  = "робоча сторінка"
	canonicalTag = "canonical"
)

// evidenceNumber читає число, яке доказ називає після label.
func evidenceNumber(evidence, label string) int {
	_, rest, found := strings.Cut(evidence, label)
	if !found {
		return 0
	}
	end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(rest)
	}
	n, _ := strconv.Atoi(rest[:end])
	return n
}

func evidenceAfter(evidence, label string) string {
	_, rest, _ := strings.Cut(evidence, label)
	line, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(line)
}

// describeRoute будує маршрут для перевірок, де важливо, куди веде адреса.
// base — кількість основних сторінок сайту.
func describeRoute(key string, row auditIssueRow, base int) *issueRoute {
	if row.URL == "" {
		return nil
	}
	page := routeStep{Text: row.URL, Code: row.HTTP, Bad: true}
	good := func(text string) routeStep { return routeStep{Text: text, Code: "200"} }
	hops := func(bad func(i int, hop probeHop) bool) []routeStep {
		steps := make([]routeStep, len(row.Route))
		for i, hop := range row.Route {
			steps[i] = routeStep{Text: redactURL(hop.URL), Bad: bad(i, hop)}
			if hop.Status > 0 {
				steps[i].Code = strconv.Itoa(hop.Status)
			}
		}
		return steps
	}
	last := func() probeHop { return row.Route[len(row.Route)-1] }
	sources := func() routeStep {
		n := evidenceNumber(row.Evidence, linkCount)
		if base > 1 && float64(n) >= everyPage*float64(base) {
			return routeStep{Text: "усі сторінки"}
		}
		return routeStep{Text: ukrainianCount(max(1, n), "сторінка", "сторінки", "сторінок")}
	}
	switch key {
	case "sitemap_errors":
		route := &issueRoute{Now: []routeStep{{Text: sitemapStep}, page}, Want: []routeStep{{Text: sitemapStep}, good("лише робочі сторінки")}}
		if len(row.Route) > 1 {
			route.Now = append(route.Now, routeStep{Text: redactURL(last().URL)})
		} else if row.HTTP == "200" || row.HTTP == "" {
			step := &route.Now[1]
			switch line, _, _ := strings.Cut(row.Evidence, "\n"); {
			case strings.Contains(line, "robots.txt"):
				step.Code = "robots.txt"
			case strings.Contains(line, "noindex"):
				step.Code = "noindex"
			case strings.HasPrefix(line, "Canonical"):
				step.Code = canonicalTag
				route.Now = append(route.Now, routeStep{Text: evidenceAfter(line, ": ")})
			}
		}
		return route
	case "broken_links":
		return &issueRoute{Now: []routeStep{sources(), page}, Want: []routeStep{sources(), good(workingPage)}}
	case "redirect_links":
		route := &issueRoute{Now: []routeStep{sources(), page}, Want: []routeStep{sources(), good(workingPage)}}
		if len(row.Route) > 1 {
			target := redactURL(last().URL)
			route.Now, route.Want[1].Text = append(route.Now, routeStep{Text: target}), target
		}
		return route
	case "redirect_chain":
		if len(row.Route) < 2 {
			return nil
		}
		end := good(workingPage)
		if last().Status == 200 {
			end.Text = redactURL(last().URL)
		}
		return &issueRoute{Now: hops(func(i int, hop probeHop) bool { return i > 0 && i < len(row.Route)-1 || hop.Status >= 400 }),
			Want: []routeStep{{Text: row.URL, Code: "301"}, end}}
	case "host_variants":
		if len(row.Route) == 0 {
			return nil
		}
		from := redactURL(row.Route[0].URL)
		main := evidenceAfter(row.Evidence, "Основна версія: ")
		if _, path, found := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(from, "https://"), "http://"), "/"); found {
			main += "/" + path
		}
		return &issueRoute{Now: hops(func(i int, hop probeHop) bool {
			return len(row.Route) == 1 || i > 0 && i < len(row.Route)-1 || hop.Status >= 400 || hop.Status == 0
		}), Want: []routeStep{{Text: from, Code: "301"}, good(main)}}
	case "unknown_url_ok":
		if len(row.Route) == 0 {
			return nil
		}
		return &issueRoute{Now: hops(func(i int, _ probeHop) bool { return i == 0 }), Want: []routeStep{{Text: "вигадана адреса", Code: "404"}}, Note: "Такої сторінки на сайті немає: адресу вигадала програма."}
	case "pagination_canonical":
		first := evidenceAfter(row.Evidence, "на першу: ")
		page.Code = canonicalTag
		return &issueRoute{Now: []routeStep{page, {Text: first}}, Want: []routeStep{{Text: row.URL, Code: canonicalTag}, {Text: row.URL}}}
	case "canonical_wrong":
		page.Code = canonicalTag
		return &issueRoute{Now: []routeStep{page, {Text: evidenceAfter(row.Evidence, ": ")}}, Want: []routeStep{{Text: row.URL, Code: canonicalTag}, {Text: row.URL}}}
	case "canonical_other":
		page.Code, page.Bad = canonicalTag, false
		return &issueRoute{Now: []routeStep{page, {Text: evidenceAfter(row.Evidence, "")}}, Want: []routeStep{page, {Text: row.URL}}, Note: "Якщо сторінка потрібна в пошуку, canonical має вести на неї саму."}
	case "canonical_broken":
		code, target, _ := strings.Cut(evidenceAfter(row.Evidence, ""), " ")
		page.Code, page.Bad = canonicalTag, false
		return &issueRoute{Now: []routeStep{page, {Text: target, Code: code, Bad: true}}, Want: []routeStep{page, good(workingPage)}}
	case "orphan":
		return &issueRoute{Now: []routeStep{{Text: sitemapStep}, {Text: row.URL, Code: row.HTTP}}, Want: []routeStep{{Text: "розділ або меню"}, {Text: row.URL}}, Note: "Жодна перевірена сторінка на неї не посилається."}
	case "deep_page":
		between := evidenceNumber(row.Evidence, clickCount) - 1
		if between < 1 {
			return nil
		}
		return &issueRoute{Now: []routeStep{{Text: "головна"}, {Text: "ще " + ukrainianCount(between, "сторінка", "сторінки", "сторінок"), Bad: true}, {Text: row.URL}},
			Want: []routeStep{{Text: "головна"}, {Text: "розділ"}, {Text: row.URL}}}
	}
	return nil
}

// snippetTail — однаковий кінець, який шаблон додає до тексту багатьох сторінок.
type snippetTail struct {
	Text  string `json:"text"`
	Pages int    `json:"pages"`
	// Fit — скільки довгих текстів помістяться у видачі, якщо цей кінець прибрати.
	Fit int `json:"fit"`
}

// issueSnippet — сторінка такою, якою її бачить людина у видачі Google.
type issueSnippet struct {
	Field       string `json:"field"` // title або description
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Shown і Cut — частина тексту, яка поміщається, і та, що зайва.
	Shown string        `json:"shown,omitempty"`
	Cut   string        `json:"cut,omitempty"`
	Width int           `json:"width,omitempty"`
	Limit int           `json:"limit"`
	Tails []snippetTail `json:"tails,omitempty"`
	// Fit — скільки текстів помістяться без спільних кінців.
	Fit int `json:"fit,omitempty"`
	// Template — більшість випадків створює шаблон, а не окремі сторінки.
	Template bool `json:"template,omitempty"`
}

type snippetField struct {
	name    string
	limit   int
	measure func(string, int) (int, int)
	value   func(snippetPage) string
}

var (
	titleField       = snippetField{"title", 580, seo.MeasureTitle, func(p snippetPage) string { return p.Title }}
	descriptionField = snippetField{"description", 920, seo.MeasureDescription, func(p snippetPage) string { return p.Description }}
)

var snippetFields = map[string]snippetField{
	"title_missing": titleField, "title_short": titleField, "title_wide": titleField, "title_duplicate": titleField,
	"description_missing": descriptionField, "description_wide": descriptionField, "description_duplicate": descriptionField,
}

type snippetPage struct {
	URL, Title, Description string
	TitleWide, DescWide     bool
}

const (
	snippetTails     = 4   // спільних кінців на одну правку
	snippetTailRunes = 4   // коротший збіг, наприклад «грн», ще не шаблон
	snippetTailShare = .03 // частка сторінок, з якої однаковий кінець додає шаблон
	snippetText      = 300 // символів опису, яких досить для прикладу
	templateFitShare = .2  // правка шаблону має закрити щонайменше стільки випадків
)

var (
	tailSeparator = regexp.MustCompile(`\s*(?:\|+|[\x{2190}-\x{2BFF}\x{1F000}-\x{1FAFF}]\x{FE0F}?|•|·)\s*|\s+[-–—»]\s+|:\s+`)
	tailNumber    = regexp.MustCompile(`\d+(?:[.,]\d+)?`)
)

// textTails повертає кінці тексту після кожного роздільника, від найдовшого.
// Числа не мають значення: «до 5 кг» і «до 10 кг» — той самий шаблон.
func textTails(text string) (starts []int, keys []string) {
	for _, at := range tailSeparator.FindAllStringIndex(text, -1) {
		key := tailNumber.ReplaceAllString(strings.TrimSpace(text[at[1]:]), "#")
		if at[0] == 0 || utf8.RuneCountInString(key) < snippetTailRunes {
			continue
		}
		starts, keys = append(starts, at[0]), append(keys, key)
	}
	return starts, keys
}

type tailGroups struct {
	tails        []snippetTail
	covered, fit int
	example      int // довгий текст із найпоширенішим кінцем, інакше -1
}

// sharedTails шукає серед довгих текстів кінці, які повторюються на багатьох сторінках.
func sharedTails(all map[string]int, total int, wide []string, field snippetField) tailGroups {
	need := max(templatePages, int(snippetTailShare*float64(total)))
	type group struct {
		snippetTail
		example int
	}
	groups := map[string]*group{}
	result := tailGroups{example: -1}
	for i, text := range wide {
		starts, keys := textTails(text)
		for at, key := range keys {
			if all[key] < need {
				continue
			}
			found := groups[key]
			if found == nil {
				found = &group{snippetTail: snippetTail{Text: strings.TrimSpace(text[starts[at]:])}, example: i}
				groups[key] = found
			}
			found.Pages++
			if width, _ := field.measure(strings.TrimSpace(text[:starts[at]]), field.limit); width <= field.limit {
				found.Fit++
			}
			break
		}
	}
	ordered := make([]*group, 0, len(groups))
	for _, found := range groups {
		if found.Pages >= templatePages {
			ordered = append(ordered, found)
			result.covered, result.fit = result.covered+found.Pages, result.fit+found.Fit
		}
	}
	slices.SortFunc(ordered, func(a, b *group) int { return cmp.Or(cmp.Compare(b.Pages, a.Pages), cmp.Compare(a.example, b.example)) })
	for i, found := range ordered[:min(len(ordered), snippetTails)] {
		if i == 0 {
			result.example = found.example
		}
		result.tails = append(result.tails, found.snippetTail)
	}
	return result
}

func clipText(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return strings.TrimSpace(string([]rune(text)[:limit-1])) + "…"
}

func newSnippet(field snippetField, page snippetPage) *issueSnippet {
	snippet := &issueSnippet{Field: field.name, URL: page.URL, Limit: field.limit}
	text := field.value(page)
	width, fits := field.measure(text, field.limit)
	snippet.Width, snippet.Shown, snippet.Cut = width, text[:fits], clipText(text[fits:], snippetText)
	if field.name == titleField.name {
		snippet.Description = clipText(page.Description, snippetText)
	} else {
		snippet.Title = page.Title
	}
	return snippet
}

// describeSnippets додає до правок title і description вигляд сторінки в Google, а до
// задовгих текстів — кінці, які дописує шаблон: їх можна прибрати однією правкою.
func describeSnippets(ctx context.Context, q reportQuerier, id string, issues []overviewIssue) error {
	samples, wanted := map[string]snippetPage{}, false
	for _, issue := range issues {
		if _, described := snippetFields[issue.Key]; described && len(issue.Rows) > 0 {
			samples[issue.Rows[0].URL], wanted = snippetPage{}, true
		}
	}
	if !wanted {
		return nil
	}
	rows, err := q.Query(ctx, `SELECT r.safe_url,COALESCE(btrim(r.title),''),COALESCE(btrim(r.description),''),COALESCE(`+resultFilters["title_high_risk"]+`,FALSE),COALESCE(`+resultFilters["description_desktop_risk"]+`,FALSE)
		FROM audit_results r WHERE r.run_id=$1 AND `+issueIndexable+` ORDER BY r.target_id`, id)
	if err != nil {
		return fmt.Errorf("read titles and descriptions: %w", err)
	}
	type texts struct {
		tails map[string]int
		total int
		pages []snippetPage
	}
	collected := map[string]*texts{titleField.name: {tails: map[string]int{}}, descriptionField.name: {tails: map[string]int{}}}
	collect := func(field snippetField, page snippetPage, wide bool) {
		text, into := field.value(page), collected[field.name]
		if text == "" {
			return
		}
		into.total++
		_, keys := textTails(text)
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			into.tails[key]++
		}
		if wide {
			into.pages = append(into.pages, page)
		}
	}
	var page snippetPage
	if _, err = pgx.ForEachRow(rows, []any{&page.URL, &page.Title, &page.Description, &page.TitleWide, &page.DescWide}, func() error {
		page.URL, page.Title, page.Description = redactURL(page.URL), redactText(page.Title), redactText(page.Description)
		if _, sample := samples[page.URL]; sample {
			samples[page.URL] = page
		}
		collect(titleField, page, page.TitleWide)
		collect(descriptionField, page, page.DescWide)
		return nil
	}); err != nil {
		return fmt.Errorf("read titles and descriptions: %w", err)
	}
	for i := range issues {
		issue := &issues[i]
		field, described := snippetFields[issue.Key]
		if !described || len(issue.Rows) == 0 {
			continue
		}
		sample := samples[issue.Rows[0].URL]
		if sample.URL == "" {
			continue
		}
		if !strings.HasSuffix(issue.Key, "_wide") {
			issue.setSnippet(newSnippet(field, sample))
			continue
		}
		found := collected[field.name]
		wide := make([]string, len(found.pages))
		for at, page := range found.pages {
			wide[at] = field.value(page)
		}
		shared := sharedTails(found.tails, found.total, wide, field)
		if shared.example >= 0 {
			sample = found.pages[shared.example]
		}
		snippet := newSnippet(field, sample)
		snippet.Tails, snippet.Fit = shared.tails, shared.fit
		snippet.Template = len(shared.tails) > 0 && 2*shared.covered >= len(wide) && float64(shared.fit) >= templateFitShare*float64(len(wide))
		issue.setSnippet(snippet)
	}
	return nil
}

// setSnippet прикладає вигляд у Google. Коли тексти псує шаблон, правка стає
// одним завданням розробнику, а не ручною роботою над кожною сторінкою.
func (i *overviewIssue) setSnippet(snippet *issueSnippet) {
	i.Snippet = snippet
	advice := issueAdvices[i.Key]
	i.Who, i.Once, i.Fix = advice.Who, "", issueFix(i.Key)
	i.Act = advice.Act
	if len(i.Rows) > 0 {
		i.Act = advice.action(i.Count, i.Rows[0].URL, i.Review)
	}
	if snippet == nil || !snippet.Template {
		return
	}
	name := "title"
	if snippet.Field == descriptionField.name {
		name = "meta description"
	}
	i.Who, i.Once, i.Act = workerDeveloper, "template", "Скоротити кінець "+name+" у шаблоні"
	i.Fix = fmt.Sprintf("Шаблон дописує однаковий кінець на багатьох сторінках. Скоротіть його або приберіть: без нього помістяться %s із %s, і ці сторінки не доведеться правити вручну.",
		groupedNumber(int64(snippet.Fit)), groupedNumber(int64(i.Count)))
}

func issueFix(key string) string {
	for _, issue := range auditIssues {
		if issue.Key == key {
			return issue.Fix
		}
	}
	return ""
}
