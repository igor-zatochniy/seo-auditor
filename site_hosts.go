package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

const (
	hostOK                 = "ok"
	hostDuplicate          = "duplicate"
	hostDuplicateCanonical = "duplicate_canonical"
	hostHome               = "home"
	hostOther              = "other_page"
	hostElsewhere          = "elsewhere"
	hostForeign            = "foreign_content"
	hostTemporary          = "temporary"
	hostLong               = "long"
	hostError              = "error"
	hostCertificate        = "certificate"
	hostAbsent             = "absent"
	hostUnverified         = "unverified"

	hostProbePages   = 3
	hostLongRedirect = 3
	// Менше спільного тексту — це вже не копія сайту, а сторінка хостингу чи інший сайт.
	hostCopyPercent = 50
)

// hostProbe порівнює http, https, www та без www.
type hostProbe struct {
	State    string        `json:"state"`
	Main     string        `json:"main"`
	Reason   string        `json:"reason,omitempty"`
	Variants []hostVariant `json:"variants"`
}

type hostVariant struct {
	Origin string       `json:"origin"`
	Pages  []hostAnswer `json:"pages"`
}

type hostAnswer struct {
	URL     string     `json:"url"`
	Outcome string     `json:"outcome"`
	Route   []probeHop `json:"route,omitempty"`
}

func (p *hostProbe) complete() bool { return p != nil && p.State == probeStateDone }

func (p *hostProbe) missing() string {
	switch {
	case p == nil:
		return "Цей аудит не перевіряв варіанти адреси сайту: повторіть його."
	case p.Reason != "":
		return p.Reason
	}
	return "Не всі варіанти адреси сайту дали однозначну відповідь."
}

// hostVariantOrigins повертає адреси, з яких люди та старі посилання можуть
// прийти на той самий сайт. Нестандартний порт і піддомен варіантів не мають.
func hostVariantOrigins(main *url.URL) []string {
	host := main.Hostname()
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return nil
	}
	schemes := []string{"https", "http"}
	port := ""
	if main.Port() != "" {
		schemes, port = []string{main.Scheme}, ":"+main.Port()
	}
	bare, hadWWW := strings.CutPrefix(host, "www.")
	hosts := []string{host}
	if registered, err := publicsuffix.EffectiveTLDPlusOne(bare); hadWWW || err == nil && registered == bare {
		hosts = []string{bare, "www." + bare}
	}
	var origins []string
	for _, scheme := range schemes {
		for _, name := range hosts {
			if origin := scheme + "://" + name + port; origin != main.Scheme+"://"+main.Host {
				origins = append(origins, origin)
			}
		}
	}
	return origins
}

// hostProbePaths бере головну та найважливіші внутрішні сторінки з різних розділів.
func hostProbePaths(pages []probePage) []string {
	paths := []string{"/"}
	sections := map[string]bool{}
	for _, distinct := range []bool{true, false} {
		for _, page := range pages {
			u, err := url.Parse(page.URL)
			if err != nil || len(paths) > hostProbePages {
				continue
			}
			section, _, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
			if section == "" || distinct && sections[section] || slices.Contains(paths, u.RequestURI()) {
				continue
			}
			sections[section] = true
			paths = append(paths, u.RequestURI())
		}
	}
	return paths
}

func probeHostVariants(ctx context.Context, origin string, pages []probePage, site siteAsker) *hostProbe {
	probe := &hostProbe{State: probeStateDone, Main: origin, Variants: []hostVariant{}}
	main, err := url.Parse(origin)
	if err != nil {
		return nil
	}
	if main.Scheme == "http" && main.Port() == "" {
		// Коли обидві версії відкриваються, основною має бути захищена.
		secure := "https://" + main.Host
		if answer := site.fetch(ctx, secure+"/"); answer.State == probeAnswered && answer.status() == 200 && strings.HasPrefix(answer.Final, secure+"/") {
			probe.Main, main.Scheme = secure, "https"
		}
	}
	origins := hostVariantOrigins(main)
	if len(origins) == 0 {
		probe.State, probe.Reason = probeStateSkipped, "Варіантів www і HTTPS тут немає: сайт працює за IP-адресою, локальною назвою або на нестандартному порту."
		return probe
	}
	paths := hostProbePaths(pages)
	expected := make([]probeResult, len(paths))
	for i, path := range paths {
		expected[i] = site.page(ctx, probe.Main+path)
	}
	homeFinal := expected[0].Final
	for _, address := range origins {
		variant := hostVariant{Origin: address, Pages: []hostAnswer{}}
		for i, path := range paths {
			response := site.fetch(ctx, address+path)
			if strings.HasPrefix(response.Final, address+"/") && response.Data != nil && expected[i].Data != nil && expected[i].Data.PageText == nil && response.Data.Title != expected[i].Data.Title {
				// Title різний: щоб відрізнити копію від чужої сторінки, потрібен текст.
				expected[i] = site.fetch(ctx, probe.Main+path)
			}
			answer := hostAnswer{URL: redactURL(address + path), Outcome: classifyHostAnswer(address, response, expected[i], homeFinal, i > 0, probe.Main)}
			for _, hop := range response.Hops {
				answer.Route = append(answer.Route, probeHop{URL: redactURL(hop.URL), Status: hop.Status})
			}
			if response.State == probeExternal {
				answer.Route = append(answer.Route, probeHop{URL: redactURL(response.Final)})
			}
			variant.Pages = append(variant.Pages, answer)
			if answer.Outcome == hostUnverified {
				probe.State = probeStatePartial
			}
			if slices.Contains([]string{hostAbsent, hostCertificate, hostUnverified}, answer.Outcome) && i == 0 {
				break // решта сторінок цієї адреси відповість так само
			}
		}
		probe.Variants = append(probe.Variants, variant)
	}
	return probe
}

