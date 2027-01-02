package clientreport

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image/color"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// Аркуш A4 у пунктах.
const (
	paperWidth  = 595.28
	paperHeight = 841.89
)

// pdfFont — вшитий шрифт. Текст пишемо номерами гліфів, а ToUnicode повертає літери для
// пошуку й копіювання.
type pdfFont struct {
	name string
	data []byte
	face *sfnt.Font
	used map[sfnt.GlyphIndex]rune
}

type pdfLink struct {
	x0, y0, x1, y1 float64
	address        string
}

type pdfPage struct {
	content bytes.Buffer
	links   []pdfLink
}

// pdfFile збирає документ. Координати йдуть від верхнього лівого кута.
type pdfFile struct {
	fonts []*pdfFont
	pages []*pdfPage
}

func newPDF(faces *typefaces) *pdfFile {
	file := &pdfFile{}
	for _, item := range []struct {
		name string
		data []byte
		face *sfnt.Font
	}{
		{"IBMPlexSans-Light", lightTTF, faces.light}, {"IBMPlexSans", regularTTF, faces.regular}, {"IBMPlexSans-Medium", mediumTTF, faces.medium},
		{"IBMPlexSans-SemiBold", semiBoldTTF, faces.semiBold}, {"IBMPlexMono", monoTTF, faces.mono},
	} {
		file.fonts = append(file.fonts, &pdfFont{name: item.name, data: item.data, face: item.face, used: map[sfnt.GlyphIndex]rune{}})
	}
	return file
}

func (f *pdfFile) addPage() *pdfPage {
	page := &pdfPage{}
	f.pages = append(f.pages, page)
	return page
}

func decimal(value float64) string { return strconv.FormatFloat(value, 'f', 2, 64) }

func (p *pdfPage) op(operator string, values ...float64) {
	for _, value := range values {
		p.content.WriteString(decimal(value) + " ")
	}
	p.content.WriteString(operator + "\n")
}

func (p *pdfPage) paint(ink color.NRGBA) {
	p.op("rg", float64(ink.R)/255, float64(ink.G)/255, float64(ink.B)/255)
}

type point struct{ x, y float64 }

// box — прямокутник із заокругленими кутами; чверть кола наближено кубічною кривою.
func (p *pdfPage) box(x0, y0, x1, y1, radius float64, ink color.NRGBA) {
	const curve = 0.5523 // частка радіуса, з якою крива Безьє повторює чверть кола
	radius = min(radius, (x1-x0)/2, (y1-y0)/2)
	k := radius * (1 - curve)
	step := func(operator string, points ...point) {
		values := make([]float64, 0, 6)
		for _, at := range points {
			values = append(values, at.x, paperHeight-at.y)
		}
		p.op(operator, values...)
	}
	p.paint(ink)
	step("m", point{x0 + radius, y0})
	step("l", point{x1 - radius, y0})
	step("c", point{x1 - k, y0}, point{x1, y0 + k}, point{x1, y0 + radius})
	step("l", point{x1, y1 - radius})
	step("c", point{x1, y1 - k}, point{x1 - k, y1}, point{x1 - radius, y1})
	step("l", point{x0 + radius, y1})
	step("c", point{x0 + k, y1}, point{x0, y1 - k}, point{x0, y1 - radius})
	step("l", point{x0, y0 + radius})
	step("c", point{x0, y0 + k}, point{x0 + k, y0}, point{x0 + radius, y0})
	p.op("f")
}

func (p *pdfPage) line(width float64, ink color.NRGBA, points ...point) {
	p.op("RG", float64(ink.R)/255, float64(ink.G)/255, float64(ink.B)/255)
	p.op("w", width)
	p.content.WriteString("1 J 1 j\n")
	for i, at := range points {
		operator := "l"
		if i == 0 {
			operator = "m"
		}
		p.op(operator, at.x, paperHeight-at.y)
	}
	p.op("S")
}

// unitsPerEm — у PDF ширини літер задають у тисячних частках кегля.
const unitsPerEm = 1000

