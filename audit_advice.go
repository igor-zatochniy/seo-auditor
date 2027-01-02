package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

const (
	workerDeveloper = "dev"
	workerContent   = "content"
)

// issueAdvice пояснює проблему мовою дії: що зробити, навіщо і який результат
// має побачити наступна перевірка.
type issueAdvice struct {
	Act  string
	Why  string
	Want string
	// Now замінює доказ, коли проблема полягає у відсутності чогось.
	Now string
	Who string
	// Counted будує дію за кількістю знайдених адрес або файлів.
	Counted func(rows int, first string) string
	// Template — проблема, яку на багатьох сторінках зазвичай виправляє одна правка в шаблоні.
	Template bool
	// Setting — одне налаштування сервера чи сайту, а не робота з окремими сторінками.
	Setting bool
	// Review — дія для рядків, які схожі на свідоме рішення, а не на помилку.
	Review string
}

// Такі знахідки можуть бути правильним налаштуванням, тому балів вони не
// забирають: програма лише просить перевірити намір.
var issueReviews = map[string][]string{
	"noindex":           {issueMedium, issueLow},
	"googlebot_blocked": {issueLow},
	"robots_blocked":    {issueLow},
	"canonical_other":   {issueLow},
	"images_empty_alt":  {issueLow},
	"soft_404":          {issueMedium},
}

func issueNeedsReview(key, priority string) bool {
	return slices.Contains(issueReviews[key], priority)
}

func ukrainianCount(n int, one, few, many string) string {
	form := many
	switch last, tens := n%10, n%100; {
	case last == 1 && tens != 11:
		form = one
	case last >= 2 && last <= 4 && (tens < 12 || tens > 14):
		form = few
	}
	return fmt.Sprintf("%s %s", groupedNumber(int64(n)), form)
}

func addressPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	path := u.EscapedPath()
	if decoded, err := url.PathUnescape(path); err == nil {
		path = decoded
	}
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return path
}

func fileName(raw string) string {
	path, _, _ := strings.Cut(addressPath(raw), "?")
	if name := path[strings.LastIndexByte(path, '/')+1:]; name != "" {
		path = name
	}
	if runes := []rune(path); len(runes) > 40 {
		path = string(runes[:18]) + "…" + string(runes[len(runes)-20:])
	}
	return path
}

