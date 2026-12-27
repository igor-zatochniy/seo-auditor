package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
)

type redirectRoute struct {
	crawler.URLRoute
	Hops    int
	Inlinks int64
}

func (r redirectRoute) broken() bool {
	return r.State == "http_error"
}

func (r redirectRoute) endless() bool {
	return r.State == "loop" || r.State == "hop_limit"
}

// loadRedirectNodes читає редиректи та сторінки, на які вони ведуть.
func loadRedirectNodes(ctx context.Context, q reportQuerier, id string) ([]crawler.RouteNode, func(string, string) (crawler.RouteNode, bool), error) {
	rows, err := q.Query(ctx, `SELECT `+routeNodeColumns+routeNodeJoin+` WHERE r.run_id=$1 AND (r.scan_status='redirect'
		OR EXISTS(SELECT 1 FROM audit_site_edges e WHERE e.run_id=r.run_id AND e.to_fingerprint=r.target_fingerprint AND e.kind='redirect')
		OR NOT EXISTS(SELECT 1 FROM audit_site_crawls s WHERE s.run_id=r.run_id)) ORDER BY r.target_id`, id)
	if err != nil {
		return nil, nil, err
	}
	nodes, err := readRouteNodes(rows)
	if err != nil {
		return nil, nil, err
	}
	known := make(map[string]crawler.RouteNode, len(nodes))
	for _, node := range nodes {
		known[routeKey(node.KeyID, node.Fingerprint)] = node
	}
	return nodes, func(key, fingerprint string) (crawler.RouteNode, bool) {
		node, ok := known[routeKey(key, fingerprint)]
		return node, ok
	}, nil
}

// traceRedirects повертає маршрут кожної адреси, що перенаправляє.
func traceRedirects(ctx context.Context, q reportQuerier, id string) (map[int64]redirectRoute, error) {
	nodes, lookup, err := loadRedirectNodes(ctx, q, id)
	if err != nil {
		return nil, err
	}
	routes := map[int64]redirectRoute{}
	for _, node := range nodes {
		if node.Status == scanStatusRedirect {
			routes[node.ID] = redirectRoute{URLRoute: crawler.TraceURLRoute(ctx, node, "redirect", lookup)}
		}
	}
	return routes, ctx.Err()
}

// loadRedirectRoutes повертає по одному маршруту від кожного початку ланцюжка.
// Проміжна адреса окремо не потрапляє у список, а петля без входу — лише раз.
func loadRedirectRoutes(ctx context.Context, q reportQuerier, id string) ([]redirectRoute, error) {
	nodes, lookup, err := loadRedirectNodes(ctx, q, id)
	if err != nil {
		return nil, err
	}
	middle := map[int64]bool{}
	for _, node := range nodes {
		if ref := node.Reference("redirect"); node.Status == "redirect" && ref != nil {
			for _, fingerprint := range ref.Fingerprints {
				if next, ok := lookup(node.KeyID, fingerprint); ok && next.ID != node.ID {
					middle[next.ID] = true
				}
			}
		}
	}
	var routes []redirectRoute
	seen := map[int64]bool{}
	for _, headsOnly := range []bool{true, false} {
		for _, node := range nodes {
			if node.Status != "redirect" || seen[node.ID] || headsOnly && middle[node.ID] {
				continue
			}
			route := redirectRoute{URLRoute: crawler.TraceURLRoute(ctx, node, "redirect", lookup)}
			route.Hops = len(route.Steps) - 1
			if route.State == "not_audited" {
				route.Hops++
			}
			for _, step := range route.Steps {
				seen[step.ID] = true
			}
			if route.broken() || route.endless() || route.Hops > 1 {
				routes = append(routes, route)
			}
		}
	}
	if len(routes) == 0 {
		return nil, ctx.Err()
	}
	ids := make([]int64, len(routes))
	for i, route := range routes {
		ids[i] = route.Steps[0].ID
	}
	counts, err := q.Query(ctx, `SELECT target_id,internal_inlinks_count FROM audit_site_nodes WHERE run_id=$1 AND target_id=ANY($2::BIGINT[]) AND internal_inlinks_count IS NOT NULL`, id, ids)
	if err != nil {
		return nil, err
	}
	defer counts.Close()
	inlinks := map[int64]int64{}
	for counts.Next() {
		var target, count int64
		if err = counts.Scan(&target, &count); err != nil {
			return nil, err
		}
		inlinks[target] = count
	}
	for i := range routes {
		routes[i].Inlinks = inlinks[routes[i].Steps[0].ID]
	}
	return routes, counts.Err()
}