func (f *pdfFont) glyphs(text string, place func(glyph sfnt.GlyphIndex, char rune, kern int)) error {
	var buffer sfnt.Buffer
	var previous sfnt.GlyphIndex
	for i, char := range []rune(text) {
		glyph, err := f.face.GlyphIndex(&buffer, char)
		if err != nil {
			return err
		}
		kern := 0
		if i > 0 {
			if value, err := f.face.Kern(&buffer, previous, glyph, fixed.I(unitsPerEm), font.HintingNone); err == nil {
				kern = value.Round()
			}
		}
		place(glyph, char, kern)
		previous = glyph
	}
	return nil
}

// text ставить рядок базовою лінією на y.
func (f *pdfFile) text(page *pdfPage, style textStyle, x, y float64, text string, ink color.NRGBA) error {
	at := slices.IndexFunc(f.fonts, func(font *pdfFont) bool { return font.face == style.face })
	if at < 0 {
		return fmt.Errorf("font is not embedded")
	}
	page.paint(ink)
	fmt.Fprintf(&page.content, "BT /F%d %s Tf %s %s Td [<", at, decimal(style.size), decimal(x), decimal(paperHeight-y))
	err := f.fonts[at].glyphs(text, func(glyph sfnt.GlyphIndex, char rune, kern int) {
		if kern != 0 {
			fmt.Fprintf(&page.content, "> %d <", -kern)
		}
		fmt.Fprintf(&page.content, "%04X", uint16(glyph))
		f.fonts[at].used[glyph] = char
	})
	page.content.WriteString(">] TJ ET\n")
	return err
}

func (p *pdfPage) link(x0, y0, x1, y1 float64, address string) {
	p.links = append(p.links, pdfLink{x0, y0, x1, y1, address})
}

// pdfString кодує рядок для метаданих: UTF-16 із позначкою порядку байтів.
func pdfString(text string) string {
	var b strings.Builder
	b.WriteString("<FEFF")
	for _, unit := range utf16.Encode([]rune(text)) {
		fmt.Fprintf(&b, "%04X", unit)
	}
	return b.String() + ">"
}

