package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"golang.org/x/net/publicsuffix"
)

const (
	desktopAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 (compatible; " + UserAgentStr + ")"
	mobileAgent  = "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36 (compatible; " + UserAgentStr + ")"

	mobileSamplePages   = 15
	mobileMinWords      = 50
	mobileTextPercent   = 80 // менше спільного тексту — це вже інший вміст
	mobileLostText      = 60
	mobileMinLostLinks  = 5
	mobileLinksPercent  = 70
	mobileValueMaxRunes = 200
)

const (
	mobileUnavailable = "unavailable"
	mobileRedirect    = "redirect"
	mobileRobots      = "robots"
	mobileCanonical   = "canonical"
	mobileText        = "text"
	mobileTitle       = "title"
	mobileH1          = "h1"
	mobileSchema      = "schema"
	mobileLinks       = "links"
)

// mobileProbe порівнює відповідь сервера для комп'ютера та телефона на вибірці сторінок.
type mobileProbe struct {
	State    string       `json:"state"`
	Compared int          `json:"compared"`
	Sampled  int          `json:"sampled"`
	Pages    []mobilePage `json:"pages"`
}

type mobilePage struct {
	ID    int64              `json:"id"`
	URL   string             `json:"url"`
	Diffs []mobileDifference `json:"diffs"`
}

type mobileDifference struct {
	Kind    string `json:"kind"`
	Desktop string `json:"desktop,omitempty"`
	Mobile  string `json:"mobile,omitempty"`
	Severe  bool   `json:"severe,omitempty"`
}

func (p *mobileProbe) complete() bool { return p != nil && p.State == probeStateDone }

func (p *mobileProbe) missing() string {
	if p == nil {
		return "Цей аудит не порівнював мобільну версію: повторіть його."
	}
	return fmt.Sprintf("Порівняти вдалося %d із %d сторінок вибірки: решту сайт не показав.", p.Compared, p.Sampled)
}

// mobileSample бере головну та найважливіші сторінки з різних розділів: шаблон
// розділу зазвичай один, тому десятка однотипних товарів нового не покаже.
func mobileSample(origin string, pages []probePage) []probePage {
	bySection := map[string][]probePage{}
	var order []string
	var sample []probePage
	for _, page := range pages {
		if page.URL == origin+"/" {
			sample = append(sample, page)
			continue
		}
		u, err := url.Parse(page.URL)
		if err != nil {
			continue
		}
		section, _, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
		if bySection[section] == nil {
			order = append(order, section)
		}
		bySection[section] = append(bySection[section], page)
	}
	for round := 0; len(sample) < mobileSamplePages; round++ {
		added := false
		for _, section := range order {
			if round < len(bySection[section]) && len(sample) < mobileSamplePages {
				sample, added = append(sample, bySection[section][round]), true
			}
		}
		if !added {
			break
		}
	}
	return sample
}

func probeMobile(ctx context.Context, origin string, pages []probePage, template duplicates.Template, desktop, mobile probeFetch) *mobileProbe {
	sample := mobileSample(origin, pages)
	probe := &mobileProbe{State: probeStateDone, Sampled: len(sample), Pages: []mobilePage{}}
	for _, page := range sample {
		first, second := desktop(ctx, page.URL), mobile(ctx, page.URL)
		diffs, ok := compareVersions(first, second, template)
		if ok && len(diffs) > 0 {
			// Випадкові добірки товарів різняться і між двома однаковими запитами:
			// лишаємо тільки те, що повторилося й не змінюється на комп'ютері.
			diffs, ok = confirmDifferences(diffs, first, desktop(ctx, page.URL), mobile(ctx, page.URL), template)
		}
		if !ok {
			probe.State = probeStatePartial
			continue
		}
		probe.Compared++
		if len(diffs) > 0 {
			probe.Pages = append(probe.Pages, mobilePage{ID: page.ID, URL: redactURL(page.URL), Diffs: diffs})
		}
	}
	return probe
}

