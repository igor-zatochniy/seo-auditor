package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/structureddata"
	"github.com/jackc/pgx/v5"
	"golang.org/x/text/language"
)

// Закрита категорія забирає з пошуку цілий розділ, закритий товар — лише себе.
// Тому частка сторінок у балах зважена: ключова сторінка важить як десять звичайних.
const (
	kindHome     = "home"
	kindCategory = "category"
	kindService  = "service"
	kindProduct  = "product"
	kindArticle  = "article"

	keyPageWeight    = 10
	categoryChildren = 3 // стільки сторінок під адресою робить її розділом
	categoryProducts = 5 // стільки товарів у власних посиланнях видає категорію
)

// Проблеми, через які Google не покаже сторінку взагалі.
var hidingIssues = []string{"http_5xx", "request_failed", "robots_unavailable", "googlebot_blocked", "noindex", "canonical_wrong"}

func keyPage(kind string) bool {
	return kind == kindHome || kind == kindCategory || kind == kindService
}

func pageWeight(kind string) float64 {
	if keyPage(kind) {
		return keyPageWeight
	}
	return 1
}

// countKinds рахує ключові сторінки серед зачеплених.
func countKinds(affected map[int64]bool, kinds map[int64]string) map[string]int {
	var result map[string]int
	for id := range affected {
		if kind := kinds[id]; keyPage(kind) {
			if result == nil {
				result = map[string]int{}
			}
			result[kind]++
		}
	}
	return result
}

// pageKinds визначає, що це за сторінки. Спершу вірить людині та JSON-LD, далі дивиться,
// чи лежать під адресою інші сторінки і чи веде вона на товари: багато магазинів не мають
// розмітки категорій, а адреси в них однорівневі.
type pageKinds struct {
	kinds    map[int64]string
	paths    map[int64]string
	children map[string]int
	// open — сторінки, про які ще можна щось дізнатися з посилань; sure — тип назвала людина або JSON-LD.
	open []int64
	sure map[int64]bool
}

func newPageKinds() *pageKinds {
	return &pageKinds{kinds: map[int64]string{}, paths: map[int64]string{}, children: map[string]int{}, sure: map[int64]bool{}}
}

// Так сайти називають мовні версії за країною: /ua/ замість /uk/.
var countryVersions = []string{"ua", "us", "gb", "cz", "dk", "se", "cn", "jp", "kr", "br", "gr", "at", "ch", "kz"}

// homePath — головна сторінка або головна мовної версії. Розділ /tv/ головною не вважаємо.
func homePath(path string) bool {
	path = strings.ToLower(strings.Trim(path, "/"))
	if path == "" {
		return true
	}
	code, _, _ := strings.Cut(path, "-")
	if !languageSegment.MatchString(path) {
		return false
	}
	_, err := language.ParseBase(code)
	return err == nil || slices.Contains(countryVersions, code)
}

func (k *pageKinds) add(in typePageInput, rules []pageTypeRule, listing bool) {
	u, err := url.Parse(in.URL)
	if err != nil || u.Host == "" {
		return
	}
	path := strings.ToLower(u.Host) + "/" + strings.Trim(u.Path, "/")
	typed := detectPageType(in, rules)
	kind := typed.Type
	if typed.Confidence == "unknown" && in.Schema != nil && in.Schema.Products != nil && in.Schema.Products.Count == 1 {
		// Один Product разом зі списком — це товар із блоком «схожі», а не категорія.
		kind, typed.Confidence = kindProduct, "medium"
	}
	sure := typed.Confidence == "manual" || typed.Confidence == "rule"
	if !sure && u.RawQuery == "" {
		k.count(path)
	}
	switch {
	case sure:
	case u.RawQuery != "" || listing:
		// Фільтр, сортування й друга сторінка списку — не сам розділ.
		if kind != kindProduct && kind != kindArticle {
			kind = ""
		}
	case homePath(u.Path):
		kind = kindHome
	case typed.Confidence != "medium":
		k.open = append(k.open, in.ID)
		if kind == kindCategory {
			kind = "" // «catalog» в адресі є і в категорії, і в товарів під нею
		}
	}
	k.kinds[in.ID], k.paths[in.ID], k.sure[in.ID] = kind, path, sure || typed.Confidence == "medium"
}

