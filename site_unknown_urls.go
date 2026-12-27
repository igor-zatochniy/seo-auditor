package main

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
)

const (
	unknownOK          = "ok"
	unknownHome        = "redirect_home"
	unknownOther       = "redirect_other"
	unknownErrorPage   = "error_page"
	unknownEmpty       = "empty"
	unknownHomeCopy    = "home_copy"
	unknownTemplate    = "template"
	unknownServerError = "server_error"
	unknownNoindex     = "noindex"
	unknownUnverified  = "unverified"

	unknownSections      = 3
	unknownSectionPages  = 3
	unknownEmptyWords    = 20
	unknownSamePercent   = 90
	unknownShellPercents = 95
)

// unknownURLProbe — відповіді сайту на вигадані адреси.
type unknownURLProbe struct {
	State string          `json:"state"`
	Items []unknownAnswer `json:"items"`
}

type unknownAnswer struct {
	Section string     `json:"section"`
	URL     string     `json:"url"`
	Outcome string     `json:"outcome"`
	Route   []probeHop `json:"route,omitempty"`
	Title   string     `json:"title,omitempty"`
	Words   int        `json:"words,omitempty"`
	// Shell — справжня сторінка розділу у вихідному HTML така сама.
	Shell bool `json:"shell,omitempty"`
}

func (p *unknownURLProbe) complete() bool { return p != nil && p.State == probeStateDone }

func (p *unknownURLProbe) missing() string {
	if p == nil {
		return "Цей аудит не перевіряв неіснуючі адреси: повторіть його."
	}
	return "Сайт не дав однозначної відповіді на вигадані адреси: заборона в robots.txt, захист від ботів або збій."
}

var errorPageText = regexp.MustCompile(`(?i)(?:^|[^\d])404(?:[^\d]|$)|not found|does not exist|не знайден|не існує|не найден|не существует|nie znaleziono|nie istnieje|nicht gefunden|no encontrad|introuvable|non trovat|negăsit`)

type probeSection struct {
	dir, suffix, sample string
	pages               int
}

// probeSections обирає розділи, де сторінок найбільше: обробник товарів і
// обробник статей можуть по-різному відповідати на невідому адресу.
func probeSections(pages []probePage) []probeSection {
	sections := map[string]*probeSection{}
	suffixes := map[string]map[string]int{}
	for _, page := range pages {
		u, err := url.Parse(page.URL)
		if err != nil || u.RawQuery != "" {
			continue
		}
		trimmed := strings.TrimSuffix(u.Path, "/")
		cut := strings.LastIndexByte(trimmed, '/')
		if cut < 1 {
			continue
		}
		dir := trimmed[:cut+1]
		if sections[dir] == nil {
			sections[dir], suffixes[dir] = &probeSection{dir: dir, sample: page.URL}, map[string]int{}
		}
		sections[dir].pages++
		suffix := path.Ext(trimmed)
		if strings.HasSuffix(u.Path, "/") {
			suffix = "/"
		}
		suffixes[dir][suffix]++
	}
	var list []probeSection
	for dir, section := range sections {
		if section.pages < unknownSectionPages {
			continue
		}
		for suffix, count := range suffixes[dir] {
			if count*2 > section.pages && len(suffix) <= 6 {
				section.suffix = suffix
			}
		}
		list = append(list, *section)
	}
	slices.SortFunc(list, func(a, b probeSection) int {
		return cmp.Or(cmp.Compare(b.pages, a.pages), cmp.Compare(a.dir, b.dir))
	})
	return list[:min(len(list), unknownSections)]
}

func probeUnknownURLs(ctx context.Context, origin string, pages []probePage, template duplicates.Template, site siteAsker) *unknownURLProbe {
	probe := &unknownURLProbe{State: probeStateDone, Items: []unknownAnswer{}}
	home := sync.OnceValue(func() probeResult { return site.fetch(ctx, origin+"/") })
	homeFinal := func() string { return site.page(ctx, origin+"/").Final }
	if _, known := site.known[origin+"/"]; !known {
		homeFinal = func() string { return home().Final }
	}
	ask := func(section probeSection) (unknownAnswer, *SEOData) {
		token := probeToken()
		address := origin + section.dir + token + section.suffix
		response := site.fetch(ctx, address)
		answer := unknownAnswer{Section: section.dir, URL: redactURL(address), Outcome: classifyUnknownURL(token, response, homeFinal, home, template)}
		for _, hop := range response.Hops {
			answer.Route = append(answer.Route, probeHop{URL: redactURL(hop.URL), Status: hop.Status})
		}
		if response.Data != nil {
			answer.Title = truncateRunes(redactText(storableText(response.Data.Title)), 200)
			answer.Words = response.Data.WordCount
		}
		return answer, response.Data
	}
	sections := []probeSection{{dir: "/"}}
	if len(pages) > 0 {
		sections[0].sample = pages[0].URL
		for _, page := range pages {
			// Головна для порівняння не годиться: її перевіряємо окремо.
			if u, err := url.Parse(page.URL); err == nil && strings.Trim(u.Path, "/") != "" {
				sections[0].sample = page.URL
				break
			}
		}
	}
	for _, section := range append(sections, probeSections(pages)...) {
		answer, data := ask(section)
		if answer.Outcome != unknownOK && answer.Outcome != unknownUnverified {
			// Одна відповідь може бути випадковою, тому вимагаємо такої самої на іншу адресу.
			if again, _ := ask(section); again.Outcome != answer.Outcome {
				answer.Outcome = unknownUnverified
			} else if section.sample != "" && slices.Contains([]string{unknownEmpty, unknownHomeCopy, unknownTemplate}, answer.Outcome) {
				answer.Shell = sameShell(data, site.fetch(ctx, section.sample).Data)
			}
		}
		if answer.Outcome == unknownUnverified {
			probe.State = probeStatePartial
		}
		probe.Items = append(probe.Items, answer)
	}
	return probe
}

