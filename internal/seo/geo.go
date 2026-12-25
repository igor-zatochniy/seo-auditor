package seo

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"github.com/igor-zatochniy/seo-auditor/internal/geo"
	"github.com/igor-zatochniy/seo-auditor/internal/structureddata"
)

type geoCollector struct {
	diagnostics      *structureddata.Collector
	regions          [3]geoRegion
	pageText         duplicates.PageText
	state            geoContentState
	stack            []geoFrame
	mainSeen         bool
	articles         int
	articleTitle     bool
	teaserTitle      bool
	jsonLD           bool
	jsonText         []byte
	jsonBytes        int
	types            map[string]bool
	signals          geo.Signals
	entityNodes      []schemaEntityNode
	entityIncomplete bool
}

func newGEOCollector() geoCollector {
	g := geoCollector{types: make(map[string]bool), diagnostics: structureddata.NewCollector()}
	for i := range g.regions {
		g.regions[i] = geoRegion{content: newBoundedTextCollector(2000), headings: newBoundedTextCollector(800), paragraph: newBoundedTextCollector(600)}
		g.regions[i].signature = duplicates.NewCollector()
	}
	g.signals.Search = geo.SearchControls{GooglebotRules: geo.Unknown, OAISearchBotRules: geo.Unknown, GoogleIndexing: geo.Allowed, GoogleSnippet: geo.Allowed}
	return g
}

func (p *pageParser) geoStart(name []byte, attrs tagAttributes) {
	g := &p.geo
	if p.shadowRootDepth == 0 && bytes.Equal(name, []byte("meta")) && attrs.hasName && attrs.hasContent &&
		(bytes.EqualFold(bytes.TrimSpace(attrs.name), []byte("robots")) || bytes.EqualFold(bytes.TrimSpace(attrs.name), []byte("googlebot"))) {
		g.readGoogleDirectives(string(attrs.content))
	}
	if attrs.dataNoSnippet && (bytes.Equal(name, []byte("div")) || bytes.Equal(name, []byte("span")) || bytes.Equal(name, []byte("section"))) {
		g.signals.Search.DataNoSnippet = true
	}
	if p.inDocumentHead() && bytes.Equal(name, []byte("meta")) && attrs.hasName &&
		bytes.EqualFold(attrs.name, []byte("author")) && len(bytes.TrimSpace(attrs.content)) > 0 {
		g.signals.HasAuthor = true
	}
	if bytes.Equal(name, []byte("script")) && p.shadowRootDepth == 0 &&
		bytes.EqualFold(bytes.TrimSpace(attrs.typeValue), []byte("application/ld+json")) {
		g.jsonLD = true
		g.jsonText = nil
	}
	if p.documentPhase != documentPhaseBody || p.ignoredTextDepth > 0 {
		return
	}
	g.startContent(name, attrs)
}

func (g *geoCollector) text(text []byte) {
	if g.state.excluded || g.signals.ContentIncomplete {
		return
	}
	regions := uint8(0)
	for i := range g.regions {
		if g.regionActive(i) {
			regions |= 1 << i
		}
	}
	g.pageText.Write(text, regions)
	for i := range g.regions {
		if !g.regionActive(i) {
			continue
		}
		r := &g.regions[i]
		r.signature.Write(text)
		r.content.Write(text)
		r.content.Write([]byte(" "))
		if g.state.heading {
			r.headings.Write(text)
			r.headingText.write(text)
		}
		if r.blockActive {
			r.block.write(text)
		}
		if r.inParagraph {
			r.paragraph.Write(text)
		}
	}
}

func (g *geoCollector) scriptText(text []byte) {
	if !g.jsonLD {
		return
	}
	// Ліміти діють на один блок та сумарно на всі JSON-LD блоки сторінки.
	if len(text) > (64<<10)-len(g.jsonText) || len(text) > (256<<10)-g.jsonBytes {
		g.diagnostics.Incomplete()
		g.signals.SchemaIncomplete = true
		g.jsonLD = false
		g.jsonText = nil
		return
	}
	g.jsonBytes += len(text)
	g.jsonText = append(g.jsonText, text...)
}

