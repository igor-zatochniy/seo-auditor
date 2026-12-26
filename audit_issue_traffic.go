package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// trafficPage — сторінка з кліками та її поточний стан.
type trafficPage struct {
	ID                  *int64
	URL                 string
	Clicks, Impressions int64
	Collected           time.Time

	Status             *int
	Scan               string
	Redirect           string
	Noindex, Googlebot bool
	Rule               string
	Probe              *searchPageResult

	Verified bool
	Priority string
	Reasons  []string
}

func loadTrafficPages(ctx context.Context, q reportQuerier, id string) ([]trafficPage, error) {
	rows, err := q.Query(ctx, `SELECT r.target_id,COALESCE(r.safe_url,p.safe_url),p.clicks,p.impressions,p.collected_at,r.status_code,COALESCE(r.scan_status,''),COALESCE(r.redirect_url,''),
		COALESCE(`+parsedPagePredicate+` AND r.geo_signals->'search'->>'google_indexing'='blocked',FALSE),COALESCE(`+googlebotBlockedSQL+`,FALSE),COALESCE(`+googlebotRuleSQL+`,''),p.result
		FROM (`+searchPagesSQL+`) p LEFT JOIN audit_results r ON r.run_id=$1 AND r.target_fingerprint=p.fingerprint
		WHERE p.clicks>0 ORDER BY p.clicks DESC,p.impressions DESC,p.fingerprint`, id)
	if err != nil {
		return nil, err
	}
	var pages []trafficPage
	redirects := false
	for rows.Next() {
		var page trafficPage
		var raw []byte
		if err = rows.Scan(&page.ID, &page.URL, &page.Clicks, &page.Impressions, &page.Collected, &page.Status, &page.Scan, &page.Redirect, &page.Noindex, &page.Googlebot, &page.Rule, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		if raw != nil {
			if err = json.Unmarshal(raw, &page.Probe); err != nil {
				rows.Close()
				return nil, fmt.Errorf("decode search page result: %w", err)
			}
		}
		redirects = redirects || page.Scan == scanStatusRedirect
		pages = append(pages, page)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var routes map[int64]redirectRoute
	if redirects {
		if routes, err = traceRedirects(ctx, q, id); err != nil {
			return nil, err
		}
	}
	for i := range pages {
		pages[i].assess(routes)
	}
	return pages, nil
}

func (p *trafficPage) report(priority, reason string) {
	if p.Priority == "" || priorityRank(priority) < priorityRank(p.Priority) {
		p.Priority = priority
	}
	p.Reasons = append(p.Reasons, reason)
}

func (p *trafficPage) assess(routes map[int64]redirectRoute) {
	blocked := func(rule string) {
		p.report(issueCritical, "Закрита для Googlebot у robots.txt: "+orDash(rule))
	}
	if p.Scan != "" && p.Scan != scanStatusFailed {
		p.Verified = true
		if p.Googlebot {
			blocked(p.Rule)
		}
		switch {
		case p.Scan == scanStatusRedirect:
			p.assessRoute(routes)
		case p.Scan == scanStatusBlockedByRobots:
			p.Verified = p.Googlebot
		case p.Status == nil:
			p.Verified = false
		default:
			p.assessStatus(*p.Status)
		}
		if p.Noindex {
			p.report(issueCritical, "Закрита від індексації (noindex)")
		}
		return
	}
	probe := p.Probe
	if probe == nil {
		return
	}
	if probe.Googlebot == "blocked" {
		p.Verified = true
		blocked(probe.Rule)
	}
	if len(probe.Route) == 0 {
		return
	}
	status := probe.Route[len(probe.Route)-1].Status
	switch {
	case probe.State == probeLoop:
		p.Verified = true
		p.report(issueCritical, "Перенаправляє по колу: "+routeText(probe.Route))
		return
	case probe.State == probeExternal:
		p.Verified = true
		p.report(issueMedium, "Перенаправляє на інший сайт: "+strings.TrimSuffix(routeText(probe.Route), " (0)"))
		return
	case probe.State != probeAnswered:
		return
	}
	p.Verified = true
	switch {
	case len(probe.Route) > 1 && status >= 400:
		p.report(issueCritical, "Перенаправляє на помилку: "+routeText(probe.Route))
	case len(probe.Route) > 1:
		p.reportRedirect(routeText(probe.Route), probe.Home)
	default:
		p.assessStatus(status)
	}
	if probe.Noindex {
		p.report(issueCritical, "Закрита від індексації (noindex)")
	}
}

func (p *trafficPage) assessStatus(status int) {
	switch {
	case status >= 500:
		p.report(issueCritical, fmt.Sprintf("Помилка сервера: HTTP %d", status))
	case status >= 400:
		p.report(issueCritical, fmt.Sprintf("Сторінка не відкривається: HTTP %d", status))
	}
}

func (p *trafficPage) assessRoute(routes map[int64]redirectRoute) {
	route, ok := routes[*p.ID]
	if !ok {
		p.report(issueMedium, "Перенаправляє на "+orDash(p.Redirect))
		return
	}
	steps := make([]probeHop, 0, len(route.Steps))
	for _, step := range route.Steps {
		hop := probeHop{URL: step.URL}
		if step.HTTP != nil {
			hop.Status = *step.HTTP
		}
		steps = append(steps, hop)
	}
	text := strings.ReplaceAll(routeText(steps), " (0)", "")
	switch {
	case route.endless():
		p.report(issueCritical, "Перенаправляє по колу: "+text)
	case route.broken():
		p.report(issueCritical, "Перенаправляє на помилку: "+text)
	case route.State == "not_audited":
		p.report(issueMedium, "Перенаправляє на "+route.Destination+" — цю адресу аудит не перевіряв")
	default:
		p.reportRedirect(text, route.Steps[len(route.Steps)-1].ID == 1)
	}
}

func (p *trafficPage) reportRedirect(route string, home bool) {
	if home {
		p.report(issueHigh, "Перенаправляє на головну: "+route+"\nGoogle вважає такий редирект прихованою помилкою 404, якщо сторінки про різне.")
		return
	}
	p.report(issueMedium, "Перенаправляє на іншу адресу: "+route)
}

func trafficLossRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	pages, err := loadTrafficPages(ctx, q, id)
	if err != nil {
		return err
	}
	for _, page := range pages {
		if page.Priority == "" {
			continue
		}
		row := auditIssueRow{URL: page.URL, Priority: page.Priority,
			Evidence: fmt.Sprintf("Кліків: %s, показів: %s\n%s", groupedNumber(page.Clicks), groupedNumber(page.Impressions), strings.Join(page.Reasons, "\n"))}
		if page.ID != nil {
			row.TargetID = *page.ID
		} else {
			row.Evidence += "\nОбхід цю сторінку не знайшов: на неї немає посилань."
		}
		if page.Status != nil {
			row.HTTP = fmt.Sprint(*page.Status)
		} else if page.Probe != nil && len(page.Probe.Route) > 0 {
			row.HTTP = fmt.Sprint(page.Probe.Route[0].Status)
		}
		if err = visit(row); err != nil {
			return err
		}
	}
	return nil
}

type trafficTotals struct {
	pages, lost, unverified int
	clicks, lostClicks      int64
	collected               time.Time
}

func loadTrafficTotals(ctx context.Context, q reportQuerier, id string) (trafficTotals, error) {
	var totals trafficTotals
	pages, err := loadTrafficPages(ctx, q, id)
	for _, page := range pages {
		totals.pages++
		totals.clicks += page.Clicks
		if page.Collected.After(totals.collected) {
			totals.collected = page.Collected
		}
		if page.Priority != "" {
			totals.lost++
			totals.lostClicks += page.Clicks
		} else if !page.Verified {
			totals.unverified++
		}
	}
	return totals, err
}

func trafficLossSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	totals, err := loadTrafficTotals(ctx, q, id)
	if err != nil || totals.pages == 0 {
		return "", err
	}
	text := fmt.Sprintf("Сторінок із кліками: %d, під загрозою: %d. Це %s із %s кліків (%s). Дані Search Console завантажено %s.",
		totals.pages, totals.lost, groupedNumber(totals.lostClicks), groupedNumber(totals.clicks),
		percentLabel(int(totals.lostClicks), int(totals.clicks)), totals.collected.Format("02.01.2006"))
	if totals.unverified > 0 {
		text += fmt.Sprintf(" Ще не перевірено: %d.", totals.unverified)
	}
	return text, nil
}

func (t trafficTotals) missing() string {
	switch {
	case t.pages == 0:
		return "Завантажте CSV «Сторінки» з Google Search Console на вкладці «Повнота обходу» в «Усіх даних». Без кліків цю перевірку виконати неможливо."
	case t.unverified > 0:
		return fmt.Sprintf("Сторінок із кліками, яких цей аудит не відкривав: %d. Повторіть аудит сайту: програма перевірить їх сама.", t.unverified)
	}
	return ""
}

// groupedNumber розділяє тисячі нерозривним пробілом: 12 500.
func groupedNumber(value int64) string {
	digits := fmt.Sprint(value)
	var b strings.Builder
	for i, r := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteRune('\u00a0')
		}
		b.WriteRune(r)
	}
	return b.String()
}
