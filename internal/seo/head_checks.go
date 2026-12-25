package seo

import (
	"bytes"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
)

const (
	maxCanonicals      = 8
	headBreakTextRunes = 40
	htmlSpace          = " \t\n\f\r"
)

// HeadBreak — елемент, який завершив <head> раніше, ніж задумав автор. Усе нижче
// браузер і Google читають уже як <body>.
type HeadBreak struct {
	Element string   `json:"element"`
	Line    int      `json:"line"`
	Lost    []string `json:"lost,omitempty"`
}

// Canonicals зберігаємо лише тоді, коли в <head> їх кілька.
type Canonicals struct {
	Count  int      `json:"count"`
	Differ bool     `json:"differ"`
	URLs   []string `json:"urls"`
}

// Pagination описує сторінку списку з номером від 2.
type Pagination struct {
	Page             int  `json:"page"`
	CanonicalToFirst bool `json:"canonical_to_first,omitempty"`
}

type headState struct {
	line       int
	broken     *HeadBreak
	closed     bool
	svgDepth   int
	canonicals []string
}

// trimBOM прибирає мітку порядку байтів на самому початку документа: браузер її
// не вважає текстом. Посеред документа вона справді завершує <head>.
func trimBOM(text []byte) []byte {
	return bytes.TrimPrefix(text, []byte("\ufeff"))
}

func isHTMLSpace(text []byte) bool {
	return len(bytes.Trim(text, htmlSpace)) == 0
}

func leadingLines(text []byte) int {
	return bytes.Count(text[:len(text)-len(bytes.TrimLeft(text, htmlSpace))], []byte("\n"))
}

func (h *headState) breakAt(element string, linesBefore int) {
	if h.broken == nil && !h.closed {
		h.broken = &HeadBreak{Element: element, Line: h.line + linesBefore + 1}
	}
}

func headTextLabel(text []byte) string {
	value := strings.Trim(string(text), htmlSpace)
	if strings.IndexFunc(value, func(r rune) bool { return unicode.IsGraphic(r) && !unicode.IsSpace(r) }) < 0 {
		if strings.Contains(value, "\ufeff") {
			return "невидимий символ BOM (U+FEFF)"
		}
		return "невидимий символ або нерозривний пробіл"
	}
	runes := []rune(strings.Join(strings.Fields(value), " "))
	if len(runes) > headBreakTextRunes {
		runes = append(runes[:headBreakTextRunes], '…')
	}
	return "текст «" + string(runes) + "»"
}

// lostElement запам'ятовує метадані, які через розрив опинилися поза <head>.
func (p *pageParser) lostElement(name []byte, a tagAttributes) {
	h := &p.head
	switch string(name) {
	case "svg":
		h.svgDepth++
	case "body":
		h.closed = true
	}
	if h.broken == nil || h.closed || p.shadowRootDepth > 0 {
		return
	}
	lost := ""
	switch string(name) {
	case "title":
		if !p.titleSeen && h.svgDepth == 0 {
			lost = "Title"
		}
	case "meta":
		value := bytes.TrimSpace(a.name)
		switch {
		case !a.hasName || !a.hasContent:
		case bytes.EqualFold(value, []byte("description")) && !p.descriptionSeen:
			lost = "Description"
		case bytes.EqualFold(value, []byte("robots")), bytes.EqualFold(value, []byte("googlebot")):
			lost = "Robots"
		}
	case "link":
		switch {
		case !a.hasHref:
		case hasTokenFold(a.rel, []byte("canonical")) && !p.canonicalSeen:
			lost = "Canonical"
		case hasTokenFold(a.rel, []byte("alternate")) && len(a.hreflang) > 0:
			lost = "Hreflang"
		}
	}
	if lost != "" && !slices.Contains(h.broken.Lost, lost) {
		h.broken.Lost = append(h.broken.Lost, lost)
	}
}

func (h *headState) endTag(name []byte) {
	switch string(name) {
	case "head":
		h.closed = true
	case "svg":
		h.svgDepth = max(0, h.svgDepth-1)
	}
}

