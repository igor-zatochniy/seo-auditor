package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"github.com/igor-zatochniy/seo-auditor/internal/structureddata"
	"github.com/jackc/pgx/v5"
)

// Товар із canonical на головну помилково називали зайвою адресою в sitemap. За такою
// порадою з sitemap зникали живі товари, а сама помилка лишалася. Тут вона окремо:
// сторінка віддає замість себе іншу, хоча вміст у них різний.

type canonicalPage struct {
	ID      int64
	URL     string
	Title   string
	H1      string
	Sketch  string
	Kind    string
	Status  int
	Target  string
	Sitemap bool
	// Blocked — сторінку ще й закрито для Googlebot, тож у sitemap вона зайва і без canonical.
	Blocked bool
}

type wrongCanonical struct {
	canonicalPage
	Evidence string
}

// Копія, версія для друку чи /index.php мають здебільшого той самий текст, і їхній canonical
// правильний. У різних сторінок спільного майже немає, тож досить і сорока відсотків.
const canonicalSamePercent = 40

// sameContent порівнює власний текст без меню й підвалу. Коли його замало, судить за назвами.
func sameContent(a, b *canonicalPage) (same bool, percent int, known bool) {
	if percent, known = duplicates.Similarity(a.Sketch, b.Sketch); known {
		return percent >= canonicalSamePercent, percent, true
	}
	alike := func(x, y string) bool { return strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(y)) }
	return alike(a.Title, b.Title) && alike(a.H1, b.H1), 0, false
}

func judgeCanonical(page, target *canonicalPage) (evidence string, wrong bool) {
	from, err := url.Parse(page.URL)
	if err != nil {
		return "", false
	}
	to, err := url.Parse(target.URL)
	if err != nil || target.Status != 200 || target.ID == page.ID {
		return "", false
	}
	same, percent, known := sameContent(page, target)
	home := homePath(to.Path) && to.RawQuery == ""
	switch {
	case same, homePath(from.Path) && from.RawQuery == "":
		return "", false
	case home:
		evidence = "Canonical веде на головну: " + target.URL
	case (page.Kind == kindProduct || page.Kind == kindArticle) && page.Kind != target.Kind:
		name := "Товар"
		if page.Kind == kindArticle {
			name = "Стаття"
		}
		evidence = name + " має canonical на сторінку іншого типу: " + target.URL
	default:
		return "", false
	}
	if known {
		evidence += fmt.Sprintf("\nСпільного тексту: %d%%", percent)
	}
	if page.Sitemap {
		evidence += "\nЄ в sitemap, тож у пошуку сторінка потрібна"
	}
	return evidence, true
}

const canonicalPageColumns = `r.target_id,r.safe_url,COALESCE(r.status_code,0),COALESCE(r.title,''),COALESCE(r.h1,''),COALESCE(r.checks->'own'->'signature'->>'minhash',''),
	COALESCE((SELECT array_agg(t) FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(r.structured_data->'types')='array' THEN r.structured_data->'types' ELSE '[]'::JSONB END) t),'{}')`

func scanCanonicalPages(rows pgx.Rows, visit func(canonicalPage), extra func(*canonicalPage) []any) error {
	defer rows.Close()
	for rows.Next() {
		var page canonicalPage
		var types []string
		if err := rows.Scan(append([]any{&page.ID, &page.URL, &page.Status, &page.Title, &page.H1, &page.Sketch, &types}, extra(&page)...)...); err != nil {
			return err
		}
		// Частині адреси тут не віримо: «/products/» буває і в товару, і в списку товарів.
		if typed := detectPageType(typePageInput{URL: page.URL, Status: scanStatusCompleted, HTTP: &page.Status, Schema: &structureddata.Report{Types: types}}, nil); typed.Confidence == "medium" {
			page.Kind = typed.Type
		}
		visit(page)
	}
	return rows.Err()
}

func loadWrongCanonicals(ctx context.Context, q reportQuerier, id string) ([]wrongCanonical, error) {
	rows, err := q.Query(ctx, `SELECT `+canonicalPageColumns+`,`+canonicalTargetSQL+`,COALESCE(n.in_sitemap,FALSE),`+googlebotBlockedSQL+`
		FROM audit_results r LEFT JOIN audit_site_nodes n ON n.run_id=r.run_id AND n.target_id=r.target_id
		WHERE r.run_id=$1 AND `+parsedPagePredicate+issueNotClosed+` AND `+canonicalElsewhereSQL+` AND r.checks->'pagination' IS NULL AND NOT `+issueCanonicalVariant+` ORDER BY r.target_id`, id)
	if err != nil {
		return nil, fmt.Errorf("read canonical targets: %w", err)
	}
	var pages []canonicalPage
	var addresses []string
	if err = scanCanonicalPages(rows, func(page canonicalPage) {
		page.Target = resolveListing(page.URL, page.Target)
		bare := strings.TrimSuffix(page.Target, "/")
		pages, addresses = append(pages, page), append(addresses, bare, bare+"/")
	}, func(page *canonicalPage) []any { return []any{&page.Target, &page.Sitemap, &page.Blocked} }); err != nil {
		return nil, fmt.Errorf("read canonical targets: %w", err)
	}
	if len(pages) == 0 {
		return nil, nil
	}
	if rows, err = q.Query(ctx, `SELECT `+canonicalPageColumns+` FROM audit_results r WHERE r.run_id=$1 AND r.safe_url=ANY($2::TEXT[]) ORDER BY r.target_id`, id, addresses); err != nil {
		return nil, fmt.Errorf("read canonical targets: %w", err)
	}
	targets := map[string]canonicalPage{}
	if err = scanCanonicalPages(rows, func(page canonicalPage) { targets[strings.TrimSuffix(page.URL, "/")] = page }, func(*canonicalPage) []any { return nil }); err != nil {
		return nil, fmt.Errorf("read canonical targets: %w", err)
	}
	var wrong []wrongCanonical
	for _, page := range pages {
		target, found := targets[strings.TrimSuffix(page.Target, "/")]
		if !found {
			continue
		}
		if evidence, bad := judgeCanonical(&page, &target); bad {
			wrong = append(wrong, wrongCanonical{page, evidence})
		}
	}
	return wrong, nil
}

func wrongCanonicalRows(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
	wrong, err := loadWrongCanonicals(ctx, q, id)
	if err != nil {
		return err
	}
	for _, page := range wrong {
		if err = visit(auditIssueRow{TargetID: page.ID, URL: page.URL, HTTP: "200", Evidence: page.Evidence}); err != nil {
			return err
		}
	}
	return nil
}

// wrongCanonicalPages — сторінки, які інші перевірки canonical не повторюють.
func wrongCanonicalPages(ctx context.Context, q reportQuerier, id string) (map[int64]bool, error) {
	wrong, err := loadWrongCanonicals(ctx, q, id)
	pages := map[int64]bool{}
	for _, page := range wrong {
		if !page.Blocked {
			pages[page.ID] = true
		}
	}
	return pages, err
}
