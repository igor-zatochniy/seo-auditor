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
	boardHot    = "hot"    // серйозне
	boardBest   = "best"   // разом дають 90% решти балів
	boardSpot   = "spot"   // серйозне, але на окремих сторінках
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

// urgent — Google не покаже категорію, послугу або головну: з цього починають.
func (i *overviewIssue) urgent() bool { return i.Hidden && i.keyPages() > 0 }

func (i *overviewIssue) hot() bool {
	return i.Count >= 10 || i.Pages >= 10 || i.Points >= 2 || i.keyPages() > 0 || i.Hidden && i.Pages >= 3
}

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
	var soft []boardItem
	all := 0.0
	for _, item := range mergeIssues(issues) {
		switch {
		case slices.ContainsFunc(item.IDs, func(id string) bool { return ignored[id] }):
		case item.Review:
			item.Group = boardReview
			reviews = append(reviews, item)
		case !item.serious():
			soft, all = append(soft, item), all+item.Points
		case item.hot():
			groups[boardHot] = append(groups[boardHot], item)
		default:
			groups[boardSpot] = append(groups[boardSpot], item)
		}
	}
	slices.SortStableFunc(groups[boardHot], func(a, b boardItem) int {
		rank := func(item boardItem) int {
			if item.urgent() {
				return 0
			}
			return 1
		}
		return cmp.Compare(rank(a), rank(b))
	})
	gained := 0.0
	for _, item := range soft {
		name := boardSmall
		if gained < all*0.9 && item.Points >= 0.1 {
			name, gained = boardBest, gained+item.Points
		}
		groups[name] = append(groups[name], item)
	}
	for _, name := range []string{boardHot, boardBest, boardSpot, boardSmall} {
		for _, item := range groups[name] {
			item.Group = name
			fixes = append(fixes, item)
		}
		if name == boardSpot {
			starters = len(fixes)
		}
	}
	return fixes, reviews, starters
}

// kindWords: «1 сторінка, категорія» пояснює, чому правка стоїть вище за масові дрібниці.
func (i *overviewIssue) kindWords() string {
	one := i.Pages == 1
	var words []string
	for _, kind := range []struct{ key, one, few, many string }{{kindHome, "головна", "головні", "головних"}, {kindCategory, "категорія", "категорії", "категорій"}, {kindService, "послуга", "послуги", "послуг"}} {
		switch count := i.Kinds[kind.key]; {
		case count == 0:
		case one || count == 1 && kind.key == kindHome:
			words = append(words, kind.one)
		default:
			words = append(words, clientreport.Count(count, kind.one, kind.few, kind.many))
		}
	}
	if len(words) == 0 {
		return ""
	}
	text := strings.Join(words, ", ")
	if last := len(words) - 1; last > 0 {
		text = strings.Join(words[:last], ", ") + " і " + words[last]
	}
	if one {
		return ", " + text
	}
	return ", з них " + text
}

// where — де саме правка: одне місце для всього сайту чи сторінки.
func (i *overviewIssue) where() string {
	pages := clientreport.Count(i.Pages, "сторінка", "сторінки", "сторінок")
	switch {
	case i.Once == "template":
		return pages + ", шаблон"
	case i.Once == "setting":
		return "одна правка"
	case i.Pages > 0:
		return pages + i.kindWords()
	}
	return clientreport.Count(i.Count, "адреса", "адреси", "адрес")
}

var (
	// Для битих адрес найкоротший доказ — сама адреса та її відповідь.
	shownByAddress   = []string{"http_5xx", "http_4xx", "broken_links", "broken_resources", "broken_external", "traffic_loss"}
	shownWithAddress = []string{"sitemap_errors", "redirect_chain"}
)