// result не звинувачує сторінки, де <head> не оформлено взагалі й нічого не втрачено.
func (h *headState) result() *HeadBreak {
	if h.broken == nil || !h.closed && len(h.broken.Lost) == 0 {
		return nil
	}
	return h.broken
}

func (p *pageParser) resolveHeadURL(raw string) *url.URL {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || p.documentBaseURL == nil {
		return nil
	}
	resolved := p.documentBaseURL.ResolveReference(parsed)
	scheme := strings.ToLower(resolved.Scheme)
	if resolved.Host == "" || scheme != "http" && scheme != "https" {
		return nil
	}
	resolved.Scheme, resolved.Host = scheme, normalizedAuthority(resolved)
	resolved.Fragment, resolved.RawFragment = "", ""
	crawler.NormalizeEscapes(resolved)
	if resolved.Path == "" {
		resolved.Path = "/"
	}
	return resolved
}

// canonicalSet порівнює адреси після розв'язання відносних посилань: /page і
// https://site/page — одна адреса, а не конфлікт.
func (p *pageParser) canonicalSet() *Canonicals {
	if len(p.head.canonicals) < 2 {
		return nil
	}
	set := &Canonicals{Count: len(p.head.canonicals)}
	for _, raw := range p.head.canonicals {
		address := raw
		if resolved := p.resolveHeadURL(raw); resolved != nil {
			address = resolved.String()
		}
		if !slices.Contains(set.URLs, address) && len(set.URLs) < maxCanonicals {
			set.URLs = append(set.URLs, address)
		}
	}
	set.Differ = len(set.URLs) > 1
	return set
}

var (
	pageQueryKey   = regexp.MustCompile(`(?i)^(?:(?:current|curr)?_?page|paged|page_?(?:num|number|no)|p|pg|pagen_\d+|pagina|seite|strona|stran|strana)$`)
	pagePathMarker = regexp.MustCompile(`(?i)/(?:filter/)?(?:page|paged|pag|pg|pagina|seite|strona|stran|strana|stranica|stranka|storinka)[/=_-]?(\d{1,5})/?$`)
)

// SplitPagination повертає номер сторінки списку та адресу без нього. Нуль означає,
// що номера в адресі немає.
func SplitPagination(address *url.URL) (int, *url.URL) {
	first := *address
	if match := pagePathMarker.FindStringSubmatchIndex(first.Path); match != nil {
		number, _ := strconv.Atoi(first.Path[match[2]:match[3]])
		first.Path, first.RawPath = first.Path[:match[0]]+"/", ""
		return number, &first
	}
	number := 0
	var kept []string
	for _, part := range strings.Split(first.RawQuery, "&") {
		key, value, _ := strings.Cut(part, "=")
		if parsed, err := strconv.Atoi(value); number == 0 && err == nil && parsed > 0 && parsed < 100000 && pageQueryKey.MatchString(key) {
			number = parsed
			continue
		}
		kept = append(kept, part)
	}
	if number > 0 {
		first.RawQuery = strings.Join(kept, "&")
	}
	return number, &first
}

func sameListing(a, b *url.URL) bool {
	return strings.EqualFold(a.Host, b.Host) && a.Scheme == b.Scheme && strings.TrimSuffix(a.Path, "/") == strings.TrimSuffix(b.Path, "/") && a.RawQuery == b.RawQuery
}

func (p *pageParser) pagination() *Pagination {
	if p.targetURL == nil {
		return nil
	}
	target := *p.targetURL
	crawler.NormalizeEscapes(&target)
	target.Host = normalizedAuthority(&target)
	page, first := SplitPagination(&target)
	if page < 2 {
		return nil
	}
	result := &Pagination{Page: page}
	if canonical := p.resolveHeadURL(p.canonicalSource); p.canonicalSource != "" && canonical != nil {
		number, address := SplitPagination(canonical)
		result.CanonicalToFirst = number < 2 && sameListing(address, first)
	}
	return result
}
