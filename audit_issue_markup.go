package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"github.com/igor-zatochniy/seo-auditor/internal/seo"
	"github.com/jackc/pgx/v5"
)

const headBreakEvidence = `concat_ws(E'\n','Рядок '||(r.checks->'head_break'->>'line')||': '||(r.checks->'head_break'->>'element'),
	CASE WHEN r.checks->'head_break'->'lost' IS NOT NULL THEN 'Під загрозою, бо стоять нижче: '||(SELECT string_agg(v,', ') FROM jsonb_array_elements_text(r.checks->'head_break'->'lost') v)
	 ELSE 'Title, Description, Canonical, Robots і Hreflang стоять вище, тому поки не постраждали' END)`

// headBreakSummary показує, що причина зазвичай одна: рядок у шаблоні сайту.
func headBreakSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	var element string
	var pages, affected int
	err := q.QueryRow(ctx, `SELECT COALESCE((SELECT r.checks->'head_break'->>'element' FROM audit_results r WHERE r.run_id=$1 AND `+parsedPagePredicate+` AND r.checks->'head_break' IS NOT NULL
		GROUP BY 1 ORDER BY COUNT(*) DESC,1 LIMIT 1),''),COUNT(*),COUNT(*) FILTER(WHERE r.checks->'head_break'->'lost' IS NOT NULL)
		FROM audit_results r WHERE r.run_id=$1 AND `+parsedPagePredicate+` AND r.checks->'head_break' IS NOT NULL`, id).Scan(&element, &pages, &affected)
	if err != nil || pages == 0 {
		return "", err
	}
	return fmt.Sprintf("Сторінок: %d, із них важливі теги під загрозою на %d. Найчастіша причина: %s.", pages, affected, redactText(element)), nil
}

// Відгуки чи статті на другій сторінці інші навіть за тих самих посилань.
const paginationSamePercent = 70

type paginatedPage struct {
	ID, FirstID int64
	URL, First  string
	Page        int
	Sketch      string
	Compared    bool
	// Common — відсоток спільного власного тексту, коли він помітно різний.
	Common   *int
	NewLinks []string
}