// proof — доказ одним рядком: що перевірка побачила зараз.
func (i *overviewIssue) proof() string {
	if i.Now != "" {
		return i.Now
	}
	if i.Key == "security_headers" {
		var missing []string
		for _, row := range i.Rows {
			if name, _, found := strings.Cut(strings.TrimPrefix(row.Found, "Немає "), " —"); found {
				missing = append(missing, name)
			}
		}
		return "Немає " + strings.Join(missing, ", ")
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
		return "Закрито для " + strings.Join(bots, ", ")
	}
	row := i.Rows[0]
	first, rest, _ := strings.Cut(row.Found, "\n")
	line := strings.TrimSpace(first)
	switch {
	case slices.Contains(shownByAddress, i.Key) && row.URL != "":
		address := row.URL
		if i.Key != "broken_external" {
			address = addressPath(row.URL)
		}
		return address + " → " + cmp.Or(row.HTTP, "не відповідає")
	case i.Key == "host_variants" && row.URL != "":
		if row.HTTP != "" {
			return row.URL + " → " + row.HTTP
		}
		second, _, _ := strings.Cut(rest, "\n")
		return row.URL + ": " + cmp.Or(strings.TrimSpace(second), "не відповідає")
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
func (i *overviewIssue) snippetNote() string {
	s := i.Snippet
	title, blank, twins := s.Field == "title", s.Shown == "" && s.Cut == "", 0
	if strings.HasSuffix(i.Key, "_duplicate") {
		for _, row := range i.Rows {
			if row.Found == i.Rows[0].Found {
				twins++
			}
		}
	}
	name := "опис"
	if title {
		name = "title"
	}
	note := "Приблизно " + clientreport.Number(s.Width) + " px із " + strconv.Itoa(s.Limit) + "."
	switch {
	case blank && title:
		note = "Заголовок Google підбере сам."
	case blank:
		note = "Опис Google збере сам із тексту сторінки."
	case twins > 1:
		note = "Такий самий " + name + " мають " + clientreport.Count(twins, "сторінка", "сторінки", "сторінок") + "."
	case s.Cut != "":
		note += " Виділене не поміститься."
	}
	return note
}

var workerNames = map[string]string{workerDeveloper: "робить розробник", workerContent: "робить контент-менеджер"}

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

func (i *overviewIssue) clientFix(worth string) clientreport.Fix {
	fix := clientreport.Fix{Act: i.Act, Why: i.Why, Fix: i.Fix, Found: i.proof(), Want: i.Want, Where: i.where(), Who: workerNames[i.Who], Worth: worth, Points: i.Points,
		Addresses: i.addresses(), Count: i.Count, Protocol: i.Key == "host_variants"}
	if s := i.Snippet; s != nil {
		fix.Snippet = &clientreport.Snippet{URL: s.URL, Shown: s.Shown, Cut: s.Cut, Note: i.snippetNote()}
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
func (o *siteOverview) conclusion(fixes []boardItem, starters int, after *float64) string {
	if o.Score == nil {
		return "Оцінити сайт не вдалося: жодна сторінка не відкрита для Google."
	}
	if len(fixes) == 0 {
		return "Серед перевірених сторінок проблем не знайдено."
	}
	now, calm := clientreport.Whole(*o.Score), *o.Score >= 90 && o.Partial == ""
	for _, fix := range fixes {
		calm = calm && fix.Group != boardHot && fix.Points < 3
	}
	word := func(one, many string) string {
		if starters%10 == 1 && starters%100 != 11 {
			return one
		}
		return many
	}
	count := clientreport.Count(starters, "правка", "правки", "правок")
	switch rise := clientreport.Whole(*after) - now; {
	case calm || starters == 0:
		return "Сайт у порядку. Лишилися покращення."
	case fixes[0].urgent():
		return "Google не покаже " + urgentWords(&fixes[0].overviewIssue) + " у пошуку. Почніть із цього: " + count + " " + word("підніме", "піднімуть") + " оцінку з " + strconv.Itoa(now) + " до " + strconv.Itoa(clientreport.Whole(*after)) + "."
	case rise > 0:
		return count + " " + word("підніме", "піднімуть") + " оцінку з " + strconv.Itoa(now) + " до " + strconv.Itoa(clientreport.Whole(*after)) + "."
	}
	return count + " " + word("додасть", "додадуть") + " менше бала."
}

// urgentWords називає сторінку, яка випала з пошуку, у знахідному відмінку.
func urgentWords(issue *overviewIssue) string {
	if issue.Kinds[kindHome] > 0 {
		return "головну сторінку"
	}
	if n := issue.Kinds[kindCategory]; n > 0 {
		if n == 1 && len(issue.Rows) > 0 && issue.Pages == 1 {
			return "категорію " + addressPath(issue.Rows[0].URL)
		}
		return clientreport.Count(n, "категорію", "категорії", "категорій")
	}
	n := issue.Kinds[kindService]
	if n == 1 && len(issue.Rows) > 0 && issue.Pages == 1 {
		return "сторінку послуги " + addressPath(issue.Rows[0].URL)
	}
	return clientreport.Count(n, "сторінку послуги", "сторінки послуг", "сторінок послуг")
}

// reportNote чесно каже, чого аудит не побачив.
func (o *siteOverview) reportNote() string {
	var notes []string
	if o.Partial != "" {
		notes = append(notes, o.Partial+" Оцінка враховує лише перевірені сторінки.")
	}
	if o.NotChecked != nil {
		notes = append(notes, "Не вдалося перевірити "+clientreport.Count(o.NotChecked.Count, "сторінку", "сторінки", "сторінок")+": на оцінку вони не вплинули.")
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
