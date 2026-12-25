package structureddata

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const Version = "jsonld-diagnostics-v2"
const MaxIssues = 64

type Issue struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Block    int    `json:"block"`
	Path     string `json:"path"`
	Offset   int64  `json:"offset,omitempty"`
	Message  string `json:"message"`
}

type Report struct {
	Version     string           `json:"version"`
	Complete    bool             `json:"complete"`
	Blocks      int              `json:"blocks"`
	ValidBlocks int              `json:"valid_blocks"`
	Types       []string         `json:"types"`
	Issues      []Issue          `json:"issues"`
	Products    *ProductEvidence `json:"products,omitempty"`
	Articles    *ArticleEvidence `json:"articles,omitempty"`
}

type reference struct {
	id, path string
	block    int
}

// entity — одна сутність: вузли з однаковим @id Google зливає, тому її властивості
// можуть бути розкладені по різних вузлах і блоках.
type entity struct {
	types     []string
	name      string
	block     int
	described bool
	filled    map[string]bool
	reported  bool
}

// missingProperty чекає кінця розбору: властивість може знайтися в іншому вузлі з тим самим @id.
type missingProperty struct {
	id    string
	keys  []string
	issue Issue
}
type Collector struct {
	report    Report
	types     map[string]bool
	ids       map[string]*entity
	refs      []reference
	missing   []missingProperty
	nodes     int
	bytesRead int
	finalized bool
	products  []productOffer
	offerIDs  map[string]productOffer
	articles  ArticleEvidence
}

func NewCollector() *Collector {
	return &Collector{report: Report{Version: Version, Complete: true, Types: []string{}, Issues: []Issue{}}, types: map[string]bool{}, ids: map[string]*entity{}, offerIDs: map[string]productOffer{}}
}

func (c *Collector) Incomplete() { c.report.Complete = false }

func (c *Collector) AddBlock(raw []byte) {
	c.report.Blocks++
	c.bytesRead += len(raw)
	if c.report.Blocks > 64 || len(raw) > 64<<10 || c.bytesRead > 256<<10 {
		c.Incomplete()
		return
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		var syntax *json.SyntaxError
		issue := Issue{Code: "invalid_json", Severity: "error", Block: c.report.Blocks, Path: "$", Message: "Некоректний синтаксис JSON-LD"}
		if errors.As(err, &syntax) {
			issue.Offset = syntax.Offset
		}
		c.add(issue)
		return
	}
	if _, ok := value.(map[string]any); !ok {
		if _, ok = value.([]any); !ok {
			c.add(Issue{Code: "invalid_root", Severity: "error", Block: c.report.Blocks, Path: "$", Message: "Коренем JSON-LD має бути об'єкт або масив"})
			return
		}
	}
	c.report.ValidBlocks++
	c.visit(value, "$", 0)
}

func (c *Collector) add(issue Issue) {
	if len(c.report.Issues) >= MaxIssues {
		c.Incomplete()
		return
	}
	c.report.Issues = append(c.report.Issues, issue)
}

func schemaType(value any) string {
	s, _ := value.(string)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://schema.org/"), "http://schema.org/")
	if len(s) > 80 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return ""
		}
	}
	return s
}

func hasValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}

