package seo

import (
	"bytes"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"

	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
)

const (
	MaxDiscoveredResources = 1000
	maxMarkupTypes         = 32
)

// ChecksVersion зростає, коли розбір HTML збирає нові дані. Старіші результати не
// доводять, що проблеми немає.
const ChecksVersion = 3

// PageChecks — перевірки, для яких не потрібні окремі колонки результату.
type PageChecks struct {
	Version        int              `json:"version,omitempty"`
	ContentType    string           `json:"content_type,omitempty"`
	ContentLength  *int64           `json:"content_length,omitempty"`
	ImagesEmptyAlt int              `json:"images_empty_alt"`
	Microdata      []string         `json:"microdata,omitempty"`
	RDFa           []string         `json:"rdfa,omitempty"`
	Security       *SecurityHeaders `json:"security,omitempty"`
	Own            *OwnContent      `json:"own,omitempty"`
	// NoSnippetWords — слова всередині data-nosnippet, які Google не показує у видачі.
	NoSnippetWords int         `json:"nosnippet_words,omitempty"`
	HeadBreak      *HeadBreak  `json:"head_break,omitempty"`
	Canonicals     *Canonicals `json:"canonicals,omitempty"`
	Pagination     *Pagination `json:"pagination,omitempty"`
	// EmptyAlt і MissingAlt — адреси картинок: логотип без alt на всьому сайті —
	// це одна проблема шаблону, а не сотні сторінок.
	EmptyAlt   []string `json:"empty_alt,omitempty"`
	MissingAlt []string `json:"missing_alt,omitempty"`
}

// SecurityHeaders показує лише наявність заголовків, а не якість їхніх правил.
type SecurityHeaders struct {
	HSTS     bool `json:"hsts"`
	CSP      bool `json:"csp"`
	NoSniff  bool `json:"nosniff"`
	Frame    bool `json:"frame"`
	Referrer bool `json:"referrer"`
}

// OwnContent — текст сторінки без спільного для сайту меню, підвалу та банерів.
type OwnContent struct {
	Words     int                   `json:"words"`
	Signature *duplicates.Signature `json:"signature,omitempty"`
}

// DiscoveredResource — картинка, скрипт, стиль або файл, на який посилається сторінка.
type DiscoveredResource struct {
	URL  string
	Kind string
}

const (
	ResourceImage    = "image"
	ResourceScript   = "script"
	ResourceStyle    = "style"
	ResourceFile     = "file"
	ResourceExternal = "external"
)

func ReadSecurityHeaders(header http.Header) *SecurityHeaders {
	policy := strings.ToLower(strings.Join(header.Values("Content-Security-Policy"), ","))
	return &SecurityHeaders{
		HSTS:     header.Get("Strict-Transport-Security") != "",
		CSP:      policy != "",
		NoSniff:  strings.EqualFold(strings.TrimSpace(header.Get("X-Content-Type-Options")), "nosniff"),
		Frame:    header.Get("X-Frame-Options") != "" || strings.Contains(policy, "frame-ancestors"),
		Referrer: header.Get("Referrer-Policy") != "",
	}
}

// OwnContent рахує власний текст сторінки, коли шаблон сайту вже відомий.
func (d *Data) OwnContent(template duplicates.Template) *OwnContent {
	if d.PageText == nil || template == nil || d.GEO == nil || d.GEO.ContentIncomplete || d.PageText.Overflow {
		return nil
	}
	language := ""
	if d.ContentSignature != nil {
		language = d.ContentSignature.Language
	}
	source := d.GEO.ContentSource
	words, signature := template.OwnText(d.PageText, 1<<contentRegion(source), source, language, true)
	return &OwnContent{Words: words, Signature: signature}
}

type markupTypes map[string]struct{}

// add приймає лише типи schema.org: з повною адресою або всередині її словника.
func (m *markupTypes) add(value []byte, schemaVocab bool) {
	for _, token := range bytes.Fields(value) {
		name := string(token)
		known := schemaVocab
		for _, prefix := range []string{"https://schema.org/", "http://schema.org/", "schema:"} {
			if rest, found := strings.CutPrefix(name, prefix); found {
				name, known = rest, true
				break
			}
		}
		if !known || name == "" || len(name) > 80 || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' && r != '-' }) {
			continue
		}
		if *m == nil {
			*m = markupTypes{}
		}
		if len(*m) < maxMarkupTypes {
			(*m)[name] = struct{}{}
		}
	}
}

