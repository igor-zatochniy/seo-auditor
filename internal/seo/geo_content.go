package seo

import (
	"bytes"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"github.com/igor-zatochniy/seo-auditor/internal/geo"
)

type geoRegion struct {
	signature                    duplicates.Collector
	content, headings, paragraph boundedTextCollector
	paragraphSeen, inParagraph   bool
	hasList, hasTable, hasAuthor bool
	block, headingText           blockText
	blockActive                  bool
	blockHeading, latestHeading  string
	blockCount                   int
	blocks                       []geo.TextBlock
}

// firstArticle — перша на сторінці article верхнього рівня: далі стоять анонси або коментарі.
type geoContentState struct{ excluded, main, article, firstArticle, heading bool }
type geoFrame struct {
	name     string
	previous geoContentState
}

func (g *geoCollector) regionActive(i int) bool {
	return i == 0 || i == 1 && g.state.main || i == 2 && g.state.firstArticle
}

// Три обмежені вибірки дозволяють вибрати main навіть після довгого меню.
// Стек потрібний лише GEO; лічильники звичайного SEO його не використовують.
func (g *geoCollector) startContent(name []byte, attrs tagAttributes) {
	if g.signals.ContentIncomplete {
		return
	}
	tag := string(name)
	if geoClosesParagraph(tag) || tag == "br" {
		g.signatureBoundary()
	} else if softTextBoundary(tag) {
		g.pageText.Boundary()
	}
	// HTML дозволяє пропускати </p>; новий блок завершує попередній абзац.
	if geoClosesParagraph(tag) {
		g.endContent([]byte("p"))
	}
	previous := g.state
	if !geoVoidElement(tag) {
		if len(g.stack) >= 128 || len(name) > 64 {
			g.signals.ContentIncomplete = true
			return
		}
		g.stack = append(g.stack, geoFrame{tag, previous})
	}
	role := strings.ToLower(strings.TrimSpace(string(attrs.role)))
	if tag == "nav" || tag == "aside" || tag == "dialog" || tag == "form" || tag == "footer" ||
		role == "navigation" || role == "complementary" || role == "dialog" || role == "form" || role == "contentinfo" ||
		consentDialog(attrs.id) || attrs.hidden || bytes.EqualFold(bytes.TrimSpace(attrs.ariaHidden), []byte("true")) ||
		(!g.state.article && (tag == "header" || role == "banner")) {
		g.state.excluded = true
	}
	if !g.state.excluded {
		if tag == "main" || role == "main" {
			g.state.main, g.mainSeen = true, true
		}
		if tag == "article" {
			if !g.state.article {
				g.articles++
				g.state.firstArticle = g.articles == 1
			}
			g.state.article = true
		}
		if len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6' {
			g.state.heading = true
			if tag == "h1" && g.state.article {
				g.articleTitle = g.articleTitle || g.state.firstArticle
				g.teaserTitle = g.teaserTitle || !g.state.firstArticle
			}
		}
		for i := range g.regions {
			if !g.regionActive(i) {
				continue
			}
			r := &g.regions[i]
			r.blockStart(tag)
			switch tag {
			case "p":
				if !r.paragraphSeen {
					r.paragraphSeen, r.inParagraph = true, true
				}
			case "ul", "ol":
				r.hasList = true
			case "table":
				r.hasTable = true
			case "a":
				r.hasAuthor = r.hasAuthor || hasTokenFold(attrs.rel, []byte("author"))
			}
			if g.state.heading && !previous.heading {
				r.headings.Write([]byte(" "))
			}
		}
	}
	if geoVoidElement(tag) {
		g.state = previous
	}
}