func (g *geoCollector) end(name []byte) {
	if string(name) == "script" {
		if g.jsonLD {
			g.parseSchema()
		}
		g.jsonLD = false
		g.jsonText = nil
	}
	g.endContent(name)
}

func (g *geoCollector) parseSchema() {
	g.diagnostics.AddBlock(g.jsonText)
	var value any
	if json.Unmarshal(g.jsonText, &value) != nil {
		g.signals.SchemaIncomplete = true
		return
	}
	nodes := 0
	var visit func(any, int)
	visit = func(v any, depth int) {
		nodes++
		if nodes > 2048 || depth > 16 {
			g.signals.SchemaIncomplete = true
			return
		}
		switch item := v.(type) {
		case map[string]any:
			g.captureEntity(item)
			add := func(v any) {
				s, _ := v.(string)
				s = strings.TrimPrefix(strings.TrimPrefix(s, "https://schema.org/"), "http://schema.org/")
				switch s {
				case "Organization", "Product", "FAQPage", "Article", "Person", "HowTo", "WebPage", "Review", "Service":
					g.types[s] = true
				}
			}
			if types, ok := item["@type"].([]any); ok {
				for _, typ := range types {
					add(typ)
				}
			} else {
				add(item["@type"])
			}
			keys := make([]string, 0, len(item))
			for key := range item {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if nodes >= 2048 {
					g.signals.SchemaIncomplete = true
					break
				}
				visit(item[key], depth+1)
			}
		case []any:
			for _, child := range item {
				if nodes >= 2048 {
					g.signals.SchemaIncomplete = true
					break
				}
				visit(child, depth+1)
			}
		}
	}
	visit(value, 0)
}

func (g *geoCollector) result() *geo.Signals {
	s := g.signals
	s.Version, s.Complete = 3, true
	index := 0
	s.ContentSource = "body"
	if g.mainSeen && g.regions[1].content.RuneCount() > 0 {
		index, s.ContentSource = 1, "main"
	} else if g.articleIsContent() {
		index, s.ContentSource = 2, "article"
	}
	r := &g.regions[index]
	r.finishBlock()
	s.Blocks = &geo.BlockSample{Count: r.blockCount, Complete: !s.ContentIncomplete && r.blockCount <= maxGEOBlocks, Items: r.blocks}
	s.HasList, s.HasTable = r.hasList, r.hasTable
	s.HasAuthor = s.HasAuthor || r.hasAuthor
	var clipped bool
	s.Excerpt, clipped, _ = r.content.Result()
	s.SampleTruncated = clipped
	s.Headings, clipped, _ = r.headings.Result()
	s.SampleTruncated = s.SampleTruncated || clipped
	s.FirstParagraph, _, _ = r.paragraph.Result()
	s.SchemaTypes = make([]string, 0, len(g.types))
	for typ := range g.types {
		s.SchemaTypes = append(s.SchemaTypes, typ)
	}
	sort.Strings(s.SchemaTypes)
	s.Entities = g.entitySample()
	return &s
}

// minArticleWords відрізняє статтю без H1 від картки з анонсом.
const minArticleWords = 100

// articleIsContent перевіряє, що article містить саму сторінку. Теми сайтів
// позначають цим тегом і картки в блоках «Останні новини» чи «Схожі товари».
func (g *geoCollector) articleIsContent() bool {
	article := &g.regions[2]
	if article.content.RuneCount() == 0 {
		return false
	}
	if g.articleTitle {
		return !g.teaserTitle
	}
	words := article.signature.Words()
	return g.articles == 1 && (words >= minArticleWords || words*2 >= g.regions[0].signature.Words())
}

func contentRegion(source string) int {
	switch source {
	case "main":
		return 1
	case "article":
		return 2
	}
	return 0
}

func (g *geoCollector) contentSignature(source, language string) *duplicates.Signature {
	return g.regions[contentRegion(source)].signature.Result(source, language, !g.signals.ContentIncomplete)
}
