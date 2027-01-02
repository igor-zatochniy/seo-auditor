package main

import (
	"math"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor/internal/structureddata"
)

func TestKeyPagesAreRecognisedWithoutMarkup(t *testing.T) {
	ok := 200
	kinds := newPageKinds()
	id := int64(0)
	ids := map[string]int64{}
	page := func(path string, products int, listing bool, types ...string) {
		id++
		ids[path] = id
		kinds.add(typePageInput{ID: id, URL: "https://shop.test" + path, Status: scanStatusCompleted, HTTP: &ok,
			Schema: &structureddata.Report{Types: types, Products: &structureddata.ProductEvidence{Count: products}}}, nil, listing)
	}
	page("/", 0, false, "ItemList")
	page("/uk/", 0, false)
	page("/lampy", 0, false)
	page("/lampy?color=red", 0, false, "CollectionPage")
	page("/lampy/page/2", 0, true, "CollectionPage")
	page("/torshery/", 0, false)
	for _, name := range []string{"a", "b", "c"} {
		page("/torshery/"+name, 1, false, "Product", "ItemList")
	}
	page("/catalog/lonely", 0, false)
	page("/dostavka", 0, false)
	page("/services/", 0, false)
	page("/services/audit", 0, false)
	page("/blog/post", 0, false, "Article")
	kinds.settle(map[int64]int{ids["/lampy"]: 20, ids["/dostavka"]: 0})
	for path, want := range map[string]string{
		"/": kindHome, "/uk/": kindHome, "/lampy": kindCategory, "/lampy?color=red": "", "/lampy/page/2": "", "/torshery/": kindCategory,
		"/torshery/a": kindProduct, "/catalog/lonely": "", "/dostavka": "", "/services/audit": kindService, "/blog/post": kindArticle,
	} {
		if got := kinds.kinds[ids[path]]; got != want {
			t.Errorf("%s: %q, очікується %q", path, got, want)
		}
	}
	for path, want := range map[string]bool{"/": true, "": true, "/uk/": true, "/ua": true, "/pt-br/": true, "/tv/": false, "/ok": false, "/blog/": false, "/uk/lampy": false} {
		if homePath(path) != want {
			t.Errorf("головна %q: очікується %v", path, want)
		}
	}
	// Рішення людини сильніше за всі ознаки.
	kinds = newPageKinds()
	kinds.add(typePageInput{ID: 1, URL: "https://shop.test/landing?x=1", Status: scanStatusCompleted, HTTP: &ok, Override: "category"}, nil, false)
	kinds.settle(nil)
	if kinds.kinds[1] != kindCategory {
		t.Fatalf("ручний тип: %q", kinds.kinds[1])
	}
}

func TestClosedCategoryWeighsAsTenProducts(t *testing.T) {
	base, kinds := map[int64]bool{}, map[int64]string{1: kindCategory, 2: kindProduct}
	for id := range int64(91) {
		base[id+1] = true
	}
	category, product := pageShare(map[int64]bool{1: true}, base, kinds), pageShare(map[int64]bool{2: true}, base, kinds)
	if math.Abs(category-.1) > 1e-9 || math.Abs(category/product-keyPageWeight) > 1e-9 {
		t.Fatalf("категорія %v, товар %v", category, product)
	}
	if all := pageShare(base, base, kinds); all != 1 {
		t.Fatalf("проблема на всіх сторінках забирає %v", all)
	}
	// Категорія з помилкою сервера до основних сторінок не належить, але її вага не зникає.
	if got := pageShare(map[int64]bool{99: true}, base, map[int64]string{99: kindCategory}); math.Abs(got-10./101) > 1e-9 {
		t.Fatalf("сторінка поза основними: %v", got)
	}
	if got := countKinds(map[int64]bool{1: true, 2: true, 3: true}, kinds); len(got) != 1 || got[kindCategory] != 1 {
		t.Fatalf("ключові сторінки: %v", got)
	}
}

func TestCanonicalToAnotherPageIsJudgedByContent(t *testing.T) {
	page := func(path, title, kind string) canonicalPage {
		return canonicalPage{ID: int64(len(path)), URL: "https://shop.test" + path, Title: title, H1: title, Kind: kind, Status: 200}
	}
	home, category := page("/", "Магазин", ""), page("/lampy", "Лампи", "")
	for name, tt := range map[string]struct {
		page, target canonicalPage
		want         string
	}{
		"товар на головну":                {page("/nord-30", "Nord 30", kindProduct), home, "Canonical веде на головну: https://shop.test/"},
		"сторінка без розмітки":           {page("/pro-nas", "Про нас", ""), home, "на головну"},
		"товар на категорію":              {page("/nord-30", "Nord 30", kindProduct), category, "Товар має canonical на сторінку іншого типу: https://shop.test/lampy"},
		"стаття на категорію":             {page("/blog/yak", "Як вибрати", kindArticle), category, "Стаття має canonical"},
		"копія головної":                  {page("/index.php", "Магазин", ""), home, ""},
		"варіант того самого товару":      {page("/nord-30-red", "Nord 30 червона", kindProduct), page("/nord-30", "Nord 30", kindProduct), ""},
		"фільтр на категорію":             {page("/lampy/chervoni", "Червоні лампи", ""), category, ""},
		"мовна версія головної":           {page("/en/", "Shop", ""), home, ""},
		"головна не відповідає кодом 200": {page("/nord-30", "Nord 30", kindProduct), canonicalPage{ID: 9, URL: "https://shop.test/", Status: 500}, ""},
	} {
		got, wrong := judgeCanonical(&tt.page, &tt.target)
		if wrong != (tt.want != "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, %v", name, got, wrong)
		}
	}
	listed := page("/nord-30", "Nord 30", kindProduct)
	listed.Sitemap = true
	if got, _ := judgeCanonical(&listed, &home); !strings.Contains(got, "Є в sitemap") {
		t.Errorf("не сказано, що сторінка потрібна: %q", got)
	}
}
