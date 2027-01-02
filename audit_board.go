package main

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor/internal/clientreport"
	"golang.org/x/net/idna"
)

// План для звітів: ті самі групи й порядок, що й на екрані (web/static/plan.js).
// Однаковість перевіряє спільний набір прикладів web/tests/plan-order.json.

const (
	boardHot    = "hot"    // серйозне: сторінку не бачить Google або відвідувач чи втрачено багато балів
	boardSpot   = "spot"   // важливі помилки на окремих сторінках
	boardBest   = "best"   // покращення, які разом дають 90% решти балів
	boardSmall  = "small"  // дрібниці
	boardReview = "review" // може бути свідомим рішенням
)

// boardItem — одна правка: усі рівні однієї перевірки разом.
type boardItem struct {
	overviewIssue
	IDs   []string
	Group string
}

func (i *overviewIssue) keyPages() int {
	total := 0
	for _, count := range i.Kinds {
		total += count
	}
	return total
}

// deadEnds — відвідувач або Google потрапляє на помилку замість сторінки.
var deadEnds = []string{"broken_links", "http_4xx", "traffic_loss"}

// urgent — Google не покаже категорію, послугу або головну: з цього починають.
func (i *overviewIssue) urgent() bool { return i.Hidden && i.keyPages() > 0 }

// blocks — сторінку не бачить Google або відвідувач, хай навіть вона одна.
func (i *overviewIssue) blocks() bool {
	return i.serious() && (i.Hidden || slices.Contains(deadEnds, i.Key) || i.Key == "redirect_chain" && i.Priority == issueCritical)
}

// heavy — серйозна правка масова, дорога, на ключовій сторінці або ховає сторінки від Google.
func (i *overviewIssue) heavy() bool {
	return i.serious() && (i.Count >= 10 || i.Pages >= 10 || i.Points >= 2 || i.keyPages() > 0 || i.Hidden && i.Pages >= 3)
}

func (i *overviewIssue) hot() bool { return i.blocks() || i.heavy() || i.Points >= 2 }

// minor — на Google і покупця не впливає, тому завжди стоїть серед дрібниць.
func (i *overviewIssue) minor() bool { return i.Key == "security_headers" }

func mergeIssues(issues []overviewIssue) []boardItem {
	at := map[string]int{}
	var items []boardItem
	for _, issue := range issues {
		id := issue.Key
		if issue.Review {
			id += "-review"
		}
		next := boardItem{overviewIssue: issue, IDs: []string{issue.ID}}
		next.ID = id
		i, seen := at[id]
		if !seen {
			at[id] = len(items)
			items = append(items, next)
			continue
		}
		first, second := items[i], next
		if priorityRank(next.Priority) < priorityRank(first.Priority) {
			first, second = next, first
		}
		joined := first
		joined.IDs = append(slices.Clone(items[i].IDs), issue.ID)
		joined.Count, joined.Points, joined.Share = first.Count+second.Count, first.Points+second.Points, min(1, first.Share+second.Share)
		joined.Targets = slices.Compact(slices.Sorted(slices.Values(slices.Concat(first.Targets, second.Targets))))
		joined.Pages = first.Pages + second.Pages
		if len(joined.Targets) > 0 {
			joined.Pages = max(len(joined.Targets), first.Pages, second.Pages)
		}
		joined.Rows = slices.Concat(first.Rows, second.Rows)
		joined.Rows = joined.Rows[:min(len(joined.Rows), overviewRows)]
		joined.Once, joined.Site, joined.Hidden = cmp.Or(first.Once, second.Once), first.Site || second.Site, first.Hidden || second.Hidden
		joined.Kinds = map[string]int{}
		for _, kinds := range []map[string]int{first.Kinds, second.Kinds} {
			for kind, count := range kinds {
				joined.Kinds[kind] += count
			}
		}
		items[i] = joined
	}
	slices.SortStableFunc(items, func(a, b boardItem) int { return cmp.Compare(b.Points, a.Points) })
	return items
}

