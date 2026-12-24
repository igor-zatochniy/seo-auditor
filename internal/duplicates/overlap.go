package duplicates

import (
	"strings"
	"unicode"
)

// Overlap повертає, скільки слів тексту a є також у b, і скільки слів в a всього.
// Порядок блоків не важливий: той самий текст в іншій верстці лишається тим самим.
func Overlap(a, b *PageText) (common, total int) {
	if a == nil || b == nil {
		return 0, 0
	}
	available := map[string]int{}
	eachWord(b, func(word string) { available[word]++ })
	eachWord(a, func(word string) {
		total++
		if available[word] > 0 {
			available[word]--
			common++
		}
	})
	return common, total
}

func eachWord(p *PageText, visit func(string)) {
	for _, block := range p.Blocks {
		for _, word := range strings.FieldsFunc(strings.ToLower(block.Text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
			visit(word)
		}
	}
}

// Similarity повертає відсоток схожості власних текстів. Без підписів відповіді немає.
func Similarity(a, b string) (int, bool) {
	x, okX := decodeSketch(a)
	y, okY := decodeSketch(b)
	if !okX || !okY {
		return 0, false
	}
	return x.similarity(y), true
}

// Own лишає текст сторінки без спільних для сайту меню, підвалу та банерів.
func Own(p *PageText, template Template) *PageText {
	if p == nil || len(template) == 0 {
		return p
	}
	own := &PageText{Overflow: p.Overflow}
	for _, block := range p.Blocks {
		if _, common := template[BlockHash(block.Text)]; !common {
			own.Blocks = append(own.Blocks, block)
		}
	}
	return own
}
