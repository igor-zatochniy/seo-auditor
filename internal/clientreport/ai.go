package clientreport

import "strings"

// Access — чи пускає сайт бота: на всі сторінки, на частину, не пускає або невідомо.
type Access string

const (
	AccessOpen    Access = "open"
	AccessPartly  Access = "partly"
	AccessClosed  Access = "closed"
	AccessUnknown Access = "unknown"
)

// AIBot — бот одного пошуку зі ШІ. Service — де його відповіді бачать люди, Detail — що закрито.
type AIBot struct {
	Service, Token string
	Access         Access
	Detail         string
}

// AIQuery — запит, який перевірили. Без Page на сайті немає сторінки з відповіддю.
type AIQuery struct{ Text, Page string }

// AISearch — чи може сайт потрапити у відповіді ChatGPT, Perplexity, Claude та Google AI.
type AISearch struct {
	Summary string
	Bots    []AIBot
	// Notes — що ще з цього випливає: боти для навчання, правки плану, які стосуються AI-пошуку.
	Notes   []string
	Queries []AIQuery
}

const (
	maxMissingQueries = 14
	maxCoveredQueries = 8
	queryRow          = 22.0
)

func (a Access) tone() Tone {
	switch a {
	case AccessOpen:
		return ToneGood
	case AccessPartly:
		return ToneMedium
	case AccessClosed:
		return ToneHigh
	}
	return ToneLow
}

// aiSearch — розділ про AI-пошук. Таблицю доступу не розриває між сторінками.
func (p *paper) aiSearch() {
	data := p.data.AI
	if data == nil {
		return
	}
	if len(p.file.pages) < 2 {
		p.nextPage() // перша сторінка — лише підсумок
	}
	p.block(func() {
		p.gap(14)
		p.heading(p.say("Чи знайде сайт AI-пошук", "Can AI search find the site"))
		p.y += 5
		p.paragraph(p.regular(13), paperMargin, paperInner, 19, 4, plain(p.clean(data.Summary), paperSoft))
		p.y += 12
		for i := range data.Bots {
			p.aiBot(&data.Bots[i])
		}
		for _, note := range data.Notes {
			p.y += 9
			p.paragraph(p.regular(12), paperMargin, paperInner, 17.5, 4, plain(p.clean(note), paperSoft))
		}
	})
	var missing, covered []AIQuery
	for _, item := range data.Queries {
		if item.Page == "" {
			missing = append(missing, item)
		} else {
			covered = append(covered, item)
		}
	}
	p.queries(p.say("Запити без сторінки", "Queries with no page"),
		p.say("Серед перевірених сторінок немає такої, що відповідає на ці запити. Напишіть для них сторінку або додайте розділ з прямою відповіддю на ту, що підходить за темою.",
			"None of the checked pages answers these queries. Write a page for them, or add a section with a direct answer to a page on the same topic."), missing, maxMissingQueries)
	method := func() {
		p.y += 14
		p.paragraph(p.regular(11), paperMargin, paperInner, 16, 4, plain(p.say(
			"Доступ перевірено за правилами robots.txt, запити — за словами на сторінках. Відкритий доступ не обіцяє, що ChatGPT чи інший сервіс пошлеться на сайт, але без нього цього не станеться.",
			"Access is checked by the rules in robots.txt, and queries by the words on the pages. Open access does not promise that ChatGPT or another service will refer to the site, but without it that will not happen."), paperMuted))
	}
	// Запитів зі сторінкою показуємо стільки, щоб розділ закінчився на цій самій сторінці звіту.
	limit := maxCoveredQueries
	if room := int((paperBottom - p.y - p.height(method) - 62) / queryRow); room >= 2 {
		limit = min(limit, room)
	}
	p.queries(p.say("Запити, на які сторінка є", "Queries that have a page"), "", covered, limit)
	p.block(method)
}

func (p *paper) aiBot(bot *AIBot) {
	const indent = 20.0
	state := map[Access]string{AccessOpen: p.say("відкрито", "open"), AccessPartly: p.say("частково закрито", "partly closed"), AccessClosed: p.say("закрито", "closed"), AccessUnknown: p.say("не перевірено", "not checked")}[bot.Access]
	p.y += 24
	p.box(paperMargin, p.y-15, paperMargin+10, p.y-5, 3, paperTone(bot.Access.tone()))
	ink := paperInk
	if bot.Access == AccessClosed {
		ink = paperRed
	}
	right := p.right(p.medium(13), paperWidth-paperMargin, p.y-6, state, ink)
	x := paperMargin + indent
	name := p.medium(13)
	x += p.text(name, x, p.y-6, name.ending(bot.Service, paperInner-indent-right-130), paperInk) + 10
	p.text(p.mono(11), x, p.y-6, bot.Token, paperMuted)
	if bot.Detail != "" {
		p.y -= 2
		p.paragraph(p.regular(12), paperMargin+indent, paperInner-indent, 17, 3, plain(p.clean(bot.Detail), paperMuted))
	}
	p.y += 4
	p.box(paperMargin, p.y, paperWidth-paperMargin, p.y+0.6, 0, paperLine)
}

func (p *paper) queries(title, note string, items []AIQuery, limit int) {
	if len(items) == 0 {
		return
	}
	style, code := p.regular(13), p.mono(11)
	row := func(item *AIQuery) {
		p.y += queryRow
		width := paperInner
		if item.Page != "" {
			width = paperInner*0.56 - 12
			x := paperMargin + paperInner*0.56
			text := code.middle(p.clean(pagePath(item.Page)), paperInner*0.44)
			p.link(x, p.y-18, x+p.text(code, x, p.y-6, text, paperBlue), p.y-2, item.Page)
		}
		p.text(style, paperMargin, p.y-6, style.ending(p.clean(item.Text), width), paperInk)
		p.box(paperMargin, p.y, paperWidth-paperMargin, p.y+0.6, 0, paperLine)
	}
	p.block(func() {
		p.gap(12)
		p.heading(title + ": " + p.data.Language.Number(len(items)))
		if note != "" {
			p.y += 5
			p.paragraph(p.regular(12), paperMargin, paperInner, 17.5, 3, plain(note, paperMuted))
		}
		p.y += 4
		row(&items[0])
	})
	shown := items[1:min(len(items), limit)]
	for i := range shown {
		p.block(func() { row(&shown[i]) })
	}
	if rest := len(items) - limit; rest > 0 {
		p.block(func() {
			p.y += 20
			p.text(p.regular(12), paperMargin, p.y-4, p.say("і ще ", "and ")+p.data.Language.Number(rest)+p.say("", " more"), paperMuted)
		})
	}
}

// pagePath — адреса без домену: у цьому переліку він один на всіх.
func pagePath(address string) string {
	text := readable(address)
	if at := strings.IndexByte(text, '/'); at > 0 {
		return text[at:]
	}
	return text
}