// buildBoard повертає правки в порядку виконання й окремо те, що може бути свідомим.
// Перші starters із них дають майже всі бали. ignored — знахідки, які людина відклала.
func buildBoard(issues []overviewIssue, ignored map[string]bool) (fixes, reviews []boardItem, starters int) {
	groups := map[string][]boardItem{}
	var soft, minor []boardItem
	all, gained := 0.0, 0.0 // бали покращень: усіх і тих, що вже серед перших правок
	for _, item := range mergeIssues(issues) {
		switch {
		case slices.ContainsFunc(item.IDs, func(id string) bool { return ignored[id] }):
		case item.Review:
			item.Group = boardReview
			reviews = append(reviews, item)
		case item.minor():
			minor = append(minor, item)
		case item.hot():
			groups[boardHot] = append(groups[boardHot], item)
			if !item.serious() {
				all, gained = all+item.Points, gained+item.Points
			}
		case item.serious():
			groups[boardSpot] = append(groups[boardSpot], item)
		default:
			soft, all = append(soft, item), all+item.Points
		}
	}
	slices.SortStableFunc(groups[boardHot], func(a, b boardItem) int {
		rank := func(item boardItem) int {
			switch {
			case item.urgent():
				return 0
			case item.blocks():
				return 1
			}
			return 2
		}
		return cmp.Compare(rank(a), rank(b))
	})
	for _, item := range soft {
		name := boardSmall
		if gained < all*0.9 && item.Points >= 0.1 {
			name, gained = boardBest, gained+item.Points
		}
		groups[name] = append(groups[name], item)
	}
	groups[boardSmall] = append(groups[boardSmall], minor...)
	for _, name := range []string{boardHot, boardSpot, boardBest, boardSmall} {
		for _, item := range groups[name] {
			item.Group = name
			fixes = append(fixes, item)
		}
		if name == boardBest {
			starters = len(fixes)
		}
	}
	return fixes, reviews, starters
}

var (
	homeNoun     = clientreport.Noun{One: "головна", Few: "головні", Many: "головних", EnglishOne: "the home page", EnglishMany: "home pages"}
	categoryNoun = clientreport.Noun{One: "категорія", Few: "категорії", Many: "категорій", EnglishOne: "category", EnglishMany: "categories"}
	serviceNoun  = clientreport.Noun{One: "послуга", Few: "послуги", Many: "послуг", EnglishOne: "service", EnglishMany: "services"}
	addressNoun  = clientreport.Noun{One: "адреса", Few: "адреси", Many: "адрес", EnglishOne: "address", EnglishMany: "addresses"}
	fixNoun      = clientreport.Noun{One: "правка", Few: "правки", Many: "правок", EnglishOne: "fix", EnglishMany: "fixes"}
	clickNoun    = clientreport.Noun{One: "клік", Few: "кліки", Many: "кліків", EnglishOne: "click", EnglishMany: "clicks"}

	// Кого Google не покаже: «Google не покаже 2 категорії».
	lostPage     = clientreport.Noun{One: "сторінку", Few: "сторінки", Many: "сторінок", EnglishOne: "page", EnglishMany: "pages"}
	lostCategory = clientreport.Noun{One: "категорію", Few: "категорії", Many: "категорій", EnglishOne: "category", EnglishMany: "categories"}
	lostService  = clientreport.Noun{One: "сторінку послуги", Few: "сторінки послуг", Many: "сторінок послуг", EnglishOne: "service page", EnglishMany: "service pages"}
)

// say вибирає текст мовою звіту.
func say(lang clientreport.Language, ukrainian, english string) string {
	if lang == clientreport.English {
		return english
	}
	return ukrainian
}

// kindWords: «1 сторінка, категорія» пояснює, чому правка стоїть вище за масові дрібниці.
func (i *overviewIssue) kindWords(lang clientreport.Language) string {
	one := i.Pages == 1
	var words []string
	for _, kind := range []struct {
		key  string
		noun clientreport.Noun
	}{{kindHome, homeNoun}, {kindCategory, categoryNoun}, {kindService, serviceNoun}} {
		switch count := i.Kinds[kind.key]; {
		case count == 0:
		case count == 1 && kind.key == kindHome:
			words = append(words, say(lang, kind.noun.One, kind.noun.EnglishOne))
		case one:
			words = append(words, say(lang, kind.noun.One, "a "+kind.noun.EnglishOne))
		default:
			words = append(words, lang.Count(count, kind.noun))
		}
	}
	if len(words) == 0 {
		return ""
	}
	text := strings.Join(words, ", ")
	if last := len(words) - 1; last > 0 {
		text = strings.Join(words[:last], ", ") + say(lang, " і ", " and ") + words[last]
	}
	if one {
		return ", " + text
	}
	return say(lang, ", з них ", ", including ") + text
}