func classifyUnknownURL(token string, response probeResult, homeFinal func() string, home func() probeResult, template duplicates.Template) string {
	if response.State != probeAnswered {
		return unknownUnverified
	}
	status := response.status()
	switch {
	case status >= 500:
		return unknownServerError
	case status >= 400:
		return unknownOK
	case status != 200 || response.Data == nil:
		return unknownUnverified
	}
	data := response.Data
	if !strings.Contains(response.Final, token) {
		if response.Final == homeFinal() {
			return unknownHome
		}
		if errorPageText.MatchString(data.Title) || errorPageText.MatchString(data.H1) {
			return unknownErrorPage
		}
		return unknownOther
	}
	if probeNoindex(data) {
		return unknownNoindex
	}
	if errorPageText.MatchString(data.Title) || errorPageText.MatchString(data.H1) {
		return unknownErrorPage
	}
	words := data.WordCount
	if own := data.OwnContent(template); own != nil {
		words = own.Words
	}
	if words < unknownEmptyWords {
		return unknownEmpty
	}
	if main := home().Data; main != nil && main.Title == data.Title && overlapPercent(data, main) >= unknownSamePercent {
		return unknownHomeCopy
	}
	return unknownTemplate
}

func overlapPercent(a, b *SEOData) int {
	common, total := duplicates.Overlap(a.PageText, b.PageText)
	if total == 0 {
		return 0
	}
	return 100 * common / total
}

// sameShell відрізняє сайт, що будує сторінки лише у браузері: для нього сервер
// віддає однаковий HTML і для справжніх, і для вигаданих адрес.
func sameShell(unknown, sample *SEOData) bool {
	if sample == nil || unknown.Title != sample.Title {
		return false
	}
	if unknown.WordCount == 0 && sample.WordCount == 0 {
		return true
	}
	return overlapPercent(unknown, sample) >= unknownShellPercents && overlapPercent(sample, unknown) >= unknownShellPercents
}

var unknownOutcomeText = map[string]string{
	unknownHome:        "Замість помилки сайт перенаправляє на головну.",
	unknownOther:       "Замість помилки сайт перенаправляє на іншу сторінку.",
	unknownErrorPage:   "Сторінка з текстом про помилку має код 200, тому Google бачить її як звичайну.",
	unknownEmpty:       "Сервер відповідає 200 і показує сторінку майже без власного тексту.",
	unknownHomeCopy:    "Сервер відповідає 200 і показує копію головної.",
	unknownTemplate:    "Сервер відповідає 200 і показує звичайний шаблон для будь-якої адреси.",
	unknownServerError: "Замість 404 виникає помилка сервера.",
}

func routeText(route []probeHop) string {
	steps := make([]string, len(route))
	for i, hop := range route {
		steps[i] = fmt.Sprintf("%s (%d)", hop.URL, hop.Status)
	}
	return strings.Join(steps, " → ")
}

func unknownURLRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil || checks.UnknownURLs == nil {
		return err
	}
	for _, item := range checks.UnknownURLs.Items {
		text, problem := unknownOutcomeText[item.Outcome]
		if !problem {
			continue
		}
		lines := []string{text, "Відповідь: " + routeText(item.Route)}
		if item.Title != "" {
			lines = append(lines, "Title: "+item.Title)
		}
		if item.Section != "/" {
			lines = append(lines, "Розділ: "+item.Section)
		}
		row := auditIssueRow{URL: item.URL, Priority: issueHigh, Route: item.Route}
		if len(item.Route) > 0 {
			row.HTTP = fmt.Sprint(item.Route[0].Status)
		}
		if item.Outcome == unknownOther || item.Outcome == unknownServerError {
			row.Priority = issueMedium
		}
		if item.Shell {
			row.Priority = issueMedium
			lines = append(lines, "Справжня сторінка віддає такий самий HTML: сайт, імовірно, будує вміст у браузері. Перевірте, чи додає JavaScript noindex для неіснуючих адрес.")
		}
		row.Evidence = strings.Join(append(lines, "Перевірено двома випадковими адресами."), "\n")
		if err = visit(row); err != nil {
			return err
		}
	}
	return nil
}

func unknownURLSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil || checks.UnknownURLs == nil || len(checks.UnknownURLs.Items) == 0 {
		return "", err
	}
	wrong, hidden := 0, 0
	for _, item := range checks.UnknownURLs.Items {
		if _, problem := unknownOutcomeText[item.Outcome]; problem {
			wrong++
		}
		if item.Outcome == unknownNoindex {
			hidden++
		}
	}
	text := fmt.Sprintf("Перевірено місць на сайті: %d, помилково відповідають: %d.", len(checks.UnknownURLs.Items), wrong)
	if hidden > 0 {
		text += fmt.Sprintf(" Код 200 із noindex: %d — у пошук такі сторінки не потраплять.", hidden)
	}
	return text, nil
}