func confirmDifferences(diffs []mobileDifference, first, desktop, mobile probeResult, template duplicates.Template) ([]mobileDifference, bool) {
	again, ok := compareVersions(desktop, mobile, template)
	unstable, stable := compareVersions(first, desktop, template)
	if !ok || !stable {
		return nil, false
	}
	has := func(list []mobileDifference, kind string) bool {
		return slices.ContainsFunc(list, func(d mobileDifference) bool { return d.Kind == kind })
	}
	return slices.DeleteFunc(diffs, func(d mobileDifference) bool { return !has(again, d.Kind) || has(unstable, d.Kind) }), true
}

// compareVersions повертає false, коли порівнювати нічого: сайт не показав сторінку.
func compareVersions(desktop, mobile probeResult, template duplicates.Template) ([]mobileDifference, bool) {
	if desktop.State != probeAnswered || desktop.status() != http.StatusOK || desktop.Data == nil {
		return nil, false
	}
	if mobile.State != probeAnswered {
		return nil, false
	}
	if mobile.status() != http.StatusOK || mobile.Data == nil {
		return []mobileDifference{{Kind: mobileUnavailable, Desktop: "HTTP 200", Mobile: fmt.Sprintf("HTTP %d", mobile.status()), Severe: true}}, true
	}
	var diffs []mobileDifference
	add := func(kind, a, b string, severe bool) {
		clean := func(value string) string {
			return truncateRunes(redactText(storableText(orDash(value))), mobileValueMaxRunes)
		}
		diffs = append(diffs, mobileDifference{Kind: kind, Desktop: clean(a), Mobile: clean(b), Severe: severe})
	}
	from, errFrom := url.Parse(desktop.Final)
	to, errTo := url.Parse(mobile.Final)
	if errFrom != nil || errTo != nil {
		return nil, false
	}
	if strings.Trim(from.Path, "/") != "" && strings.Trim(to.Path, "/") == "" {
		// Далі порівнювати зайве: телефон отримує зовсім іншу сторінку.
		add(mobileRedirect, redactURL(desktop.Final), redactURL(mobile.Final), true)
		return diffs, true
	}
	d, m := desktop.Data, mobile.Data
	if a, b := versionRobots(d), versionRobots(m); !slices.Equal(a, b) {
		add(mobileRobots, strings.Join(a, ", "), strings.Join(b, ", "), slices.Contains(b, "noindex") && !slices.Contains(a, "noindex"))
	}
	a, b := canonicalKey(desktop.Final, d.CanonicalURL), canonicalKey(mobile.Final, m.CanonicalURL)
	// Окрема мобільна адреса правильно вказує canonical на версію для комп'ютера.
	separate := !strings.EqualFold(from.Host, to.Host)
	ownCanonical := a == "" && b == canonicalKey(mobile.Final, mobile.Final)
	if a != b && !(ownCanonical && !separate) && !(separate && b != "" && (b == a || b == canonicalKey(desktop.Final, desktop.Final))) {
		add(mobileCanonical, redactURL(a), redactURL(b), a != "" && b != "" || separate)
	}
	own := duplicates.Own(d.PageText, template)
	if common, total := duplicates.Overlap(own, m.PageText); total >= mobileMinWords && common*100 < total*mobileTextPercent {
		diffs = append(diffs, mobileDifference{Kind: mobileText, Desktop: fmt.Sprintf("%d слів власного тексту", total),
			Mobile: fmt.Sprintf("збігається %d%%", common*100/total), Severe: common*100 < total*mobileLostText})
	}
	if plainText(d.Title) != plainText(m.Title) {
		add(mobileTitle, d.Title, m.Title, false)
	}
	if d.H1Count > 0 && (m.H1Count == 0 || plainText(d.H1) != plainText(m.H1)) {
		value := m.H1
		if m.H1Count == 0 {
			value = ""
		}
		add(mobileH1, d.H1, value, false)
	}
	if lost := missingItems(schemaTypes(d), schemaTypes(m)); len(lost) > 0 {
		add(mobileSchema, strings.Join(schemaTypes(d), ", "), "немає: "+strings.Join(lost, ", "), false)
	}
	links := versionLinks(d, from)
	if lost := missingItems(links, versionLinks(m, to)); len(lost) >= mobileMinLostLinks && (len(links)-len(lost))*100 < len(links)*mobileLinksPercent {
		add(mobileLinks, fmt.Sprintf("внутрішніх посилань: %d", len(links)), fmt.Sprintf("немає %d, наприклад %s", len(lost), strings.Join(lost[:2], ", ")), false)
	}
	return diffs, true
}