// where — де саме правка: одне місце для всього сайту чи сторінки.
func (i *overviewIssue) where(lang clientreport.Language) string {
	pages := lang.Count(i.Pages, clientreport.Page)
	switch {
	case i.Once == "template":
		return pages + say(lang, ", шаблон", ", one template")
	case i.Once == "setting":
		return say(lang, "одна правка", "one change")
	case i.Pages > 0:
		return pages + i.kindWords(lang)
	}
	return lang.Count(i.Count, addressNoun)
}

var (
	// Для битих адрес найкоротший доказ — сама адреса та її відповідь.
	shownByAddress   = []string{"http_5xx", "http_4xx", "broken_links", "broken_resources", "broken_external", "traffic_loss"}
	shownWithAddress = []string{"sitemap_errors", "redirect_chain"}
)

// proof — доказ одним рядком: що перевірка побачила зараз.
func (i *overviewIssue) proof(lang clientreport.Language) string {
	if i.Now != "" {
		return say(lang, i.Now, englishAdvices[i.Key].Now)
	}
	silent := say(lang, "не відповідає", "no answer")
	if i.Key == "security_headers" {
		var missing []string
		for _, row := range i.Rows {
			if name, _, found := strings.Cut(strings.TrimPrefix(row.Found, "Немає "), " —"); found {
				missing = append(missing, name)
			}
		}
		list := strings.Join(missing, ", ")
		return say(lang, "Немає "+list, "Missing: "+strings.ReplaceAll(list, " або ", " or "))
	}
	if len(i.Rows) == 0 {
		return ""
	}
	if i.Key == "ai_search_blocked" {
		var bots []string
		for _, row := range i.Rows {
			name, _, _ := strings.Cut(row.Found, ":")
			bots = append(bots, name)
		}
		return say(lang, "Закрито для ", "Closed for ") + strings.Join(bots, ", ")
	}
	row := i.Rows[0]
	first, rest, _ := strings.Cut(row.Found, "\n")
	line := strings.TrimSpace(first)
	second, _, _ := strings.Cut(rest, "\n")
	second = strings.TrimSpace(second)
	if lang == clientreport.English {
		line, second = englishEvidence(i.Key, line), englishEvidence(i.Key, second)
	}
	switch {
	case slices.Contains(shownByAddress, i.Key) && row.URL != "":
		address := row.URL
		if i.Key != "broken_external" {
			address = addressPath(row.URL)
		}
		return address + " → " + cmp.Or(row.HTTP, silent)
	case i.Key == "host_variants" && row.URL != "":
		if row.HTTP != "" {
			return row.URL + " → " + row.HTTP
		}
		return row.URL + ": " + cmp.Or(second, silent)
	case slices.Contains(shownWithAddress, i.Key) && row.URL != "" && line != "":
		return addressPath(row.URL) + ": " + lowerFirst(line)
	case line != "":
		return line
	case row.HTTP != "":
		return "HTTP " + row.HTTP
	}
	return ""
}

func lowerFirst(text string) string {
	for i, char := range text {
		if i > 0 {
			return strings.ToLower(text[:i]) + text[i:]
		}
		_ = char
	}
	return strings.ToLower(text)
}

// snippetNote пояснює, що не так із виглядом у Google.
func (i *overviewIssue) snippetNote(lang clientreport.Language) string {
	s := i.Snippet
	title, blank, twins := s.Field == "title", s.Shown == "" && s.Cut == "", 0
	if strings.HasSuffix(i.Key, "_duplicate") {
		for _, row := range i.Rows {
			if row.Found == i.Rows[0].Found {
				twins++
			}
		}
	}
	name := say(lang, "опис", "description")
	if title {
		name = "title"
	}
	note := say(lang, "Приблизно ", "About ") + lang.Number(s.Width) + say(lang, " px із ", " px of ") + strconv.Itoa(s.Limit) + "."
	switch {
	case blank && title:
		note = say(lang, "Заголовок Google підбере сам.", "Google will make up the heading itself.")
	case blank:
		note = say(lang, "Опис Google збере сам із тексту сторінки.", "Google will make up the description from the text of the page.")
	case twins > 1:
		note = say(lang, "Такий самий "+name+" мають ", "The same "+name+": ") + lang.Count(twins, clientreport.Page) + "."
	case s.Cut != "":
		note += say(lang, " Виділене не поміститься.", " The highlighted part will not fit.")
	}
	return note
}

