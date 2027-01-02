package clientreport

import (
	_ "embed"
	"fmt"
	"math"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// IBM Plex за ліцензією SIL OFL 1.1 (текст поруч), той самий шрифт, що й у SEO Auditor.
// Файли скорочено до латиниці, кирилиці, цифр і потрібних знаків.
var (
	//go:embed fonts/IBMPlexSans-Light.ttf
	lightTTF []byte
	//go:embed fonts/IBMPlexSans-Regular.ttf
	regularTTF []byte
	//go:embed fonts/IBMPlexSans-Medium.ttf
	mediumTTF []byte
	//go:embed fonts/IBMPlexSans-SemiBold.ttf
	semiBoldTTF []byte
	//go:embed fonts/IBMPlexMono-Regular.ttf
	monoTTF []byte
)

type typefaces struct{ light, regular, medium, semiBold, mono *sfnt.Font }

var loadTypefaces = sync.OnceValues(func() (*typefaces, error) {
	loaded := &typefaces{}
	for _, item := range []struct {
		target **sfnt.Font
		data   []byte
	}{{&loaded.light, lightTTF}, {&loaded.regular, regularTTF}, {&loaded.medium, mediumTTF}, {&loaded.semiBold, semiBoldTTF}, {&loaded.mono, monoTTF}} {
		parsed, err := sfnt.Parse(item.data)
		if err != nil {
			return nil, fmt.Errorf("parse report font: %w", err)
		}
		*item.target = parsed
	}
	return loaded, nil
})

func fixedToFloat(value fixed.Int26_6) float64 { return float64(value) / 64 }

// textStyle описує рядок: шрифт і кегль у пунктах.
type textStyle struct {
	face *sfnt.Font
	size float64
}

// Літери міряємо вчетверо більшими: так ширина рядка не залежить від округлення.
const measureScale = 4

// width — ширина рядка в пунктах.
func (s textStyle) width(text string) float64 {
	ppem := fixed.Int26_6(math.Round(s.size * measureScale * 64))
	var buffer sfnt.Buffer
	var previous sfnt.GlyphIndex
	width := 0.0
	for i, char := range []rune(text) {
		glyph, err := s.face.GlyphIndex(&buffer, char)
		if err != nil {
			return 0
		}
		if i > 0 {
			if kern, err := s.face.Kern(&buffer, previous, glyph, ppem, font.HintingNone); err == nil {
				width += fixedToFloat(kern)
			}
		}
		advance, err := s.face.GlyphAdvance(&buffer, glyph, ppem, font.HintingNone)
		if err != nil {
			return 0
		}
		width += fixedToFloat(advance)
		previous = glyph
	}
	return width / measureScale
}

// clean прибирає знаки, яких немає у шрифті, наприклад емодзі в чужому title. Другий
// результат — чи лишився текст читабельним: сайт може бути написаний іншим письмом.
func clean(face *sfnt.Font, text string) (string, bool) {
	var buffer sfnt.Buffer
	var result strings.Builder
	letters, lost := 0, 0
	for _, char := range text {
		if unicode.IsSpace(char) {
			char = ' '
		}
		letter := unicode.IsLetter(char)
		if letter {
			letters++
		}
		if glyph, err := face.GlyphIndex(&buffer, char); err != nil || glyph == 0 {
			if letter {
				lost++
			}
			// Емодзі часто розділяє слова, тому лишаємо на його місці пробіл.
			if !unicode.IsMark(char) && !unicode.Is(unicode.Variation_Selector, char) {
				result.WriteByte(' ')
			}
			continue
		}
		result.WriteRune(char)
	}
	return strings.Join(strings.Fields(result.String()), " "), lost*10 <= letters
}
