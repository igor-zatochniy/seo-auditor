// Package clientreport складає PDF-звіт для клієнта: оцінка, карта сайту, план правок
// і контакт того, хто робив аудит, на кожній сторінці.
package clientreport

import (
	"image/color"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// Кольори звіту: світла тема SEO Auditor, щоб його можна було надрукувати.
var (
	paperField  = color.NRGBA{0xf5, 0xf4, 0xf1, 0xff}
	paperTint   = color.NRGBA{0xe3, 0xed, 0xf7, 0xff}
	paperLine   = color.NRGBA{0xe2, 0xdf, 0xda, 0xff}
	paperInk    = color.NRGBA{0x1d, 0x1c, 0x1b, 0xff}
	paperSoft   = color.NRGBA{0x42, 0x40, 0x3c, 0xff}
	paperMuted  = color.NRGBA{0x66, 0x63, 0x5d, 0xff}
	paperBlue   = color.NRGBA{0x1f, 0x66, 0xb0, 0xff}
	paperRed    = color.NRGBA{0xb8, 0x3a, 0x2a, 0xff}
	paperAmber  = color.NRGBA{0x8a, 0x5a, 0x00, 0xff}
	paperTile   = color.NRGBA{0xe0, 0xdd, 0xd8, 0xff}
	paperGrey   = color.NRGBA{0xa8, 0xa4, 0x9d, 0xff}
	paperGood   = color.NRGBA{0x6f, 0xa8, 0xdf, 0xff}
	paperBad    = color.NRGBA{0xe0, 0x5f, 0x4d, 0xff}
	paperMedium = color.NRGBA{0xe0, 0xa9, 0x48, 0xff}
)

const (
	paperMargin = 50.0
	paperInner  = paperWidth - 2*paperMargin
	paperTop    = 84.0
	paperBottom = paperHeight - 74
)

// Tone — колір квадрата на карті: найгірша проблема сторінки.
type Tone string

const (
	ToneGood   Tone = "good"
	ToneLow    Tone = "low"
	ToneMedium Tone = "medium"
	ToneHigh   Tone = "high"
)

// Tile — квадрат карти: на невеликому сайті одна сторінка, на великому кілька сусідніх.
type Tile struct {
	Tone Tone
	// Share — частка сторінок квадрата з цією проблемою; нуль означає всі.
	Share float64
}

// Legend — скільки сторінок кожного кольору.
type Legend struct{ High, Medium, Low, Good int }

// Snippet — title або опис так, як його видно в Google: що поміщається і що ні.
type Snippet struct{ URL, Shown, Cut, Note string }

// Fix — одна правка плану.
type Fix struct {
	Act, Why, Fix string
	// Found — що перевірка побачила зараз, Want — що має бути.
	Found, Want string
	// Where — скільки сторінок і яких, Who — чия це робота, Worth — скільки ці сторінки
	// приносять, коли це відомо.
	Where, Who, Worth string
	Points            float64
	Snippet           *Snippet
	// Addresses — приклади, Count — скільки адрес усього.
	Addresses []string
	Count     int
	// Protocol лишає https:// в адресах: коли проблема саме в ньому.
	Protocol bool
}

// Report — дані звіту. Оцінка й карта сайту на першій сторінці, далі план правок.
type Report struct {
	Language Language
	Site     string
	Date     string
	// Author — хто робив аудит, Contact — як із ним зв'язатися; порожні не показуємо.
	Author  string
	Contact string
	// Summary — висновок одним реченням, Note — що лишилося неперевіреним.
	Summary string
	Note    string
	// Score — оцінка зараз, After — після перших Starters правок; nil, якщо оцінити нічого.
	Score, After *float64
	Pages        int
	// Fixes — правки в порядку виконання; перші Starters із них дають майже всі бали.
	Fixes    []Fix
	Starters int
	Reviews  []Fix
	Tiles    []Tile
	Legend   Legend
	// AI — сторінка про AI-пошук; nil, якщо аудит цього не перевіряв.
	AI *AISearch
}

// paper — документ, на якому пишуть згори вниз. Без аркуша page він лише рахує висоту.
type paper struct {
	data  *Report
	fonts *typefaces
	file  *pdfFile
	page  *pdfPage
	y     float64
	err   error
}

func (data Report) PDF() ([]byte, error) {
	fonts, err := loadTypefaces()
	if err != nil {
		return nil, err
	}
	p := &paper{data: &data, fonts: fonts, file: newPDF(fonts)}
	p.cover()
	p.plan()
	p.aiSearch()
	p.ending()
	for i, page := range p.file.pages {
		p.page = page
		p.footer(i+1, len(p.file.pages))
	}
	if p.err != nil {
		return nil, p.err
	}
	return p.file.bytes(p.say("SEO-аудит", "SEO audit")+": "+data.Site+", "+data.Date, data.Language)
}

func (p *paper) light(size float64) textStyle    { return textStyle{p.fonts.light, size} }
func (p *paper) regular(size float64) textStyle  { return textStyle{p.fonts.regular, size} }
func (p *paper) medium(size float64) textStyle   { return textStyle{p.fonts.medium, size} }
func (p *paper) semiBold(size float64) textStyle { return textStyle{p.fonts.semiBold, size} }
func (p *paper) mono(size float64) textStyle     { return textStyle{p.fonts.mono, size} }

// say вибирає мову підписів самого звіту.
func (p *paper) say(ukrainian, english string) string {
	return p.data.Language.pick(ukrainian, english)
}

func (p *paper) clean(text string) string {
	cleaned, _ := clean(p.fonts.regular, text)
	return cleaned
}

func (p *paper) text(style textStyle, x, y float64, text string, ink color.NRGBA) float64 {
	if p.page != nil && text != "" {
		if err := p.file.text(p.page, style, x, y, text, ink); err != nil && p.err == nil {
			p.err = err
		}
	}
	return style.width(text)
}

func (p *paper) right(style textStyle, x, y float64, text string, ink color.NRGBA) float64 {
	width := style.width(text)
	p.text(style, x-width, y, text, ink)
	return width
}

func (p *paper) box(x0, y0, x1, y1, radius float64, ink color.NRGBA) {
	if p.page != nil {
		p.page.box(x0, y0, x1, y1, radius, ink)
	}
}

func (p *paper) link(x0, y0, x1, y1 float64, address string) {
	if p.page != nil && address != "" {
		p.page.link(x0, y0, x1, y1, address)
	}
}

func (p *paper) paragraph(style textStyle, x, width, leading float64, limit int, spans []span) {
	for _, row := range style.wrap(spans, width, limit) {
		p.y += leading
		at := x
		for _, part := range row {
			at += p.text(style, at, p.y-leading*0.28, part.text, part.ink)
		}
	}
}

// height міряє те, що намалює draw, і нічого не малює.
func (p *paper) height(draw func()) float64 {
	page, y := p.page, p.y
	p.page = nil
	draw()
	height := p.y - y
	p.page, p.y = page, y
	return height
}

// block не розриває малюнок між сторінками.
func (p *paper) block(draw func()) {
	if p.y+p.height(draw) > paperBottom {
		p.nextPage()
	}
	draw()
}

func (p *paper) nextPage() {
	p.page = p.file.addPage()
	p.logo(paperMargin, 41, 13)
	style := p.regular(11)
	date := p.right(style, paperWidth-paperMargin, 51.5, p.data.Date, paperMuted)
	name := p.medium(12)
	p.text(name, paperMargin+20, 51.8, name.middle(p.clean(p.data.Site), paperInner-40-date), paperInk)
	p.y = paperTop
}

func (p *paper) logo(x, y, size float64) {
	cell, gap := size*0.46, size*0.08
	for i, ink := range []color.NRGBA{paperGood, paperMedium, paperGood, paperBad} {
		left, top := x+float64(i%2)*(cell+gap), y+float64(i/2)*(cell+gap)
		p.box(left, top, left+cell, top+cell, cell*0.28, ink)
	}
}

func (p *paper) footer(number, total int) {
	y := paperHeight - 38
	p.box(paperMargin, y-18, paperWidth-paperMargin, y-17.4, 0, paperLine)
	x := paperMargin
	if p.data.Author != "" {
		style := p.medium(11)
		x += p.text(style, x, y, style.ending(p.clean(p.data.Author), paperInner*0.5), paperInk) + 14
	}
	if p.data.Contact != "" {
		style := p.regular(11)
		text, ink := style.middle(p.clean(printable(p.data.Contact)), paperWidth-paperMargin-70-x), paperMuted
		address := contactLink(p.data.Contact)
		if address != "" {
			ink = paperBlue
		}
		p.link(x, y-13, x+p.text(style, x, y, text, ink), y+6, address)
	}
	p.right(p.regular(11), paperWidth-paperMargin, y, strconv.Itoa(number)+p.say(" з ", " of ")+strconv.Itoa(total), paperMuted)
}

func paperScore(score int) color.NRGBA {
	switch {
	case score < 60:
		return paperRed
	case score < 90:
		return paperAmber
	}
	return paperBlue
}

func paperTone(tone Tone) color.NRGBA {
	switch tone {
	case ToneHigh:
		return paperBad
	case ToneMedium:
		return paperMedium
	case ToneLow:
		return paperGrey
	}
	return paperGood
}

func (p *paper) cover() {
	p.page = p.file.addPage()
	p.logo(paperMargin, 48, 17)
	p.text(p.medium(13), paperMargin+26, 61.5, p.say("SEO-аудит", "SEO audit"), paperInk)
	p.right(p.regular(12), paperWidth-paperMargin, 61.5, p.data.Date, paperMuted)
	p.y = 88
	name := p.semiBold(30)
	p.y += 34
	p.text(name, paperMargin, p.y, name.middle(p.clean(p.data.Site), paperInner), paperInk)
	p.y += 22
	p.text(p.regular(13), paperMargin, p.y, p.say("Перевірено ", "Checked ")+p.data.Language.Count(p.data.Pages, checked), paperMuted)
	p.score()
	p.y += 14
	p.paragraph(p.medium(16), paperMargin, paperInner, 23, 3, plain(p.data.Summary, paperInk))
	if p.data.Note != "" {
		p.y += 4
		p.paragraph(p.regular(12), paperMargin, paperInner, 17.5, 3, plain(p.data.Note, paperMuted))
	}
	p.siteMap()
	p.first()
	p.method()
}

// method пояснює, звідки взялася оцінка. На першій сторінці завжди є для цього місце.
func (p *paper) method() {
	p.y += 18
	p.paragraph(p.regular(11), paperMargin, paperInner, 16, 4, []span{{p.say("Як рахується оцінка. ", "How the score works. "), paperSoft},
		{p.say("Кожна проблема забирає бали: що вона важливіша й що більше сторінок зачіпає, то більше. Без проблем було б 100. Це оцінка програми SEO Auditor, а не Google.",
			"Every problem takes points away: the more serious it is and the more pages it affects, the more it takes. A site with no problems gets 100. This is a score of the SEO Auditor program, not of Google."), paperMuted}})
}

func (p *paper) score() {
	result := p.data
	base := p.y + 106
	number, ink := "—", paperMuted
	if result.Score != nil {
		now := Whole(*result.Score)
		number, ink = strconv.Itoa(now), paperScore(now)
	}
	x := paperMargin - 5
	x += p.text(p.light(112), x, base, number, ink)
	if result.Score == nil {
		p.y = base + 4
		return
	}
	now, later := Whole(*result.Score), Whole(*result.After)
	if result.Starters > 0 && later > now {
		if p.page != nil {
			top := base - 29
			p.page.line(2, paperMuted, point{x + 18, top}, point{x + 46, top})
			p.page.line(2, paperMuted, point{x + 36, top - 9}, point{x + 46, top}, point{x + 36, top + 9})
		}
		width := p.text(p.light(64), x+60, base-5, strconv.Itoa(later), paperInk)
		p.text(p.regular(13), x+72+width, base-24, p.say("після", "after"), paperMuted)
		p.text(p.regular(13), x+72+width, base-7, p.data.Language.Count(result.Starters, after), paperMuted)
	} else {
		p.text(p.regular(15), x+18, base-24, p.say("зі 100", "out of 100"), paperMuted)
	}
	p.y = base + 4
}

// gap відступає від попереднього блоку; на початку сторінки відступ зайвий.
func (p *paper) gap(size float64) {
	if p.y > paperTop {
		p.y += size
	}
}

func (p *paper) heading(text string) {
	p.y += 26
	p.text(p.semiBold(17), paperMargin, p.y, text, paperInk)
}

// siteMap — та сама карта, що й у чаті: квадрат показує найгіршу проблему сторінки.
func (p *paper) siteMap() {
	result := p.data
	if len(result.Tiles) == 0 {
		return
	}
	p.y += 8
	p.heading(p.say("Карта сайту", "Map of the site"))
	p.y += 14
	cols, cell, gap := 0, 0.0, 0.0
	for size := 22.0; size >= 6; size -= 0.5 {
		gap = math.Max(2, size*0.2)
		cols = int((paperInner + gap) / (size + gap))
		cell = (paperInner - float64(cols-1)*gap) / float64(cols)
		if rows := (len(result.Tiles) + cols - 1) / cols; float64(rows)*(cell+gap)-gap <= 128 {
			break
		}
	}
	for i, tile := range result.Tiles {
		x, y := paperMargin+float64(i%cols)*(cell+gap), p.y+float64(i/cols)*(cell+gap)
		ink := paperTone(tile.Tone)
		if tile.Share > 0 && tile.Share < 1 {
			ink = mix(ink, paperTile, math.Max(0.45, tile.Share))
		}
		p.box(x, y, x+cell, y+cell, cell*0.26, ink)
	}
	p.y += float64((len(result.Tiles)+cols-1)/cols)*(cell+gap) - gap + 21
	x := paperMargin
	style := p.regular(12)
	for _, item := range []struct {
		tone  Tone
		count int
		label string
	}{{ToneHigh, result.Legend.High, p.say("серйозне", "serious")}, {ToneMedium, result.Legend.Medium, p.say("покращити", "to improve")}, {ToneLow, result.Legend.Low, p.say("дрібне", "minor")}, {ToneGood, result.Legend.Good, p.say("добре", "good")}} {
		if item.count == 0 {
			continue
		}
		p.box(x, p.y-8.5, x+9, p.y+0.5, 2.5, paperTone(item.tone))
		x += 14
		x += p.text(style, x, p.y, result.Language.Number(item.count)+" "+item.label, paperSoft) + 16
	}
	square := p.say("Один квадрат — одна сторінка, колір показує її найгіршу проблему.", "One square is one page. Its color shows the worst problem of the page.")
	if result.Pages > len(result.Tiles) {
		square = p.say("Один квадрат — кілька сусідніх сторінок, колір показує найгіршу проблему на них.", "One square is several neighboring pages. Its color shows the worst problem on them.")
	}
	p.y += 4
	p.paragraph(p.regular(11), paperMargin, paperInner, 16, 2, plain(square, paperMuted))
}

// first — перші правки одним списком: керівникові часто досить цієї сторінки.
func (p *paper) first() {
	result := p.data
	starters := result.Fixes[:result.Starters]
	if len(starters) == 0 {
		return
	}
	const row = 25.0
	p.y += 8
	room := int((paperBottom - p.y - 38 - p.height(p.method)) / row)
	if room < 2 {
		return
	}
	p.heading(p.say("З чого почати", "Where to start"))
	p.y += 6
	shown := starters[:min(len(starters), room, 6)]
	for i, fix := range shown {
		p.y += row
		style := p.regular(13)
		gain := p.right(p.medium(13), paperWidth-paperMargin, p.y-7, p.data.Language.Gain(fix.Points), paperBlue)
		p.text(style, paperMargin, p.y-7, strconv.Itoa(i+1)+".", paperMuted)
		p.text(style, paperMargin+22, p.y-7, style.ending(p.clean(fix.Act), paperInner-22-gain-16), paperInk)
		p.box(paperMargin, p.y, paperWidth-paperMargin, p.y+0.6, 0, paperLine)
	}
}

// ending відрізає кінець рядка, який не вміщується.
func (s textStyle) ending(text string, width float64) string {
	if rows := s.wrap(plain(text, paperInk), width, 1); len(rows) > 0 {
		return rows[0].text()
	}
	return ""
}

func (p *paper) plan() {
	result := p.data
	if len(result.Fixes) == 0 && len(result.Reviews) == 0 {
		return
	}
	p.nextPage()
	if result.Starters > 0 {
		p.heading(p.say("План правок", "Fix plan"))
		p.y += 5
		p.paragraph(p.regular(12), paperMargin, paperInner, 17.5, 2, plain(p.say("Спершу те, через що сторінки не бачить Google або відвідувач. Число праворуч показує, скільки балів додасть правка.",
			"First come the problems that hide pages from Google or from visitors. The number on the right shows how many points the fix adds."), paperMuted))
		for i := range result.Fixes[:result.Starters] {
			// Якщо правка трохи не вміщується, показуємо менше прикладів адрес, а не пів порожньої сторінки.
			examples := addressesInPDF
			for examples > 2 && p.y+p.height(func() { p.fix(i+1, &result.Fixes[i], examples) }) > paperBottom {
				examples--
			}
			if p.y+p.height(func() { p.fix(i+1, &result.Fixes[i], examples) }) > paperBottom {
				examples = addressesInPDF
			}
			p.block(func() { p.fix(i+1, &result.Fixes[i], examples) })
		}
	}
	if small := result.Fixes[result.Starters:]; len(small) > 0 {
		p.list(p.say("Дрібниці", "Small things"), p.say("На оцінку майже не впливають. Їх зручно робити заразом.", "They hardly change the score. It is convenient to do them along the way."), small)
	}
	if len(result.Reviews) > 0 {
		p.list(p.say("Перевірте, чи так задумано", "Check that this is intended"), p.say("Це може бути свідоме рішення, тому оцінка його не враховує.", "It may be a deliberate decision, so the score does not count it."), result.Reviews)
	}
}

func (p *paper) fix(number int, fix *Fix, examples int) {
	p.gap(24)
	top := p.y
	gain := p.right(p.medium(16), paperWidth-paperMargin, top+15, p.data.Language.Gain(fix.Points), paperBlue)
	const indent = 30.0
	x, width := paperMargin+indent, paperInner-indent
	p.text(p.semiBold(16), paperMargin, top+15, strconv.Itoa(number), paperMuted)
	p.paragraph(p.semiBold(16), x, width-gain-16, 21, 3, plain(p.clean(fix.Act), paperInk))
	p.y += 14
	where := p.regular(12)
	line := fix.Where
	for _, more := range []string{fix.Who, fix.Worth} {
		if more != "" {
			line += " · " + more
		}
	}
	p.text(where, x, p.y, where.ending(line, width), paperMuted)
	p.y += 9
	body := p.regular(12.5)
	p.paragraph(body, x, width, 18.5, 8, plain(p.clean(fix.Why), paperSoft))
	p.y += 6
	p.paragraph(body, x, width, 18.5, 14, []span{{p.say("Що зробити: ", "What to do: "), paperInk}, {p.clean(fix.Fix), paperSoft}})
	p.y += 10
	p.panel(x, width, func(x, width float64) { p.proof(fix, x, width, examples) })
}

// panel малює поле під доказом: draw каже, скільки місця він зайняв.
func (p *paper) panel(x, width float64, draw func(x, width float64)) {
	const pad = 13.0
	inside := func() { draw(x+pad, width-2*pad) }
	p.box(x, p.y, x+width, p.y+p.height(inside)+2*pad-4, 9, paperField)
	p.y += pad - 4
	inside()
	p.y += pad
}

// addressesInPDF — стільки прикладів адрес досить, щоб зрозуміти проблему; решта в повному файлі.
const addressesInPDF = 5

func (p *paper) proof(fix *Fix, x, width float64, examples int) {
	const label = 66.0
	small, code := p.regular(11.5), p.mono(11)
	if snippet := fix.Snippet; snippet != nil && p.readable(snippet.Shown+snippet.Cut) && snippet.Shown+snippet.Cut != "" {
		p.y += 14
		p.text(small, x, p.y, small.middle(p.clean(crumbs(snippet.URL)), width), paperMuted)
		p.y += 3
		p.paragraph(p.regular(14.5), x, width, 20.5, 6, []span{{p.clean(snippet.Shown), paperInk}, {glue(snippet.Shown, snippet.Cut) + p.clean(snippet.Cut), paperRed}})
		p.y += 2
		p.paragraph(small, x, width, 16.5, 2, plain(snippet.Note, paperMuted))
		p.y += 6
	} else if found := fix.Found; found != "" {
		p.text(small, x, p.y+13.5, p.say("Зараз", "Now"), paperMuted)
		p.paragraph(code, x+label, width-label, 17.5, 4, plain(p.clean(found), paperRed))
		p.y += 3
	}
	p.text(small, x, p.y+13.5, p.say("Має бути", "Should be"), paperMuted)
	p.paragraph(code, x+label, width-label, 17.5, 4, plain(p.clean(fix.Want), paperInk))
	addresses := fix.Addresses
	if len(addresses) == 0 {
		return
	}
	p.y += 6
	p.box(x, p.y, x+width, p.y+0.6, 0, paperLine)
	p.y += 4
	for _, address := range addresses[:min(len(addresses), examples)] {
		p.y += 17
		text := address
		if !fix.Protocol {
			text = readable(address)
		}
		text = code.middle(p.clean(text), width)
		p.link(x, p.y-12, x+p.text(code, x, p.y-3.5, text, paperBlue), p.y+3, address)
	}
	if rest := fix.Count - min(len(addresses), examples); rest > 0 {
		p.y += 17
		p.text(small, x, p.y-3.5, p.say("і ще ", "and ")+p.data.Language.Number(rest)+p.say("", " more"), paperMuted)
	}
}

func (p *paper) readable(text string) bool {
	_, ok := clean(p.fonts.regular, text)
	return ok
}

// readable показує адресу без https:// і з кирилицею замість %D0.
func readable(address string) string {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" {
		return address
	}
	text := parsed.Host + parsed.Path
	if parsed.RawQuery != "" {
		text += "?" + parsed.RawQuery
	}
	return text
}