func workerName(who string, lang clientreport.Language) string {
	switch who {
	case workerDeveloper:
		return say(lang, "робить розробник", "for a developer")
	case workerContent:
		return say(lang, "робить контент-менеджер", "for a content manager")
	}
	return ""
}

func (i *overviewIssue) addresses() []string {
	var list []string
	for _, row := range i.Rows {
		if row.URL != "" && !slices.Contains(list, row.URL) {
			list = append(list, row.URL)
		}
	}
	if i.Once == "setting" && len(list) <= 1 {
		return nil
	}
	return list
}

func (i *overviewIssue) clientFix(worth string, lang clientreport.Language) clientreport.Fix {
	fix := clientreport.Fix{Act: i.Act, Why: i.Why, Fix: i.Fix, Found: i.proof(lang), Want: i.Want, Where: i.where(lang), Who: workerName(i.Who, lang), Worth: worth, Points: i.Points,
		Addresses: i.addresses(), Count: i.Count, Protocol: i.Key == "host_variants"}
	if lang == clientreport.English {
		advice, first := englishAdvices[i.Key], ""
		if len(i.Rows) > 0 {
			first = i.Rows[0].URL
		}
		fix.Act, fix.Why, fix.Fix, fix.Want = advice.action(i.Count, first, i.Review), advice.Why, advice.Fix, advice.Want
	}
	if s := i.Snippet; s != nil {
		fix.Snippet = &clientreport.Snippet{URL: s.URL, Shown: s.Shown, Cut: s.Cut, Note: i.snippetNote(lang)}
	}
	return fix
}

// maxReportTiles — більше квадратів на аркуші вже не розрізнити.
const maxReportTiles = 260

var toneRank = map[clientreport.Tone]int{clientreport.ToneGood: 0, clientreport.ToneLow: 1, clientreport.ToneMedium: 2, clientreport.ToneHigh: 3}

// reportTiles — карта сайту: колір квадрата показує найгіршу проблему його сторінок.
func (o *siteOverview) reportTiles(fixes []boardItem) (tiles []clientreport.Tile, legend clientreport.Legend) {
	var pages []int64
	for _, section := range o.Sections {
		for _, page := range section.Pages {
			pages = append(pages, page.ID)
		}
	}
	worst := map[int64]clientreport.Tone{}
	for i := range fixes {
		tone := clientreport.ToneLow
		switch fix := &fixes[i]; {
		case fix.serious():
			tone = clientreport.ToneHigh
		case fix.Priority == issueMedium:
			tone = clientreport.ToneMedium
		}
		targets := fixes[i].Targets
		// Файл із шаблону стоїть на всіх сторінках, хоча їхній перелік обмежено.
		if fixes[i].Site && fixes[i].Once == "template" && fixes[i].Share >= 1 {
			targets = pages
		}
		for _, page := range targets {
			if toneRank[tone] > toneRank[worst[page]] {
				worst[page] = tone
			}
		}
	}
	size := max(1, (len(pages)+maxReportTiles-1)/maxReportTiles)
	counts := map[clientreport.Tone]int{}
	for _, section := range o.Sections {
		for chunk := range slices.Chunk(section.Pages, size) {
			best, same := clientreport.ToneGood, 0
			for _, page := range chunk {
				tone := cmp.Or(worst[page.ID], clientreport.ToneGood)
				counts[tone]++
				if toneRank[tone] > toneRank[best] {
					best, same = tone, 0
				}
				if tone == best {
					same++
				}
			}
			tile := clientreport.Tile{Tone: best}
			if best != clientreport.ToneGood && same < len(chunk) {
				tile.Share = float64(same) / float64(len(chunk))
			}
			tiles = append(tiles, tile)
		}
	}
	return tiles, clientreport.Legend{High: counts[clientreport.ToneHigh], Medium: counts[clientreport.ToneMedium], Low: counts[clientreport.ToneLow], Good: counts[clientreport.ToneGood]}
}