func classifyHostAnswer(variant string, response, expected probeResult, homeFinal string, internal bool, main string) string {
	switch response.State {
	case probeNoDomain, probeUnreachable:
		return hostAbsent
	case probeCertificate:
		return hostCertificate
	case probeExternal:
		return hostElsewhere
	case probeAnswered:
	default:
		return hostUnverified
	}
	if expected.State != probeAnswered || expected.status() != 200 {
		return hostUnverified
	}
	if response.status() >= 400 {
		return hostError
	}
	if response.status() != 200 {
		return hostUnverified
	}
	if strings.HasPrefix(response.Final, variant+"/") {
		if response.Data != nil && expected.Data != nil && response.Data.Title != expected.Data.Title && overlapPercent(expected.Data, response.Data) < hostCopyPercent {
			return hostForeign
		}
		if response.Data != nil && strings.HasPrefix(response.Data.CanonicalURL, main+"/") {
			return hostDuplicateCanonical
		}
		return hostDuplicate
	}
	if response.Final != expected.Final {
		switch {
		case internal && response.Final == homeFinal:
			return hostHome
		case strings.HasPrefix(response.Final, main+"/"):
			return hostOther
		}
		return hostElsewhere
	}
	for _, hop := range response.Hops {
		if hop.Status == 302 || hop.Status == 303 || hop.Status == 307 {
			return hostTemporary
		}
	}
	if len(response.Hops) > hostLongRedirect {
		return hostLong
	}
	return hostOK
}

var hostOutcomes = map[string]struct{ priority, text string }{
	hostDuplicate:          {issueHigh, "Сторінка відкривається без редиректу: це повна копія сайту за іншою адресою."},
	hostHome:               {issueHigh, "Внутрішня сторінка перенаправляє на головну, а не на таку саму сторінку основної версії."},
	hostElsewhere:          {issueHigh, "Редирект веде не на основну версію сайту."},
	hostForeign:            {issueMedium, "Замість сайту тут відкривається інший вміст, наприклад сторінка хостингу."},
	hostDuplicateCanonical: {issueMedium, "Сторінка відкривається без редиректу. Canonical веде на основну версію, але це лише підказка для Google."},
	hostOther:              {issueMedium, "Редирект веде на іншу сторінку основної версії."},
	hostTemporary:          {issueMedium, "Редирект тимчасовий (302, 303 або 307). Для постійної адреси потрібен 301 або 308."},
	hostError:              {issueMedium, "Замість редиректу — помилка: старі посилання на цю адресу не працюють."},
	hostCertificate:        {issueMedium, "Сертифікат не діє для цієї адреси: браузер покаже попередження замість сайту."},
	hostLong:               {issueLow, "Редирект правильний, але довгий: три переходи або більше."},
}

func hostVariantRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil || checks.Hosts == nil {
		return err
	}
	for _, variant := range checks.Hosts.Variants {
		row := auditIssueRow{URL: variant.Origin + "/"}
		lines := []string{"Основна версія: " + checks.Hosts.Main}
		described := map[string]bool{}
		for _, page := range variant.Pages {
			problem, found := hostOutcomes[page.Outcome]
			if !found {
				continue
			}
			if row.Priority == "" || priorityRank(problem.priority) < priorityRank(row.Priority) {
				row.Priority = problem.priority
			}
			if row.HTTP == "" && len(page.Route) > 0 {
				row.HTTP, row.Route = fmt.Sprint(page.Route[0].Status), page.Route
			}
			if !described[page.Outcome] {
				described[page.Outcome] = true
				lines = append(lines, problem.text)
			}
			route := page.URL
			if len(page.Route) > 0 {
				route = strings.TrimSuffix(routeText(page.Route), " (0)")
			}
			lines = append(lines, "• "+route)
		}
		if row.Priority == "" {
			continue
		}
		row.Evidence = strings.Join(lines, "\n")
		if err = visit(row); err != nil {
			return err
		}
	}
	return nil
}

func priorityRank(key string) int {
	return slices.IndexFunc(issuePriorities, func(p struct{ Key, Label string }) bool { return p.Key == key })
}

func hostVariantSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil || checks.Hosts == nil || len(checks.Hosts.Variants) == 0 {
		return "", err
	}
	var redirected, absent, wrong int
	for _, variant := range checks.Hosts.Variants {
		outcomes := map[string]bool{}
		for _, page := range variant.Pages {
			outcomes[page.Outcome] = true
		}
		switch {
		case len(outcomes) == 1 && outcomes[hostOK]:
			redirected++
		case outcomes[hostAbsent]:
			absent++
		case !outcomes[hostUnverified]:
			wrong++
		}
	}
	text := fmt.Sprintf("Основна версія: %s. Правильно перенаправляють: %d, з помилками: %d", checks.Hosts.Main, redirected, wrong)
	if absent > 0 {
		text += fmt.Sprintf(", не відповідають: %d", absent)
	}
	return text + ".", nil
}