func plainText(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func versionRobots(data *SEOData) []string {
	found := indexRestrictions(data.MetaRobots + "," + data.XRobotsTag)
	var list []string
	for _, name := range []string{"noindex", "nofollow", "nosnippet"} {
		if found[name] {
			list = append(list, name)
		}
	}
	return list
}

func schemaTypes(data *SEOData) []string {
	var types []string
	if data.GEO != nil {
		types = append(types, data.GEO.SchemaTypes...)
	}
	if data.Checks != nil {
		types = append(append(types, data.Checks.Microdata...), data.Checks.RDFa...)
	}
	slices.Sort(types)
	return slices.Compact(types)
}

// versionLinks порівнює шляхи: окрема мобільна версія має інший домен.
func versionLinks(data *SEOData, page *url.URL) []string {
	var links []string
	seen := map[string]bool{}
	for _, link := range data.DiscoveredLinks {
		u, err := url.Parse(link.URL)
		if err != nil || !strings.EqualFold(u.Host, page.Host) || seen[u.RequestURI()] {
			continue
		}
		seen[u.RequestURI()] = true
		links = append(links, redactURL(u.RequestURI()))
	}
	return links
}

func missingItems(all, present []string) []string {
	known := map[string]bool{}
	for _, item := range present {
		known[item] = true
	}
	var missing []string
	for _, item := range all {
		if !known[item] {
			missing = append(missing, item)
		}
	}
	return missing
}

// sameRegisteredDomain дозволяє перейти з site.ua на m.site.ua, але не на чужий сайт.
func sameRegisteredDomain(a, b *url.URL) bool {
	first, errA := publicsuffix.EffectiveTLDPlusOne(a.Hostname())
	second, errB := publicsuffix.EffectiveTLDPlusOne(b.Hostname())
	return errA == nil && errB == nil && first == second && a.Port() == b.Port()
}

var mobileKinds = map[string]string{
	mobileUnavailable: "Сторінка не відкривається на телефоні", mobileRedirect: "На телефоні замість сторінки відкривається головна",
	mobileRobots: "Різні заборони robots", mobileCanonical: "Різний canonical", mobileText: "Різний основний текст",
	mobileTitle: "Різний title", mobileH1: "Різний H1", mobileSchema: "Різні структуровані дані", mobileLinks: "Різна внутрішня навігація",
}

func mobileRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil || checks.Mobile == nil {
		return err
	}
	for _, page := range checks.Mobile.Pages {
		row := auditIssueRow{TargetID: page.ID, URL: page.URL, HTTP: "200", Priority: issueMedium}
		var lines []string
		for _, diff := range page.Diffs {
			if diff.Severe {
				row.Priority = issueHigh
			}
			lines = append(lines, fmt.Sprintf("%s. Комп'ютер: %s. Телефон: %s.", mobileKinds[diff.Kind], diff.Desktop, diff.Mobile))
		}
		row.Evidence = strings.Join(lines, "\n")
		if err = visit(row); err != nil {
			return err
		}
	}
	return nil
}

func mobileSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	checks, err := loadSiteChecks(ctx, q, id)
	if err != nil || checks.Mobile == nil || checks.Mobile.Compared == 0 {
		return "", err
	}
	return fmt.Sprintf("Порівняно сторінок із різних розділів: %d, відрізняються: %d.", checks.Mobile.Compared, len(checks.Mobile.Pages)), nil
}