// forecast — оцінка після перших правок: та сама формула, що й у плані на екрані.
func (o *siteOverview) forecast(done []boardItem) *float64 {
	if o.Score == nil {
		return nil
	}
	after := 100.0
	for _, issue := range o.Issues {
		if !slices.ContainsFunc(done, func(fix boardItem) bool { return slices.Contains(fix.IDs, issue.ID) }) {
			after -= issue.Points
		}
	}
	after = math.Max(0, after)
	return &after
}

// conclusion — висновок одним реченням для того, хто програми не бачив.
func (o *siteOverview) conclusion(fixes []boardItem, starters int, after *float64, lang clientreport.Language) string {
	if o.Score == nil {
		return say(lang, "Оцінити сайт не вдалося: жодна сторінка не відкрита для Google.", "The site could not be scored: no page is open for Google.")
	}
	if len(fixes) == 0 {
		return say(lang, "Серед перевірених сторінок проблем не знайдено.", "No problems were found on the checked pages.")
	}
	now, later, calm := clientreport.Whole(*o.Score), clientreport.Whole(*after), *o.Score >= 90 && o.Partial == ""
	for _, fix := range fixes {
		calm = calm && !fix.heavy() && fix.Points < 3
	}
	one := starters%10 == 1 && starters%100 != 11
	word := func(single, several string) string {
		if one {
			return single
		}
		return several
	}
	count := lang.Count(starters, fixNoun)
	rise := count + say(lang, " "+word("підніме", "піднімуть")+" оцінку з "+strconv.Itoa(now)+" до ", " will raise the score from "+strconv.Itoa(now)+" to ") + strconv.Itoa(later) + "."
	switch {
	case calm || starters == 0:
		return say(lang, "Сайт у порядку. Лишилися покращення.", "The site is in good shape. Only improvements are left.")
	case fixes[0].urgent():
		lost := urgentWords(&fixes[0].overviewIssue, lang)
		text := say(lang, "Google не покаже "+lost+" у пошуку. Почніть із цього", "Google will not show "+lost+" in search. Start with this")
		if later > now {
			return text + ": " + rise
		}
		return text + "."
	case later > now:
		return rise
	}
	return count + say(lang, " "+word("додасть", "додадуть")+" менше бала.", " will add less than a point.")
}

// urgentWords називає сторінку, яка випала з пошуку, у знахідному відмінку.
func urgentWords(issue *overviewIssue, lang clientreport.Language) string {
	if issue.Kinds[kindHome] > 0 {
		return say(lang, "головну сторінку", "the home page")
	}
	noun, n := lostCategory, issue.Kinds[kindCategory]
	if n == 0 {
		noun, n = lostService, issue.Kinds[kindService]
	}
	if n == 1 && len(issue.Rows) > 0 && issue.Pages == 1 {
		return say(lang, noun.One, "the "+noun.EnglishOne) + " " + addressPath(issue.Rows[0].URL)
	}
	return lang.Count(n, noun)
}

// reportNote чесно каже, чого аудит не побачив.
func (o *siteOverview) reportNote(lang clientreport.Language) string {
	var notes []string
	if o.Partial != "" {
		notes = append(notes, say(lang, o.Partial+" Оцінка враховує лише перевірені сторінки.", englishPartial(o.Partial)+" The score counts only the checked pages."))
	}
	if o.NotChecked != nil {
		n := lang.Count(o.NotChecked.Count, lostPage)
		notes = append(notes, say(lang, "Не вдалося перевірити "+n+": на оцінку вони не вплинули.", "Could not check "+n+": this did not affect the score."))
	}
	return strings.Join(notes, " ")
}

// displayHost показує кирилічний домен літерами, а не xn--.
func displayHost(label string) string {
	if !strings.Contains(label, "xn--") {
		return label
	}
	end := strings.IndexAny(label, ":/, ")
	if end < 0 {
		end = len(label)
	}
	if host, err := idna.Display.ToUnicode(label[:end]); err == nil {
		return host + label[end:]
	}
	return label
}