// pdfAddress — адреса посилання лише знаками ASCII.
func pdfAddress(address string) string {
	if parsed, err := url.Parse(address); err == nil {
		address = parsed.String()
	}
	return "(" + strings.NewReplacer(`\`, "%5C", "(", "%28", ")", "%29").Replace(address) + ")"
}

type pdfObjects struct {
	out     bytes.Buffer
	offsets []int
}

// reserve дає номер об'єкта наперед, щоб на нього можна було посилатися.
func (o *pdfObjects) reserve() int {
	o.offsets = append(o.offsets, 0)
	return len(o.offsets)
}

func (o *pdfObjects) write(number int, body string) {
	o.offsets[number-1] = o.out.Len()
	fmt.Fprintf(&o.out, "%d 0 obj\n%s\nendobj\n", number, body)
}

func (o *pdfObjects) stream(number int, extra string, content []byte) error {
	var packed bytes.Buffer
	writer := zlib.NewWriter(&packed)
	if _, err := writer.Write(content); err != nil {
		return fmt.Errorf("compress pdf stream: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("compress pdf stream: %w", err)
	}
	o.offsets[number-1] = o.out.Len()
	fmt.Fprintf(&o.out, "%d 0 obj\n<< /Length %d /Filter /FlateDecode %s>>\nstream\n", number, packed.Len(), extra)
	o.out.Write(packed.Bytes())
	o.out.WriteString("\nendstream\nendobj\n")
	return nil
}

func (f *pdfFont) write(objects *pdfObjects, number int) error {
	descendant, descriptor, file, unicode := objects.reserve(), objects.reserve(), objects.reserve(), objects.reserve()
	glyphs := slices.Sorted(maps.Keys(f.used))
	var buffer sfnt.Buffer
	var widths, letters strings.Builder
	for i, glyph := range glyphs {
		advance, err := f.face.GlyphAdvance(&buffer, glyph, fixed.I(unitsPerEm), font.HintingNone)
		if err != nil {
			return fmt.Errorf("measure pdf font: %w", err)
		}
		fmt.Fprintf(&widths, "%d [%d] ", glyph, advance.Round())
		// Один блок відповідностей вміщує щонайбільше 100 рядків.
		if i%100 == 0 {
			if i > 0 {
				letters.WriteString("endbfchar\n")
			}
			fmt.Fprintf(&letters, "%d beginbfchar\n", min(100, len(glyphs)-i))
		}
		fmt.Fprintf(&letters, "<%04X> <", uint16(glyph))
		for _, unit := range utf16.Encode([]rune{f.used[glyph]}) {
			fmt.Fprintf(&letters, "%04X", unit)
		}
		letters.WriteString(">\n")
	}
	if len(glyphs) > 0 {
		letters.WriteString("endbfchar\n")
	}
	objects.write(number, fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /%s /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R >>", f.name, descendant, unicode))
	objects.write(descendant, fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /%s /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /CIDToGIDMap /Identity /FontDescriptor %d 0 R /DW 600 /W [%s] >>",
		f.name, descriptor, widths.String()))
	objects.write(descriptor, fmt.Sprintf("<< /Type /FontDescriptor /FontName /%s /Flags 4 /FontBBox [-200 -300 1500 1100] /ItalicAngle 0 /Ascent 1025 /Descent -275 /CapHeight 698 /StemV 80 /FontFile2 %d 0 R >>", f.name, file))
	if err := objects.stream(file, fmt.Sprintf("/Length1 %d ", len(f.data)), f.data); err != nil {
		return err
	}
	return objects.stream(unicode, "", []byte("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n"+
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n"+letters.String()+"endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n"))
}

func (f *pdfFile) bytes(title string, language Language) ([]byte, error) {
	objects := &pdfObjects{}
	objects.out.WriteString("%PDF-1.7\n%\xE2\xE3\xCF\xD3\n")
	catalog, tree, info := objects.reserve(), objects.reserve(), objects.reserve()
	var resources strings.Builder
	for i, font := range f.fonts {
		if len(font.used) == 0 {
			continue
		}
		number := objects.reserve()
		fmt.Fprintf(&resources, "/F%d %d 0 R ", i, number)
		if err := font.write(objects, number); err != nil {
			return nil, err
		}
	}
	var kids strings.Builder
	for _, page := range f.pages {
		number, content := objects.reserve(), objects.reserve()
		fmt.Fprintf(&kids, "%d 0 R ", number)
		var links strings.Builder
		for _, link := range page.links {
			fmt.Fprintf(&links, "<< /Type /Annot /Subtype /Link /Border [0 0 0] /Rect [%s %s %s %s] /A << /S /URI /URI %s >> >> ",
				decimal(link.x0), decimal(paperHeight-link.y1), decimal(link.x1), decimal(paperHeight-link.y0), pdfAddress(link.address))
		}
		objects.write(number, fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 %s %s] /Resources << /Font << %s>> >> /Contents %d 0 R /Annots [%s] >>",
			tree, decimal(paperWidth), decimal(paperHeight), resources.String(), content, links.String()))
		if err := objects.stream(content, "", page.content.Bytes()); err != nil {
			return nil, err
		}
	}
	objects.write(catalog, fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R /Lang (%s) /ViewerPreferences << /DisplayDocTitle true >> >>", tree, language.pick("uk-UA", "en")))
	objects.write(tree, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), len(f.pages)))
	objects.write(info, fmt.Sprintf("<< /Title %s /Creator (SEO Auditor) /Producer (SEO Auditor) >>", pdfString(title)))
	start := objects.out.Len()
	fmt.Fprintf(&objects.out, "xref\n0 %d\n0000000000 65535 f \n", len(objects.offsets)+1)
	for _, offset := range objects.offsets {
		fmt.Fprintf(&objects.out, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&objects.out, "trailer\n<< /Size %d /Root %d 0 R /Info %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects.offsets)+1, catalog, info, start)
	return objects.out.Bytes(), nil
}