// list — короткий перелік без доказів.
func (p *paper) list(title, note string, fixes []Fix) {
	row := func(fix *Fix) {
		p.gap(9)
		gain := p.right(p.regular(12.5), paperWidth-paperMargin, p.y+13.5, p.data.Language.Gain(fix.Points), paperMuted)
		p.paragraph(p.regular(12.5), paperMargin, paperInner-gain-16, 18.5, 3, []span{{p.clean(fix.Act), paperInk}, {", " + fix.Where, paperMuted}})
		p.y += 7
		p.box(paperMargin, p.y, paperWidth-paperMargin, p.y+0.6, 0, paperLine)
	}
	// Заголовок не лишається внизу сторінки без першого рядка.
	p.block(func() {
		p.gap(14)
		p.heading(title)
		p.y += 5
		p.paragraph(p.regular(12), paperMargin, paperInner, 17.5, 2, plain(note, paperMuted))
		p.y += 4
		row(&fixes[0])
	})
	for i := range fixes[1:] {
		p.block(func() { row(&fixes[i+1]) })
	}
}

// ending запрошує написати. Заради нього не починаємо порожню сторінку: контакт і так є внизу кожної.
func (p *paper) ending() {
	const pad = 16.0
	if p.data.Contact == "" {
		return
	}
	inside := func() {
		p.paragraph(p.semiBold(16), paperMargin+pad, paperInner-2*pad, 22, 1, plain(p.say("Обговорити правки", "Discuss the fixes"), paperInk))
		p.y += 23
		x := paperMargin + pad
		if p.data.Author != "" {
			x += p.text(p.regular(13), x, p.y-5, p.regular(13).ending(p.clean(p.data.Author), paperInner*0.5)+": ", paperSoft)
		}
		address, ink := contactLink(p.data.Contact), paperInk
		if address != "" {
			ink = paperBlue
		}
		style := p.medium(13)
		p.link(x, p.y-18, x+p.text(style, x, p.y-5, style.middle(p.clean(printable(p.data.Contact)), paperWidth-paperMargin-pad-x), ink), p.y+1, address)
	}
	size := p.height(inside)
	if p.y+24+size+2*pad > paperBottom+10 {
		return
	}
	p.gap(24)
	p.box(paperMargin, p.y, paperWidth-paperMargin, p.y+size+2*pad-3, 12, paperTint)
	p.y += pad - 3
	inside()
	p.y += pad
}

// mix повертає непрозорий колір: share від ink, решта від base.
func mix(ink, base color.NRGBA, share float64) color.NRGBA {
	blend := func(a, b uint8) uint8 { return uint8(float64(a)*share + float64(b)*(1-share) + 0.5) }
	return color.NRGBA{blend(ink.R, base.R), blend(ink.G, base.G), blend(ink.B, base.B), 0xff}
}

// crumbs — адреса так, як її показує Google: сайт › розділ › сторінка.
func crumbs(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return raw
	}
	parts := []string{strings.TrimPrefix(parsed.Host, "www.")}
	for _, part := range strings.Split(parsed.Path, "/") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " › ")
}

func glue(shown, cut string) string {
	if strings.HasSuffix(shown, " ") || strings.HasPrefix(cut, " ") {
		return " "
	}
	return ""
}