func (k *pageKinds) count(path string) {
	for at := strings.LastIndexByte(path, '/'); at > 0; at = strings.LastIndexByte(path[:at], '/') {
		k.children[path[:at]]++
	}
}

// settle називає категоріями розділи та сторінки, які ведуть на товари.
func (k *pageKinds) settle(links map[int64]int) {
	for _, id := range k.open {
		if k.children[k.paths[id]] >= categoryChildren || (k.kinds[id] == "" || k.kinds[id] == "unknown") && links[id] >= categoryProducts {
			k.kinds[id] = kindCategory
		}
	}
	for id, kind := range k.kinds {
		if kind == "unknown" || kind == "other" {
			k.kinds[id] = ""
		}
	}
}

func (k *pageKinds) products() []int64 {
	var ids []int64
	for id, kind := range k.kinds {
		if kind == kindProduct {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func loadPageKinds(ctx context.Context, q reportQuerier, id string) (*pageKinds, error) {
	rules := map[string][]pageTypeRule{}
	rows, err := q.Query(ctx, `SELECT origin,rules FROM audit_page_type_settings WHERE run_id=$1`, id)
	if err != nil {
		return nil, fmt.Errorf("read page type rules: %w", err)
	}
	var origin string
	var list []pageTypeRule
	if _, err = pgx.ForEachRow(rows, []any{&origin, &list}, func() error { rules[origin], list = list, nil; return nil }); err != nil {
		return nil, fmt.Errorf("read page type rules: %w", err)
	}
	result := newPageKinds()
	if rows, err = q.Query(ctx, `SELECT r.target_id,r.safe_url,r.scan_status,r.status_code,COALESCE((SELECT array_agg(t) FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(r.structured_data->'types')='array' THEN r.structured_data->'types' ELSE '[]'::JSONB END) t),'{}'),
		COALESCE((r.structured_data->'products'->>'count')::INT,0),COALESCE(o.page_type,'auto'),r.checks->'pagination' IS NOT NULL FROM audit_results r LEFT JOIN audit_page_type_overrides o ON o.run_id=r.run_id AND o.target_id=r.target_id
		WHERE r.run_id=$1 AND r.scan_status NOT IN ('redirect','file') ORDER BY r.target_id`, id); err != nil {
		return nil, fmt.Errorf("read page types: %w", err)
	}
	var in typePageInput
	var types []string
	var products int
	var listing bool
	if _, err = pgx.ForEachRow(rows, []any{&in.ID, &in.URL, &in.Status, &in.HTTP, &types, &products, &in.Override, &listing}, func() error {
		in.Schema = &structureddata.Report{Types: types, Products: &structureddata.ProductEvidence{Count: products}}
		var own []pageTypeRule
		if len(rules) > 0 {
			if origin, err := searchOrigin(in.URL); err == nil {
				own = rules[origin]
			}
		}
		result.add(in, own, listing)
		in, types = typePageInput{}, nil
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read page types: %w", err)
	}
	links, err := result.productLinks(ctx, q, id)
	if err != nil {
		return nil, err
	}
	result.settle(links)
	return result, nil
}

// productLinks рахує товари, на які веде сторінка. Товари, що стоять на більшості сторінок
// («хіти продажів» у підвалі), нічого про сторінку не кажуть.
func (k *pageKinds) productLinks(ctx context.Context, q reportQuerier, id string) (map[int64]int, error) {
	links, products := map[int64]int{}, k.products()
	if len(products) < categoryProducts || len(k.open) == 0 {
		return links, nil
	}
	rows, err := q.Query(ctx, `SELECT e.from_target_id,COUNT(DISTINCT n.target_id) FROM audit_site_edges e JOIN audit_site_nodes n ON n.run_id=e.run_id AND n.url_fingerprint=e.to_fingerprint
		WHERE e.run_id=$1 AND e.is_internal AND e.kind='link' AND e.from_target_id=ANY($2::BIGINT[]) AND n.target_id=ANY($3::BIGINT[]) AND n.internal_inlinks_count*2<$4
		GROUP BY 1 HAVING COUNT(DISTINCT n.target_id)>=$5`, id, k.open, products, len(k.kinds), categoryProducts)
	if err != nil {
		return nil, fmt.Errorf("read links to products: %w", err)
	}
	var page int64
	var count int
	_, err = pgx.ForEachRow(rows, []any{&page, &count}, func() error { links[page] = count; return nil })
	return links, err
}