func (c *Collector) visit(value any, path string, depth int) {
	c.nodes++
	if c.nodes > 2048 || depth > 16 {
		c.Incomplete()
		return
	}
	switch v := value.(type) {
	case map[string]any:
		typ := schemaType(v["@type"])
		types := []string{typ}
		if list, ok := v["@type"].([]any); ok {
			types = nil
			for _, t := range list {
				types = append(types, schemaType(t))
			}
		}
		articleCollected, described := false, !isReference(v)
		for _, t := range types {
			if t != "" {
				if len(c.types) < 64 {
					c.types[t] = true
				} else {
					c.Incomplete()
				}
				c.checkProperties(v, t, path)
				if t == "Product" && described {
					c.collectProduct(v)
				}
				if !articleCollected && described && (t == "Article" || t == "NewsArticle" || t == "BlogPosting") {
					c.collectArticle(v)
					articleCollected = true
				}
				if (t == "Offer" || t == "AggregateOffer" || t == "PriceSpecification" || t == "UnitPriceSpecification") && len(c.offerIDs) < 128 {
					if id, ok := v["@id"].(string); ok && len(id) <= 2048 {
						price := offerPrice(v, 0)
						if old, exists := c.offerIDs[id]; exists {
							price.price = price.price || old.price
							price.availability = price.availability || old.availability
							price.complete = price.complete && old.complete
							price.refs = append(price.refs, old.refs...)
							if len(price.refs) > 128 {
								price.refs = price.refs[:128]
								price.complete = false
							}
						}
						c.offerIDs[id] = price
					}
				}
			}
		}
		if id, ok := v["@id"].(string); ok && len(id) <= 2048 {
			if isReference(v) {
				if len(c.refs) < 128 {
					c.refs = append(c.refs, reference{id, path, c.report.Blocks})
				} else {
					c.Incomplete()
				}
			}
			if len(v) > 1 {
				c.collectEntity(id, types, v, path)
			}
		}
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for i, key := range keys {
			if c.nodes >= 2048 {
				c.Incomplete()
				break
			}
			// Шлях складається лише з назв словника: довільні ключі сторінки в нього не потрапляють.
			childPath := fmt.Sprintf("%s.property[%d]", path, i)
			if propertyName(key) {
				childPath = path + "." + key
			}
			if s, ok := v[key].(string); ok && (strings.Contains(s, "&amp;quot;") || strings.Contains(s, "&amp;lt;") || strings.Contains(s, "&amp;amp;")) {
				c.add(Issue{Code: "possible_overescaping", Severity: "warning", Block: c.report.Blocks, Path: childPath, Message: "Можливе повторне HTML-екранування значення; перевірте вихідну розмітку"})
			}
			c.visit(v[key], childPath, depth+1)
		}
	case []any:
		for i, child := range v {
			if c.nodes >= 2048 {
				c.Incomplete()
				break
			}
			c.visit(child, fmt.Sprintf("%s[%d]", path, i), depth+1)
		}
	}
}