// consentDialogs — початок id, який мають вікна згоди на cookie популярних сервісів.
var consentDialogs = [][]byte{
	[]byte("cybotcookiebotdialog"), []byte("onetrust-"), []byte("usercentrics"), []byte("didomi-"), []byte("truste-consent"), []byte("qc-cmp2"),
	[]byte("iubenda-cs"), []byte("cookiescript_injected"), []byte("cookiehub"), []byte("axeptio"), []byte("osano-cm"), []byte("klaro"), []byte("tarteaucitron"),
	[]byte("cookie-law-info"), []byte("clisettingspopup"), []byte("cookie-notice"), []byte("cookie-consent"), []byte("cookieconsent"), []byte("cookie-banner"),
	[]byte("cookiebanner"), []byte("cookie-bar"), []byte("cookie-popup"), []byte("cmplz-"), []byte("borlabscookiebox"), []byte("borlabs-cookie"),
	[]byte("moove_gdpr"), []byte("cky-consent"), []byte("gdpr-cookie"), []byte("eu-cookie"), []byte("sliding-popup"),
}

// consentDialog впізнає вікно згоди на cookie. Його текст додає скрипт, і без цього
// винятку сторінка здавалася б залежною від JavaScript.
func consentDialog(id []byte) bool {
	id = bytes.TrimSpace(id)
	return slices.ContainsFunc(consentDialogs, func(mark []byte) bool {
		return len(id) >= len(mark) && bytes.EqualFold(id[:len(mark)], mark)
	})
}

func geoClosesParagraph(tag string) bool {
	switch tag {
	case "p", "div", "main", "article", "section", "nav", "header", "footer", "aside", "form", "dialog", "ul", "ol", "table", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "pre", "hr":
		return true
	}
	return false
}

func geoVoidElement(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

func (g *geoCollector) endContent(name []byte) {
	if g.signals.ContentIncomplete {
		return
	}
	if geoClosesParagraph(string(name)) {
		g.signatureBoundary()
	} else if softTextBoundary(string(name)) {
		g.pageText.Boundary()
	}
	for i := len(g.stack) - 1; i >= 0; i-- {
		if g.stack[i].name != string(name) {
			continue
		}
		for _, frame := range g.stack[i:] {
			if !g.state.excluded {
				for j := range g.regions {
					if g.regionActive(j) {
						g.regions[j].blockEnd(frame.name)
					}
				}
			}
			if frame.name == "p" {
				for j := range g.regions {
					g.regions[j].inParagraph = false
				}
			}
		}
		g.state = g.stack[i].previous
		g.stack = g.stack[:i]
		return
	}
}

// Пункти меню та комірки таблиць порівнюються окремо: інакше одна зміна в
// довгому списку ховала б решту спільного для сайту тексту.
func softTextBoundary(tag string) bool {
	switch tag {
	case "li", "td", "th", "tr", "dt", "dd", "option", "button", "label", "figcaption", "summary", "details":
		return true
	}
	return false
}

func (g *geoCollector) signatureBoundary() {
	g.pageText.Boundary()
	for i := range g.regions {
		if g.regionActive(i) {
			g.regions[i].signature.Boundary()
		}
	}
}

func (g *geoCollector) readSearchHeaders(headers http.Header) {
	for _, raw := range headers.Values("X-Robots-Tag") {
		scope, rules := splitXRobotsTagScope(raw)
		if scope == "" || scope == "googlebot" {
			g.readGoogleDirectives(rules)
		}
	}
}

func (g *geoCollector) readGoogleDirectives(raw string) {
	s := &g.signals.Search
	for _, directive := range splitRobotsDirectives(raw) {
		switch robotsDirectiveName(directive) {
		case "noindex", "none":
			s.GoogleIndexing = geo.Blocked
		case "nosnippet":
			s.GoogleSnippet = geo.Blocked
		case "max-snippet":
			_, value, ok := strings.Cut(directive, ":")
			limit, err := strconv.Atoi(strings.TrimSpace(value))
			if !ok || err != nil || limit < -1 {
				continue
			}
			if s.MaxSnippet == nil || *s.MaxSnippet == -1 || limit >= 0 && limit < *s.MaxSnippet {
				s.MaxSnippet = &limit
			}
			if limit == 0 {
				s.GoogleSnippet = geo.Blocked
			}
		}
	}
}