func (m markupTypes) sorted() []string {
	if len(m) == 0 {
		return nil
	}
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (p *pageParser) collectChecks(name []byte, a tagAttributes) {
	if a.hasItemType {
		p.microdata.add(a.itemType, false)
	}
	if len(a.vocab) > 0 {
		p.schemaVocab = bytes.Contains(a.vocab, []byte("schema.org"))
	}
	if a.hasTypeof {
		p.rdfa.add(a.typeof, p.schemaVocab)
	}
	switch string(name) {
	case "img":
		switch {
		case !a.hasAlt:
			p.missingAlt = p.addAltImage(p.missingAlt, a)
		case len(bytes.TrimSpace(a.alt)) == 0:
			p.imagesEmptyAlt++
			p.emptyAlt = p.addAltImage(p.emptyAlt, a)
		}
		p.addResource(a.src, ResourceImage)
		// Відкладене завантаження тримає справжню адресу в data-src.
		p.addResource(a.dataSrc, ResourceImage)
	case "script":
		p.addResource(a.src, ResourceScript)
	case "link":
		if a.hasHref && hasTokenFold(a.rel, []byte("stylesheet")) {
			p.addResource(a.href, ResourceStyle)
		}
	}
}

// noSnippetRegion рахує текст, який автор закрив атрибутом data-nosnippet. Google
// враховує його лише на div, span і section.
type noSnippetRegion struct {
	tag   string
	depth int
	words wordCounter
}

func (r *noSnippetRegion) start(name []byte, marked bool) {
	switch {
	case r.depth > 0:
		if string(name) == r.tag {
			r.depth++
		}
	case marked:
		switch string(name) {
		case "div", "span", "section":
			r.tag, r.depth = string(name), 1
			r.words.Write([]byte(" "))
		}
	}
}

func (r *noSnippetRegion) end(name []byte) {
	if r.depth > 0 && string(name) == r.tag {
		r.depth--
	}
}

const (
	maxAltImages     = 150
	maxAltImageRunes = 300
	// Два списки разом мають уміститися в 64 КБ, які має рядок результату.
	maxAltImageBytes = 20 << 10
)

// addAltImage зберігає повторення: лічильник сторінки рахує кожну картинку.
func (p *pageParser) addAltImage(list []string, a tagAttributes) []string {
	source := a.src
	if len(a.dataSrc) > 0 {
		source = a.dataSrc
	}
	resolved := p.resolveHeadURL(string(source))
	if len(list) >= maxAltImages || len(bytes.TrimSpace(source)) == 0 || resolved == nil {
		return list
	}
	address, _, _ := boundedString(resolved.String(), maxAltImageRunes)
	size := len(address)
	for _, item := range list {
		size += len(item) + 4
	}
	if size > maxAltImageBytes {
		return list
	}
	return append(list, address)
}

func (p *pageParser) addResource(raw []byte, kind string) {
	value := strings.TrimSpace(string(raw))
	if !p.collectLinks || value == "" || len(value) > MaxDiscoveredURLBytes || len(p.data.Resources) >= MaxDiscoveredResources || p.documentBaseURL == nil {
		return
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return
	}
	resolved := p.documentBaseURL.ResolveReference(parsed)
	resolved.Scheme = strings.ToLower(resolved.Scheme)
	if resolved.User != nil || resolved.Scheme != "http" && resolved.Scheme != "https" {
		return
	}
	authority, err := crawler.NormalizeAuthority(resolved)
	if err != nil {
		return
	}
	resolved.Host, resolved.Fragment, resolved.RawFragment = authority, "", ""
	crawler.NormalizeEscapes(resolved)
	address := resolved.String()
	if _, seen := p.resourceURLs[address]; seen {
		return
	}
	if p.resourceURLs == nil {
		p.resourceURLs = map[string]struct{}{}
	}
	p.resourceURLs[address] = struct{}{}
	p.data.Resources = append(p.data.Resources, DiscoveredResource{URL: address, Kind: kind})
}

func (p *pageParser) finishChecks() {
	p.geo.pageText.Boundary()
	p.data.PageText = &p.geo.pageText
	p.data.Checks = &PageChecks{Version: ChecksVersion, NoSnippetWords: p.noSnippet.words.Count(),
		HeadBreak: p.head.result(), Canonicals: p.canonicalSet(), Pagination: p.pagination(),
		EmptyAlt: p.emptyAlt, MissingAlt: p.missingAlt,
		ImagesEmptyAlt: p.imagesEmptyAlt, Microdata: p.microdata.sorted(), RDFa: p.rdfa.sorted()}
}