// propertyName пропускає назви властивостей schema.org: латинські літери та, як у gtin13, номер наприкінці.
func propertyName(key string) bool {
	switch key {
	case "@graph", "@type", "@id", "@context":
		return true
	}
	letters := strings.TrimRight(key, "0123456789")
	if letters == "" || len(key) > 40 || len(key)-len(letters) > 2 {
		return false
	}
	for _, r := range letters {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// isReference відрізняє посилання на сутність від її опису: {"@id": "#org"} або {"@type": "Organization", "@id": "#org"}.
func isReference(v map[string]any) bool {
	for key := range v {
		if key != "@id" && key != "@type" && key != "@context" {
			return false
		}
	}
	return hasValue(v["@id"])
}

func (c *Collector) collectEntity(id string, types []string, v map[string]any, path string) {
	known := c.ids[id]
	if known == nil {
		if len(c.ids) >= 128 {
			c.Incomplete()
			return
		}
		known = &entity{block: c.report.Blocks, filled: map[string]bool{}}
		c.ids[id] = known
	}
	name, _ := v["name"].(string)
	if len(name) > 500 {
		name = name[:500]
	}
	// Google об'єднує вузли з однаковим @id, тож це лише привід перевірити дані.
	conflict := ""
	if first, second, different := differentEntities(known.types, types); different {
		conflict = fmt.Sprintf("Один @id у різних сутностей: %s (блок %d) і %s (блок %d)", first, known.block, second, c.report.Blocks)
	} else if typ := differentNames(known, name, types); typ != "" {
		conflict = fmt.Sprintf("Один @id має різні назви: %s, блоки %d і %d", typ, known.block, c.report.Blocks)
	}
	if conflict != "" && !known.reported {
		known.reported = true
		c.add(Issue{Code: "conflicting_id", Severity: "notice", Block: c.report.Blocks, Path: path + ".@id", Message: conflict})
	}
	for _, t := range types {
		if t != "" && len(known.types) < 8 && !slices.Contains(known.types, t) {
			known.types = append(known.types, t)
		}
	}
	if known.name == "" {
		known.name = name
	}
	known.described = known.described || !isReference(v)
	for _, key := range [...]string{"name", "url", "headline", "author", "datePublished", "image", "offers", "review", "aggregateRating"} {
		known.filled[key] = known.filled[key] || hasValue(v[key])
	}
}

// typeFamily зводить типи schema.org до сутності, яку вони описують: FAQPage уточнює WebPage,
// Dentist — Organization. Незнайомий тип не оцінюється.
func typeFamily(t string) string {
	switch t {
	case "WebPage", "AboutPage", "CheckoutPage", "CollectionPage", "ContactPage", "FAQPage", "ItemPage", "MedicalWebPage", "ProfilePage",
		"QAPage", "RealEstateListing", "SearchResultsPage", "ImageGallery", "MediaGallery", "VideoGallery",
		"Article", "NewsArticle", "BlogPosting", "TechArticle", "ScholarlyArticle", "SocialMediaPosting", "DiscussionForumPosting", "Report":
		// mainEntityOfPage статті часто має той самий @id, що й сама стаття.
		return "page"
	case "Organization", "Corporation", "LocalBusiness", "OnlineBusiness", "OnlineStore", "Store", "MedicalOrganization", "MedicalBusiness",
		"MedicalClinic", "Dentist", "Hospital", "Pharmacy", "Restaurant", "Hotel", "LodgingBusiness", "ProfessionalService", "FinancialService",
		"LegalService", "HomeAndConstructionBusiness", "GeneralContractor", "RoofingContractor", "AutomotiveBusiness", "EducationalOrganization",
		"NewsMediaOrganization", "NGO", "GovernmentOrganization", "Brand", "Place":
		return "organization"
	case "Product", "ProductGroup", "ProductModel", "IndividualProduct", "Vehicle", "Car":
		return "product"
	case "Person", "WebSite", "BreadcrumbList", "ImageObject", "VideoObject", "Event", "Offer", "AggregateOffer":
		return t
	}
	return ""
}

// differentEntities знаходить типи, які не можуть описувати одну сутність.
func differentEntities(a, b []string) (first, second string, different bool) {
	for _, x := range a {
		for _, y := range b {
			left, right := typeFamily(x), typeFamily(y)
			if left == "" || right == "" || left == right {
				return "", "", false
			}
			if !different {
				first, second, different = x, y, true
			}
		}
	}
	return first, second, different
}

// differentNames повертає тип сутності з двома назвами. Назва сторінки може відрізнятися від назви статті на ній.
func differentNames(known *entity, name string, types []string) string {
	clean := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	if clean(known.name) == "" || clean(name) == "" || strings.EqualFold(clean(known.name), clean(name)) {
		return ""
	}
	typ := "сутність"
	for _, t := range append(slices.Clone(known.types), types...) {
		if typeFamily(t) == "page" {
			return ""
		}
		if t != "" && typ == "сутність" {
			typ = t
		}
	}
	return typ
}

// topLevel відрізняє головні сутності сторінки від згаданих у властивостях: видавця, виробника, місця роботи.
func topLevel(path string) bool {
	return strings.Count(path, ".") == strings.Count(path, ".@graph")
}

func (c *Collector) checkProperties(v map[string]any, typ, path string) {
	if isReference(v) {
		return
	}
	report := func(issue Issue, keys ...string) {
		for _, key := range keys {
			if hasValue(v[key]) {
				return
			}
		}
		if id, _ := v["@id"].(string); id == "" {
			c.add(issue)
		} else if len(c.missing) < MaxIssues {
			c.missing = append(c.missing, missingProperty{id, keys, issue})
		} else {
			c.Incomplete()
		}
	}
	missing := func(key, severity, message string) {
		report(Issue{Code: "missing_" + key, Severity: severity, Block: c.report.Blocks, Path: path + "." + key, Message: message}, key)
	}
	switch typ {
	case "Product":
		missing("name", "warning", "Для Product snippets потрібна назва товару")
		report(Issue{Code: "product_snippet_properties", Severity: "warning", Block: c.report.Blocks, Path: path, Message: "Для Product snippets потрібне offers, review або aggregateRating; це не перевірка merchant listings"},
			"offers", "review", "aggregateRating")
	case "Article", "NewsArticle", "BlogPosting":
		for _, key := range []string{"headline", "author", "datePublished", "image"} {
			missing(key, "notice", "Для Article рекомендовано властивість "+key)
		}
	case "Organization":
		missing("name", "notice", "Для визначення організації рекомендовано name")
		if topLevel(path) {
			missing("url", "notice", "Для визначення організації рекомендовано url")
		}
	case "BreadcrumbList":
		if items, ok := v["itemListElement"].([]any); !ok || len(items) < 2 {
			c.add(Issue{Code: "breadcrumb_items", Severity: "warning", Block: c.report.Blocks, Path: path + ".itemListElement", Message: "Для breadcrumb rich result потрібні щонайменше два ListItem"})
		}
	case "ListItem":
		if !validPosition(v["position"]) {
			c.add(Issue{Code: "invalid_position", Severity: "warning", Block: c.report.Blocks, Path: path + ".position", Message: "position має бути додатним цілим порядковим номером"})
		}
	}
}

func (c *Collector) Result(pageURL string) *Report {
	if c.finalized {
		result := c.report
		return &result
	}
	if c.report.Complete {
		for _, missing := range c.missing {
			known := c.ids[missing.id]
			if known == nil || !slices.ContainsFunc(missing.keys, func(key string) bool { return known.filled[key] }) {
				c.add(missing.issue)
			}
		}
		base, err := url.Parse(pageURL)
		if err == nil {
			ids := make(map[string]bool, len(c.ids))
			for id, known := range c.ids {
				if !known.described {
					continue
				}
				if u, e := url.Parse(id); e == nil {
					ids[base.ResolveReference(u).String()] = true
				}
			}
			for _, ref := range c.refs {
				u, err := url.Parse(ref.id)
				if err != nil {
					continue
				}
				u = base.ResolveReference(u)
				if u.Fragment != "" && strings.EqualFold(u.Host, base.Host) && u.Path == base.Path && u.RawQuery == base.RawQuery && !ids[u.String()] {
					c.add(Issue{Code: "unresolved_local_id", Severity: "warning", Block: ref.block, Path: ref.path + ".@id", Message: "Посилання @id на сутність цієї сторінки не знайдено у зібраних блоках"})
				}
			}
		}
	}
	c.report.Products = c.productResult(pageURL)
	c.articles.Complete = c.report.Complete && c.report.Blocks == c.report.ValidBlocks
	c.report.Articles = &c.articles
	result := c.report
	for typ := range c.types {
		result.Types = append(result.Types, typ)
	}
	sort.Strings(result.Types)
	c.report = result
	c.finalized = true
	return &result
}

// validPosition приймає і "1": Google читає число, записане рядком, а плагіни
// WordPress виводять позиції саме так.
func validPosition(value any) bool {
	position, ok := value.(float64)
	if text, isText := value.(string); isText {
		number, err := strconv.Atoi(strings.TrimSpace(text))
		position, ok = float64(number), err == nil
	}
	return ok && position >= 1 && position == float64(int64(position))
}