var issueAdvices = map[string]issueAdvice{
	"http_5xx": {Act: "Прибрати помилки сервера", Who: workerDeveloper, Want: "HTTP 200",
		Why: "Сервер не віддає сторінку ні людям, ні Google. Якщо так триватиме, вона випаде з пошуку."},
	"request_failed": {Act: "Повернути сторінки, які не відповідають", Who: workerDeveloper, Want: "HTTP 200",
		Why: "Сторінку не вдалося відкрити. Google у такому разі теж її не прочитає."},
	"robots_unavailable": {Act: "Полагодити robots.txt", Who: workerDeveloper, Want: "robots.txt → 200 або 404", Setting: true,
		Why: "Поки robots.txt відповідає помилкою, Google може призупинити обхід усього сайту."},
	"sitemap_errors": {Act: "Почистити sitemap", Who: workerDeveloper, Want: "лише адреси з кодом 200, відкриті для індексації", Setting: true,
		Why: "У sitemap є адреси, яких Google не проіндексує, і обхід витрачається на них."},
	"googlebot_blocked": {Act: "Відкрити сторінки для Googlebot", Who: workerDeveloper, Want: "Googlebot: доступ дозволено", Setting: true, Review: "Перевірити заборони для Googlebot",
		Why: "Люди сторінку бачать, а Googlebot зайти не може, тому в пошуку її вмісту не буде."},
	"traffic_loss": {Act: "Повернути сторінки, які давали трафік", Who: workerDeveloper, Want: "HTTP 200 або 301 на сторінку про те саме",
		Why: "Ці адреси отримували кліки з Google, а зараз недоступні."},
	"redirect_chain": {Act: "Скоротити ланцюжки редиректів", Who: workerDeveloper, Want: "перша адреса → 301 → кінцева сторінка",
		Why: "Зайвий перехід сповільнює відкриття, а петля чи редирект на помилку не доводить до сторінки взагалі."},
	"broken_links": {Act: "Прибрати посилання на неіснуючі сторінки", Who: workerDeveloper, Want: "посилання на робочу адресу → 200", Template: true,
		Counted: func(rows int, _ string) string {
			return "Прибрати посилання на " + ukrainianCount(rows, "неіснуючу сторінку", "неіснуючі сторінки", "неіснуючих сторінок")
		},
		Why: "Відвідувач натискає посилання й бачить помилку, а бот марно витрачає обхід."},
	"http_4xx": {Act: "Повернути або прибрати сторінки з кодом 4xx", Who: workerDeveloper, Want: "HTTP 200, редирект 301 або свідомий код 410",
		Why: "Адреса відповідає помилкою, тож у пошуку її не буде."},
	"noindex": {Act: "Відкрити сторінки для Google", Who: workerDeveloper, Want: "без noindex", Review: "Перевірити, чи свідомо сторінки закрито від Google",
		Counted: func(rows int, first string) string {
			if rows == 1 {
				return "Відкрити для Google сторінку " + addressPath(first)
			}
			return "Відкрити для Google " + ukrainianCount(rows, "сторінку", "сторінки", "сторінок")
		},
		Why: "Заборона noindex повністю прибирає сторінку з пошуку."},
	"canonical_wrong": {Act: "Повернути canonical на саму сторінку", Who: workerDeveloper, Want: "canonical на саму сторінку", Template: true,
		Counted: func(rows int, first string) string {
			if rows == 1 {
				return "Виправити canonical на сторінці " + addressPath(first)
			}
			return "Виправити canonical на " + ukrainianCount(rows, "сторінці", "сторінках", "сторінках")
		},
		Why: "Сторінка просить Google показувати замість себе зовсім іншу, тому сама з пошуку випадає."},
	"broken_resources": {Act: "Повернути файли сайту", Who: workerDeveloper, Want: "файл → 200", Template: true,
		Counted: func(rows int, first string) string {
			if rows == 1 {
				return "Повернути файл " + fileName(first)
			}
			return "Повернути " + ukrainianCount(rows, "файл", "файли", "файлів") + " сайту"
		},
		Why: "Замість картинки, стилю чи скрипту сторінка отримує помилку."},
	"unknown_url_ok": {Act: "Налаштувати код 404 для неіснуючих адрес", Who: workerDeveloper, Want: "неіснуюча адреса → 404", Setting: true,
		Why: "Сайт відповідає «все гаразд» на будь-яку вигадану адресу, і Google може індексувати порожні сторінки."},
	"host_variants": {Act: "Залишити одну адресу сайту", Who: workerDeveloper, Want: "усі версії → 301 на основну", Setting: true,
		Why: "Той самий сайт відкривається за кількома адресами, і Google доводиться вибирати головну."},
	"canonical_multiple": {Act: "Залишити один canonical", Who: workerDeveloper, Want: `один <link rel="canonical">`, Template: true,
		Why: "Коли canonical кілька, Google може не врахувати жодного."},
	"head_broken": {Act: "Прибрати зайвий елемент із <head>", Who: workerDeveloper, Want: "у <head> лише дозволені теги", Template: true,
		Why: "Після нього Google читає решту <head> як тіло сторінки й може пропустити canonical, hreflang чи robots."},
	"pagination_canonical": {Act: "Вказати canonical пагінації на саму сторінку", Who: workerDeveloper, Want: "/page/2 → canonical /page/2", Template: true,
		Why: "Google не враховує другу й наступні сторінки, тому товари з них важче знайти."},
	"title_missing": {Act: "Написати title", Who: workerContent, Want: "<title>суть сторінки, до 580 px</title>", Now: "<title> порожній або його немає",
		Counted: func(rows int, first string) string {
			if rows == 1 {
				return "Написати title сторінки " + addressPath(first)
			}
			return "Написати title для " + ukrainianCount(rows, "сторінки", "сторінок", "сторінок")
		},
		Why: "Без title Google сам підбирає заголовок для видачі."},
	"canonical_broken": {Act: "Виправити адресу в canonical", Who: workerDeveloper, Want: "canonical → 200",
		Why: "Canonical просить індексувати адресу, яка не відкривається."},
	"canonical_conflict": {Act: "Узгодити canonical у HTML і заголовку", Who: workerDeveloper, Want: "одна адреса в обох місцях", Template: true,
		Why: "Дві різні вказівки суперечать одна одній, і Google може знехтувати обома."},
	"googlebot_size": {Act: "Зменшити HTML до 2 MiB", Who: workerDeveloper, Want: "HTML до 2 MiB",
		Why: "Усе, що далі за цією межею, Google може не прочитати."},
	"mobile_differs": {Act: "Вирівняти мобільну версію з комп'ютерною", Who: workerDeveloper, Want: "той самий вміст на телефоні й комп'ютері", Template: true,
		Why: "Google індексує мобільну версію. Чого немає в ній, того немає і в пошуку."},
	"javascript_indexing": {Act: "Віддавати robots і canonical без JavaScript", Who: workerDeveloper, Want: "однакові robots і canonical до й після JavaScript", Template: true,
		Why: "Скрипт змінює вказівки для Google вже після завантаження, тому Google може врахувати не ті."},
	"main_content_js": {Act: "Віддавати основний текст одразу в HTML", Who: workerDeveloper, Want: "основний текст є у відповіді сервера", Template: true,
		Why: "Без JavaScript сторінка майже порожня, а багато ботів, зокрема ШІ-пошуку, його не виконують."},
	"hreflang": {Act: "Виправити hreflang", Who: workerDeveloper, Want: "мовні версії посилаються на себе й одна на одну", Template: true,
		Why: "Через помилки Google може показати відвідувачу не ту мовну версію."},
	"near_duplicates": {Act: "Розрізнити майже однакові сторінки", Who: workerContent, Want: "власний текст або canonical на головну версію",
		Why: "Сторінки змагаються між собою, і Google зазвичай показує лише одну з них."},
	"snippet_blocked": {Act: "Дозволити Google показувати опис", Who: workerDeveloper, Want: "без nosnippet і max-snippet:0", Template: true,
		Why: "У видачі опис буде порожнім, а сторінка не потрапить у відповіді ШІ від Google."},
	"ai_search_blocked": {Act: "Відкрити сайт для пошукових ШІ-ботів", Who: workerDeveloper, Want: "OAI-SearchBot, PerplexityBot: доступ дозволено", Setting: true,
		Why: "ChatGPT, Perplexity та інші не зможуть послатися на сторінки, куди їх не пускають."},
	"thin_content": {Act: "Доповнити сторінки текстом", Who: workerContent, Want: fmt.Sprintf("від %d власних слів", thinContentWords),
		Why: "На сторінці замало власного тексту, щоб відповісти на запит."},
	"slow_response": {Act: "Прискорити відповідь сервера", Who: workerDeveloper, Want: "перший байт до 1 с", Setting: true,
		Why: "Сторінка довго чекає на сервер, ще до картинок і скриптів."},
	"broken_external": {Act: "Замінити неробочі посилання на інші сайти", Who: workerContent, Want: "робоча адреса → 200", Template: true,
		Counted: func(rows int, _ string) string {
			return "Замінити " + ukrainianCount(rows, "неробочу адресу іншого сайту", "неробочі адреси інших сайтів", "неробочих адрес інших сайтів")
		},
		Why: "Відвідувач переходить за посиланням і бачить помилку."},
	"title_duplicate": {Act: "Зробити title різними", Who: workerContent, Want: "свій title на кожній сторінці",
		Why: "Кілька сторінок мають однакову назву, і Google складніше вибрати, яку показати."},
	"description_missing": {Act: "Написати meta description", Who: workerContent, Want: "суть сторінки й причина перейти, до 920 px", Now: `<meta name="description"> порожній або його немає`,
		Why: "Google сам збирає опис із тексту сторінки, і він не завжди переконує перейти."},
	"h1_missing": {Act: "Додати H1", Who: workerContent, Want: "один видимий H1 із темою сторінки", Now: "<h1> немає",
		Why: "Немає головного заголовка, який одразу пояснює, про що сторінка."},
	"soft_404": {Act: "Перевірити сторінки, схожі на помилку", Who: workerDeveloper, Want: "код 404 або 410, якщо вмісту немає",
		Why: "Сторінка виглядає як «не знайдено», але відповідає кодом 200."},
	"redirect_links": {Act: "Оновити посилання, які ведуть через редирект", Who: workerDeveloper, Want: "посилання одразу на кінцеву адресу", Template: true,
		Why: "Кожен клік по них робить зайвий перехід."},
	"robots_blocked": {Act: "Перевірити заборони в robots.txt", Who: workerDeveloper, Want: "закрито лише службові адреси", Setting: true,
		Why: "Google не може прочитати ці сторінки, хоча їхні адреси без опису все одно можуть з'явитися в пошуку."},
	"orphan": {Act: "Додати посилання на сторінки із sitemap", Who: workerContent, Want: "посилання з розділу або меню", Now: "внутрішніх посилань не знайдено",
		Why: "На ці сторінки не веде жодне знайдене посилання, тому їх важко знайти і людям, і ботам."},
	"viewport_missing": {Act: "Додати viewport у шаблон", Who: workerDeveloper, Want: `<meta name="viewport" content="width=device-width, initial-scale=1">`, Now: `<meta name="viewport"> немає`, Template: true,
		Why: "На телефоні сторінка показується дрібною, як на комп'ютері."},
	"images_alt": {Act: "Описати картинки в alt", Who: workerContent, Want: `alt="що на картинці"`, Template: true,
		Why: "Без alt картинку не розуміють ні пошук зображень, ні програми для незрячих."},
	"jsonld": {Act: "Виправити розмітку JSON-LD", Who: workerDeveloper, Want: "розмітка без застережень", Template: true,
		Why: "Через неповну розмітку сторінка може не отримати розширений вигляд у видачі."},
	"title_short": {Act: "Доповнити короткі title", Who: workerContent, Want: "назва, важлива ознака, місто або бренд, до 580 px",
		Why: "У видачі лишається вільне місце, де могли б бути ознака товару, місто чи бренд."},
	"images_empty_alt": {Act: "Перевірити порожні alt", Who: workerContent, Want: "опис для змістових картинок", Template: true,
		Why: "Порожній alt доречний лише для декору, а тут можуть бути змістові картинки."},
	"security_headers": {Act: "Додати заголовки безпеки", Who: workerDeveloper, Want: "HSTS, CSP, nosniff, Referrer-Policy", Setting: true,
		Why: "Вони захищають відвідувачів від підміни вмісту. На позиції напряму не впливають."},
	"description_duplicate": {Act: "Зробити meta description різними", Who: workerContent, Want: "свій опис на важливих сторінках",
		Why: "Однаковий опис не пояснює, чим сторінки відрізняються."},
	"h1_multiple": {Act: "Залишити один H1", Who: workerContent, Want: "один H1, решта — H2–H6", Template: true,
		Why: "Кілька головних заголовків розмивають тему сторінки."},
	"title_wide": {Act: "Скоротити title", Who: workerContent, Want: "до 580 px, головне на початку",
		Why: "Кінець заголовка, ймовірно, не поміститься у видачі."},
	"description_wide": {Act: "Скоротити meta description", Who: workerContent, Want: "до 920 px, головне на початку",
		Why: "Кінець опису, ймовірно, не поміститься у видачі."},
	"canonical_missing": {Act: "Додати canonical", Who: workerDeveloper, Want: `<link rel="canonical" href="адреса цієї сторінки">`, Now: `<link rel="canonical"> немає`, Template: true,
		Why: "Якщо сторінка відкривається за кількома адресами, Google сам вибере головну."},
	"canonical_other": {Act: "Перевірити canonical на інші сторінки", Who: workerDeveloper, Want: "canonical на саму сторінку, якщо вона потрібна в пошуку",
		Why: "Така сторінка просить показувати замість себе іншу."},
	"deep_page": {Act: "Наблизити сторінки до головної", Who: workerContent, Want: "до 3 кліків від головної",
		Why: "До цих сторінок понад 3 кліки, тому люди й боти доходять до них рідше."},
}

func (a issueAdvice) action(rows int, first string, review bool) string {
	if review && a.Review != "" {
		return a.Review
	}
	if a.Counted != nil {
		return a.Counted(rows, first)
	}
	return a.Act
}