// loadPaginatedPages порівнює посилання сторінки списку з першою. Коли нових
// немає, сервер, імовірно, ігнорує номер сторінки, і canonical на першу доречний.
func loadPaginatedPages(ctx context.Context, q reportQuerier, id string) ([]paginatedPage, error) {
	rows, err := q.Query(ctx, `SELECT r.target_id,r.safe_url,(r.checks->'pagination'->>'page')::INT,r.canonical_url,COALESCE(r.checks->'own'->'signature'->>'minhash','') FROM audit_results r
		WHERE r.run_id=$1 AND `+parsedPagePredicate+` AND r.checks->'pagination'->>'canonical_to_first'='true'
		AND COALESCE(r.geo_signals->'search'->>'google_indexing','')<>'blocked' ORDER BY r.target_id`, id)
	if err != nil {
		return nil, err
	}
	var pages []paginatedPage
	var addresses []string
	owners := map[string][]int{}
	var page paginatedPage
	if _, err = pgx.ForEachRow(rows, []any{&page.ID, &page.URL, &page.Page, &page.First, &page.Sketch}, func() error {
		page.First = resolveListing(page.URL, page.First)
		for _, address := range []string{page.First, strings.TrimSuffix(page.First, "/"), page.First + "/"} {
			addresses, owners[address] = append(addresses, address), append(owners[address], len(pages))
		}
		pages = append(pages, page)
		return nil
	}); err != nil || len(pages) == 0 {
		return nil, err
	}
	if rows, err = q.Query(ctx, `SELECT r.target_id,r.safe_url,COALESCE(r.checks->'own'->'signature'->>'minhash','') FROM audit_results r WHERE r.run_id=$1 AND r.safe_url=ANY($2::TEXT[]) AND `+parsedPagePredicate+` ORDER BY r.target_id`, id, addresses); err != nil {
		return nil, err
	}
	var target int64
	var address, sketch string
	if _, err = pgx.ForEachRow(rows, []any{&target, &address, &sketch}, func() error {
		for _, i := range owners[address] {
			pages[i].FirstID = target
			if common, ok := duplicates.Similarity(pages[i].Sketch, sketch); ok && common < paginationSamePercent {
				pages[i].Common = &common
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	links := map[int64]map[string]bool{}
	for i := range pages {
		if pages[i].FirstID == 0 {
			continue
		}
		own, err := listingLinks(ctx, q, id, pages[i].ID)
		if err != nil {
			return nil, err
		}
		first, ok := links[pages[i].FirstID]
		if !ok {
			list, err := listingLinks(ctx, q, id, pages[i].FirstID)
			if err != nil {
				return nil, err
			}
			first = map[string]bool{}
			for _, link := range list {
				first[link.key] = true
			}
			links[pages[i].FirstID] = first
		}
		pages[i].Compared = len(own) > 0 && len(first) > 0
		for _, link := range own {
			if !first[link.key] && strings.TrimSuffix(link.url, "/") != strings.TrimSuffix(pages[i].First, "/") {
				pages[i].NewLinks = append(pages[i].NewLinks, link.url)
			}
		}
	}
	return pages, nil
}

// resolveListing перетворює відносний canonical на повну адресу.
func resolveListing(page, canonical string) string {
	base, err := url.Parse(page)
	if err != nil {
		return canonical
	}
	ref, err := base.Parse(canonical)
	if err != nil {
		return canonical
	}
	if normalized, _, err := normalizeSiteURL(ref.String(), true); err == nil {
		return normalized
	}
	return ref.String()
}

type listingLink struct{ key, url string }

// listingLinks відкидає посилання на інші сторінки пагінації: вони різні завжди.
func listingLinks(ctx context.Context, q reportQuerier, id string, target int64) ([]listingLink, error) {
	rows, err := q.Query(ctx, `SELECT encode(e.to_fingerprint,'hex'),e.safe_url FROM audit_site_edges e WHERE e.run_id=$1 AND e.from_target_id=$2 AND e.is_internal AND e.kind='link' ORDER BY e.ordinal`, id, target)
	if err != nil {
		return nil, err
	}
	var links []listingLink
	seen := map[string]bool{}
	var key, address string
	_, err = pgx.ForEachRow(rows, []any{&key, &address}, func() error {
		if u, parseErr := url.Parse(address); parseErr == nil {
			if number, _ := seo.SplitPagination(u); number == 0 && !seen[key] {
				seen[key], links = true, append(links, listingLink{key, address})
			}
		}
		return nil
	})
	return links, err
}

func paginationCanonicalRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	pages, err := loadPaginatedPages(ctx, q, id)
	if err != nil {
		return err
	}
	for _, page := range pages {
		if page.Compared && len(page.NewLinks) == 0 && page.Common == nil {
			continue
		}
		row := auditIssueRow{TargetID: page.ID, URL: page.URL, HTTP: "200", Evidence: fmt.Sprintf("Сторінка %d вказує canonical на першу: %s", page.Page, page.First)}
		if len(page.NewLinks) == 0 && page.Common != nil {
			row.Evidence += fmt.Sprintf("\nТекст відрізняється від першої сторінки: спільного %d%%.", *page.Common)
		} else if page.Compared {
			row.Evidence += fmt.Sprintf("\nПосилань, яких немає на першій сторінці: %d. Наприклад: %s", len(page.NewLinks), strings.Join(page.NewLinks[:min(2, len(page.NewLinks))], ", "))
		} else {
			row.Priority = issueMedium
			row.Evidence += "\nПорівняти вміст із першою сторінкою не вдалося: її немає серед перевірених."
		}
		if err = visit(row); err != nil {
			return err
		}
	}
	return nil
}

func paginationCanonicalSummary(ctx context.Context, q reportQuerier, id string) (string, error) {
	var all int
	if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM audit_results r WHERE r.run_id=$1 AND `+parsedPagePredicate+` AND r.checks->'pagination' IS NOT NULL`, id).Scan(&all); err != nil || all == 0 {
		return "", err
	}
	wrong := 0
	if err := paginationCanonicalRows(ctx, q, id, func(auditIssueRow) error { wrong++; return nil }); err != nil {
		return "", err
	}
	return fmt.Sprintf("Сторінок пагінації перевірено: %d, із canonical на першу: %d.", all, wrong), nil
}