func redirectRouteEvidence(route redirectRoute) string {
	steps := make([]string, 0, len(route.Steps)+1)
	temporary := 0
	for _, step := range route.Steps {
		code := "код невідомий"
		if step.HTTP != nil {
			code = fmt.Sprint(*step.HTTP)
			if step.Status == "redirect" && (*step.HTTP == 302 || *step.HTTP == 303 || *step.HTTP == 307) {
				temporary++
			}
		}
		steps = append(steps, step.URL+" ("+code+")")
	}
	last := route.Steps[len(route.Steps)-1]
	var final string
	switch route.State {
	case "loop":
		final = "Петля: маршрут повертається на вже пройдену адресу. Googlebot не зберігає cookie, тому не дістанеться сторінки, навіть якщо вона відкривається у браузері."
	case "hop_limit":
		final = fmt.Sprintf("Після %d переходів сторінка так і не відкрилася.", crawler.MaxRouteHops)
	case "http_error":
		final = fmt.Sprintf("Кінцева відповідь: HTTP %d.", *last.HTTP)
	case "not_audited":
		steps = append(steps, route.Destination+" (не перевірено)")
		final = "Кінцеву адресу цей аудит не перевіряв."
	case "unverified":
		final = "Кінцеву адресу не вдалося перевірити."
	default:
		final = "Кінцева відповідь: HTTP 200."
		if last.Noindex {
			final += " Кінцева сторінка закрита від індексації."
		}
	}
	lines := []string{"Маршрут: " + strings.Join(steps, " → "), fmt.Sprintf("Переходів: %d", route.Hops), final}
	if temporary > 0 {
		lines = append(lines, fmt.Sprintf("Тимчасових редиректів у маршруті: %d", temporary))
	}
	if route.Inlinks > 0 {
		lines = append(lines, fmt.Sprintf("Внутрішніх сторінок із посиланням: %d", route.Inlinks))
	}
	if route.Steps[0].Sitemap {
		lines = append(lines, "Є в sitemap")
	}
	return strings.Join(lines, "\n")
}

func redirectChainRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	routes, err := loadRedirectRoutes(ctx, q, id)
	if err != nil {
		return err
	}
	for _, route := range routes {
		start := route.Steps[0]
		row := auditIssueRow{TargetID: start.ID, URL: start.URL, Evidence: redirectRouteEvidence(route), Priority: issueHigh}
		if start.HTTP != nil {
			row.HTTP = fmt.Sprint(*start.HTTP)
		}
		for _, step := range route.Steps {
			hop := probeHop{URL: step.URL}
			if step.HTTP != nil {
				hop.Status = *step.HTTP
			}
			row.Route = append(row.Route, hop)
		}
		if route.State == "not_audited" {
			row.Route = append(row.Route, probeHop{URL: route.Destination})
		}
		if route.broken() || route.endless() {
			row.Priority = issueCritical
		}
		if err = visit(row); err != nil {
			return err
		}
	}
	return nil
}

func redirectChainSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	routes, err := loadRedirectRoutes(ctx, q, id)
	if err != nil || len(routes) == 0 {
		return "", err
	}
	var chains, loops, broken, longest int
	for _, route := range routes {
		switch {
		case route.endless():
			loops++
		case route.broken():
			broken++
		default:
			chains++
		}
		if !route.endless() {
			longest = max(longest, route.Hops)
		}
	}
	text := fmt.Sprintf("Петель: %d. Редиректів на помилку: %d. Ланцюжків: %d.", loops, broken, chains)
	if longest > 1 {
		text += fmt.Sprintf(" Найдовший маршрут — переходів: %d.", longest)
	}
	return text, nil
}
