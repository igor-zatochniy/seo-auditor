package main

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/igor-zatochniy/seo-auditor/internal/clientreport"
)

// Звіт для клієнта англійською. Аудит зберігає тексти українською, тому англійські версії
// стоять тут: поради за ключем проблеми, а докази за правилами englishLines.

type englishAdvice struct {
	Act, Why, Fix, Want string
	// Now, Review і Counted означають те саме, що в issueAdvice.
	Now, Review string
	Counted     func(rows int, first string) string
}

// englishCounted будує дію за кількістю: one — для одного рядка, many — з %s замість «4 pages».
func englishCounted(one func(first string) string, many string, noun clientreport.Noun) func(int, string) string {
	return func(rows int, first string) string {
		if rows == 1 && one != nil {
			return one(first)
		}
		return strings.Replace(many, "%s", clientreport.English.Count(rows, noun), 1)
	}
}

var englishAdvices = map[string]englishAdvice{
	"http_5xx": {Act: "Fix the server errors", Want: "HTTP 200",
		Why: "The server does not give the page to people or to Google. If this goes on, the page will drop out of search.",
		Fix: "Find the cause in the logs of the server or the application, fix it and check the page again."},
	"request_failed": {Act: "Bring back the pages that do not answer", Want: "HTTP 200",
		Why: "The page did not open. Google cannot read it either.",
		Fix: "Check the address, DNS, the TLS certificate and the response time of the server. If the page opens in a browser, check whether the site protection blocks the crawler."},
	"robots_unavailable": {Act: "Repair robots.txt", Want: "robots.txt → 200 or 404",
		Why: "While robots.txt answers with an error, Google may stop crawling the whole site.",
		Fix: "Make robots.txt answer with 200 or 404. A server error there can pause crawling of every page."},
	"sitemap_errors": {Act: "Clean up the sitemap", Want: "only addresses that answer 200 and are open for indexing",
		Why: "The sitemap has addresses that Google will not index, and crawling is wasted on them.",
		Fix: "Remove what is no longer a page: errors, redirects, copies. If a closed page is needed in search, do not remove it, open it for indexing."},
	"googlebot_blocked": {Act: "Open the pages for Googlebot", Want: "Googlebot: allowed", Review: "Check the rules that close pages for Googlebot",
		Why: "People see the page, but Googlebot cannot open it, so its content will not be in search.",
		Fix: "Remove the extra rule from the Googlebot group in robots.txt. The page can be open for people and other bots and still be closed for Google."},
	"traffic_loss": {Act: "Bring back the pages that had traffic", Want: "HTTP 200, or a 301 to a page on the same topic",
		Why: "These addresses got clicks from Google, and now they do not open.",
		Fix: "Start with the pages that had the most clicks. Bring the page back or remove the block. If it was replaced, redirect it with a 301 to the closest page, not to the home page."},
	"redirect_chain": {Act: "Shorten the redirect chains", Want: "first address → 301 → final page",
		Why: "An extra step slows the page down, and a loop or a redirect to an error does not lead to a page at all.",
		Fix: "Point the first address straight to the final page with one permanent redirect, 301 or 308. Break the loop, and replace a redirect to an error with a working page or code 410."},
	"broken_links": {Act: "Remove the links to missing pages", Want: "a link to a working address → 200",
		Counted: englishCounted(nil, "Remove the links to %s", clientreport.Noun{EnglishOne: "missing page", EnglishMany: "missing pages"}),
		Why:     "A visitor clicks the link and sees an error, and the bot wastes its crawl.",
		Fix:     "Replace or remove the links to this address. If the page has moved, set up a 301 to the new one. A link in the menu or the footer needs one fix in the template."},
	"http_4xx": {Act: "Bring back or remove the pages with a 4xx code", Want: "HTTP 200, a 301 redirect or a deliberate 410",
		Why: "The address answers with an error, so it will not be in search.",
		Fix: "If the page was deleted on purpose, remove its address from the sitemap. If it is needed, restore it or set up a 301 to the closest match."},
	"noindex": {Act: "Open the pages for Google", Want: "no noindex", Review: "Check whether the pages are closed for Google on purpose",
		Counted: englishCounted(func(first string) string { return "Open the page " + addressPath(first) + " for Google" }, "Open %s for Google", clientreport.Page),
		Why:     "The noindex rule takes the page out of search completely.",
		Fix:     "Make sure that the rule is deliberate. If the page should be in search, remove noindex or none from meta robots or X-Robots-Tag. Remove the pages that are closed on purpose from the sitemap."},
	"canonical_wrong": {Act: "Point the canonical to the page itself", Want: "a canonical to the page itself",
		Counted: englishCounted(func(first string) string { return "Fix the canonical on the page " + addressPath(first) }, "Fix the canonical on %s", clientreport.Page),
		Why:     "The page asks Google to show a completely different one instead, so it drops out of search itself.",
		Fix:     "On each of these pages, point the canonical to the page itself. Most often the address of the home page or a category is written in the template or in the settings of the SEO module, and then one change is enough. Do not remove these pages from the sitemap: they are needed in search."},
	"broken_resources": {Act: "Bring back the files of the site", Want: "file → 200",
		Counted: englishCounted(func(first string) string { return "Bring back the file " + fileName(first) }, "Bring back %s of the site", clientreport.Noun{EnglishOne: "file", EnglishMany: "files"}),
		Why:     "Instead of an image, a style or a script, the page gets an error.",
		Fix:     "Put the file back or replace its address on the pages. A file from the template needs one fix."},
	"unknown_url_ok": {Act: "Return code 404 for addresses that do not exist", Want: "missing address → 404",
		Why: "The site answers “all is well” to any made-up address, and Google may index empty pages.",
		Fix: "The server should answer 404 or 410 for addresses that do not exist. Keep the page with hints, but with code 404. Do not redirect such addresses to the home page: Google treats that as a hidden 404."},
	"host_variants": {Act: "Keep one address of the site", Want: "all versions → 301 to the main one",
		Why: "The same site opens at several addresses, and Google has to choose the main one.",
		Fix: "Choose one main version, preferably HTTPS. From the others, set up a permanent 301 or 308 redirect to the same page of the main version, not to the home page."},
	"canonical_multiple": {Act: "Keep one canonical", Want: `one <link rel="canonical">`,
		Why: "When there are several canonicals, Google may ignore them all.",
		Fix: "Keep one canonical in <head>. Most often the second one is added by an SEO plugin or a module on top of the template."},
	"head_broken": {Act: "Remove the stray element from <head>", Want: "only allowed tags in <head>",
		Why: "After it, Google reads the rest of <head> as the body of the page and may miss the canonical, hreflang or robots.",
		Fix: "Move this element to <body>. Only title, meta, link, script, style, base, noscript and template are allowed in <head>."},
	"pagination_canonical": {Act: "Point the canonical of each list page to itself", Want: "/page/2 → canonical /page/2",
		Why: "Google skips the second and the next pages of the list, so the products on them are harder to find.",
		Fix: "On every page of the list, point the canonical to that page."},
	"title_missing": {Act: "Write a title", Want: "<title>what the page is about, up to 580 px</title>", Now: "<title> is empty or missing",
		Counted: englishCounted(func(first string) string { return "Write a title for the page " + addressPath(first) }, "Write titles for %s", clientreport.Page),
		Why:     "Without a title, Google makes up the heading in results.",
		Fix:     "Add a unique title that describes the content of the page. Aim for a width of up to 580 px."},
	"canonical_broken": {Act: "Fix the address in the canonical", Want: "canonical → 200",
		Why: "The canonical asks Google to index an address that does not open.",
		Fix: "Put the final working address into the canonical, with no redirects or errors."},
	"canonical_conflict": {Act: "Make the canonical in HTML and in the header match", Want: "one address in both places",
		Why: "Two different instructions contradict each other, and Google may ignore both.",
		Fix: "Keep one canonical, either in HTML or in the Link header, with the same address."},
	"googlebot_size": {Act: "Make the HTML smaller than 2 MiB", Want: "HTML up to 2 MiB",
		Why: "Google may not read anything beyond this limit.",
		Fix: "Move inline styles, scripts, SVG and data out of the HTML."},
	"mobile_differs": {Act: "Make the mobile version match the desktop one", Want: "the same content on a phone and on a computer",
		Why: "Google indexes the mobile version. What is not there is not in search.",
		Fix: "Give phones the same text, title, H1, canonical, robots, structured data and links as computers."},
	"javascript_indexing": {Act: "Give robots and canonical without JavaScript", Want: "the same robots and canonical before and after JavaScript",
		Why: "A script changes the instructions for Google after the page has loaded, so Google may take the wrong ones.",
		Fix: "Give the final meta robots and canonical in the source HTML and do not change them with a script. Check the tags added by a tag manager or a plugin too."},
	"main_content_js": {Act: "Give the main text in the HTML at once", Want: "the main text is in the server response",
		Why: "Without JavaScript the page is almost empty, and many bots, including those of AI search, do not run it.",
		Fix: "Give the main content in the HTML from the server: SSR, pre-rendering or a static version."},
	"hreflang": {Act: "Fix hreflang", Want: "language versions point to themselves and to each other",
		Why: "Because of the mistakes, Google may show a visitor the wrong language version.",
		Fix: "Each language version should point to itself and to all the others with full addresses, and they should point back."},
	"near_duplicates": {Act: "Make the almost identical pages different", Want: "its own text, or a canonical to the main version",
		Why: "The pages compete with each other, and Google usually shows only one of them.",
		Fix: "Write each page its own text, merge them with a 301 or point the canonical to the main version."},
	"snippet_blocked": {Act: "Let Google show a description", Want: "no nosnippet and no max-snippet:0",
		Why: "The description in results will be empty, and the page will not get into the AI answers of Google.",
		Fix: "If the rule is not deliberate, remove nosnippet or max-snippet:0 from meta robots or X-Robots-Tag, and keep data-nosnippet only on service fragments."},
	"ai_search_blocked": {Act: "Open the site for AI search bots", Want: "OAI-SearchBot, PerplexityBot: allowed",
		Why: "ChatGPT, Perplexity and others cannot refer to the pages that they are not let into.",
		Fix: "Allow these bots on the pages that people should find in ChatGPT, Perplexity, Claude and Google. Blocking the bots that train models (GPTBot, ClaudeBot, Google-Extended) does not affect search, so it can stay."},
	"thin_content": {Act: "Add text to the pages", Want: fmt.Sprintf("%d words of its own or more", thinContentWords),
		Why: "The page has too little text of its own to answer a query.",
		Fix: "Add a useful description of this very page, or close it from indexing if it is a service page. The menu, the footer and other shared blocks are not counted."},
	"slow_response": {Act: "Speed up the server response", Want: "first byte within 1 s",
		Why: "The page waits for the server for a long time, even before images and scripts.",
		Fix: "Turn on a page cache, check slow database queries and the power of the hosting."},
	"broken_external": {Act: "Replace the broken links to other sites", Want: "working address → 200",
		Counted: englishCounted(nil, "Replace %s", clientreport.Noun{EnglishOne: "broken address of another site", EnglishMany: "broken addresses of other sites"}),
		Why:     "A visitor follows the link and sees an error.",
		Fix:     "Replace the address with a working one, or remove the link, the script or the image."},
	"title_duplicate": {Act: "Make the titles different", Want: "its own title on every page",
		Why: "Several pages have the same name, and it is harder for Google to choose which one to show.",
		Fix: "Make the titles unique, or merge the pages that serve the same purpose."},
	"description_missing": {Act: "Write meta descriptions", Want: "what the page is about and why to open it, up to 920 px", Now: `<meta name="description"> is empty or missing`,
		Why: "Google makes up the description from the text of the page, and it does not always invite a click.",
		Fix: "Add a description with the point of the page and a reason to open it. Aim for a width of up to 920 px."},
	"h1_missing": {Act: "Add an H1", Want: "one visible H1 with the topic of the page", Now: "no <h1>",
		Why: "There is no main heading that says at once what the page is about.",
		Fix: "Add one visible H1 that names the topic of the page."},
	"soft_404": {Act: "Check the pages that look like an error", Want: "code 404 or 410 if there is no content",
		Why: "The page looks like “not found” but answers with code 200.",
		Fix: "Check the page by hand: if it has no content, the server should answer 404 or 410, not 200."},
	"redirect_links": {Act: "Update the links that go through a redirect", Want: "a link straight to the final address",
		Why: "Every click on them makes an extra step.",
		Fix: "Put the final addresses into the links."},
	"robots_blocked": {Act: "Check the rules in robots.txt", Want: "only service addresses are closed",
		Why: "Google cannot read these pages, though their addresses may still appear in search without a description.",
		Fix: "Check whether the rule is deliberate. Blocking in robots.txt does not keep a page out of the index: that takes noindex on an open page."},
	"orphan": {Act: "Link to the pages that are only in the sitemap", Want: "a link from a section or the menu", Now: "no internal links found",
		Why: "No link that was found leads to these pages, so they are hard to find for people and for bots.",
		Fix: "Add links from the matching sections, or remove an outdated address from the sitemap."},
	"viewport_missing": {Act: "Add a viewport to the template", Want: `<meta name="viewport" content="width=device-width, initial-scale=1">`, Now: `no <meta name="viewport">`,
		Why: "On a phone the page looks tiny, as on a computer.",
		Fix: `Add <meta name="viewport" content="width=device-width, initial-scale=1"> to <head>.`},
	"images_alt": {Act: "Describe the images in alt", Want: `alt="what is in the picture"`,
		Why: "Without alt, neither image search nor programs for blind people understand the picture.",
		Fix: `Describe the images that carry meaning in alt. For decorative ones, leave an empty alt="".`},
	"jsonld": {Act: "Fix the JSON-LD markup", Want: "markup with no warnings",
		Why: "With incomplete markup, the page may lose its rich view in results.",
		Fix: "Fix the markup by the list of warnings and check it with a validator."},
	"title_short": {Act: "Extend the short titles", Want: "a name, an important detail, a city or a brand, up to 580 px",
		Why: "There is free space in results for a product detail, a city or a brand.",
		Fix: "Extend the title: the name of the product or service, an important detail, a city or a brand. Results usually show up to 580 px."},
	"images_empty_alt": {Act: "Check the empty alts", Want: "a description for the images that carry meaning",
		Why: "An empty alt is right only for decoration, and these images may carry meaning.",
		Fix: "An empty alt is right only for decorative images. Add a short description to photos of products, diagrams and illustrations."},
	"security_headers": {Act: "Add security headers", Want: "HSTS, CSP, nosniff, Referrer-Policy",
		Why: "They protect visitors from tampered content. They do not affect positions directly.",
		Fix: "Add the headers in the settings of the web server, the CDN or a plugin. Turn on CSP in Report-Only mode first so that it does not break the site."},
	"description_duplicate": {Act: "Make the meta descriptions different", Want: "its own description on the important pages",
		Why: "The same description does not tell how the pages differ.",
		Fix: "Write separate descriptions at least for the important pages."},
	"h1_multiple": {Act: "Keep one H1", Want: "one H1, the rest H2 to H6",
		Why: "Several main headings blur the topic of the page.",
		Fix: "Keep one main heading and make the others H2 to H6 if the structure needs them."},
	"title_wide": {Act: "Shorten the titles", Want: "up to 580 px, the main thing first",
		Why: "The end of the title will probably not fit into results.",
		Fix: "Shorten the title or move the main thing to the beginning."},
	"description_wide": {Act: "Shorten the meta descriptions", Want: "up to 920 px, the main thing first",
		Why: "The end of the description will probably not fit into results.",
		Fix: "Move the main thing to the beginning or shorten the description."},
	"canonical_missing": {Act: "Add a canonical", Want: `<link rel="canonical" href="address of this page">`, Now: `no <link rel="canonical">`,
		Why: "If the page opens at several addresses, Google will choose the main one itself.",
		Fix: "Add a canonical to the page itself if the page opens at several addresses or with parameters."},
	"canonical_other": {Act: "Check the canonicals that point to other pages", Want: "a canonical to the page itself if it is needed in search",
		Why: "Such a page asks to show another one instead of itself.",
		Fix: "Check the intent: such a page asks Google to index another address instead of itself."},
	"deep_page": {Act: "Bring the pages closer to the home page", Want: "up to 3 clicks from the home page",
		Why: "These pages are more than 3 clicks away, so people and bots reach them less often.",
		Fix: "Link to the important pages from the home page or from the sections."},
}

func (a englishAdvice) action(rows int, first string, review bool) string {
	if review && a.Review != "" {
		return a.Review
	}
	if a.Counted != nil {
		return a.Counted(rows, first)
	}
	return a.Act
}

// englishWords — сталі тексти аудиту, які можуть стати доказом.
var englishWords = map[string]string{
	"немає": "none", "правило не збережено": "the rule was not saved",

	unknownOutcomeText[unknownHome]:        "Instead of an error, the site redirects to the home page.",
	unknownOutcomeText[unknownOther]:       "Instead of an error, the site redirects to another page.",
	unknownOutcomeText[unknownErrorPage]:   "The page says “error” but has code 200, so Google sees it as an ordinary page.",
	unknownOutcomeText[unknownEmpty]:       "The server answers 200 and shows a page with almost no text of its own.",
	unknownOutcomeText[unknownHomeCopy]:    "The server answers 200 and shows a copy of the home page.",
	unknownOutcomeText[unknownTemplate]:    "The server answers 200 and shows the usual template for any address.",
	unknownOutcomeText[unknownServerError]: "Instead of 404 there is a server error.",

	hostOutcomes[hostDuplicate].text:          "The page opens with no redirect: it is a full copy of the site at another address.",
	hostOutcomes[hostHome].text:               "An inner page redirects to the home page, not to the same page of the main version.",
	hostOutcomes[hostElsewhere].text:          "The redirect does not lead to the main version of the site.",
	hostOutcomes[hostForeign].text:            "Other content opens here instead of the site, for example a page of the hosting.",
	hostOutcomes[hostDuplicateCanonical].text: "The page opens with no redirect. Its canonical leads to the main version, but that is only a hint for Google.",
	hostOutcomes[hostOther].text:              "The redirect leads to another page of the main version.",
	hostOutcomes[hostTemporary].text:          "The redirect is temporary (302, 303 or 307). A permanent address needs 301 or 308.",
	hostOutcomes[hostError].text:              "There is an error instead of a redirect: old links to this address do not work.",
	hostOutcomes[hostCertificate].text:        "The certificate is not valid for this address: the browser will show a warning instead of the site.",
	hostOutcomes[hostLong].text:               "The redirect is right but long: three steps or more.",

	mobileKinds[mobileUnavailable]: "The page does not open on a phone", mobileKinds[mobileRedirect]: "On a phone, the home page opens instead of the page",
	mobileKinds[mobileRobots]: "Different robots rules", mobileKinds[mobileCanonical]: "Different canonical", mobileKinds[mobileText]: "Different main text",
	mobileKinds[mobileTitle]: "Different title", mobileKinds[mobileH1]: "Different H1", mobileKinds[mobileSchema]: "Different structured data", mobileKinds[mobileLinks]: "Different internal links",

	"Захист сайту показав аудитору перевірку на робота замість сторінки": "The site protection showed a robot check instead of the page",
	"Сайт обмежив кількість запитів, тому сторінку не перевірено":        "The site limited the number of requests, so the page was not checked",
	"Сервер не вказав тип документа (немає заголовка Content-Type)":      "The server did not name the type of the document (no Content-Type header)",
	"такого домену не існує": "there is no such domain", "сервер не відповів вчасно": "the server did not answer in time",
	"сервер відхилив з'єднання": "the server refused the connection", "сервер розірвав з'єднання": "the server broke the connection",
	"проблема із сертифікатом HTTPS": "a problem with the HTTPS certificate", "не вдалося встановити захищене з'єднання HTTPS": "a secure HTTPS connection could not be made",
	"забагато редиректів": "too many redirects",

	"Повна заборона: Google не покаже текст сторінки у видачі й не використає її у відповідях AI Overviews та AI Mode": "A full ban: Google will not show the text of the page in results or use it in AI Overviews and AI Mode",
	"Майже весь текст закрито атрибутом data-nosnippet: у видачі та відповідях Google AI показувати нічого":            "Almost all the text is closed with data-nosnippet: there is nothing to show in results or in the AI answers of Google",
	"Часткове обмеження: Google покаже лише дозволений текст":                                                          "A partial limit: Google will show only the allowed text",
	"У sitemap її немає, тож заборона схожа на свідому":                                                                "It is not in the sitemap, so the rule looks deliberate",
	"Є в sitemap": "It is in the sitemap", "Різні адреси:": "Several different addresses", "Головна сторінка": "The home page",

	"noindex є у вихідному HTML, а JavaScript намагається його прибрати. Побачивши noindex, Google може не виконувати JavaScript, і сторінка лишиться поза пошуком.": "The source HTML has noindex, and JavaScript tries to remove it. Having seen noindex, Google may not run JavaScript, and the page will stay out of search.",
	"У вихідному HTML заборони немає, але JavaScript додає noindex. Після обробки сторінки Google прибере її з пошуку.":                                              "The source HTML has no ban, but JavaScript adds noindex. After processing the page, Google will take it out of search.",
	"JavaScript змінює canonical": "JavaScript changes the canonical", "JavaScript прибирає canonical": "JavaScript removes the canonical", "JavaScript додає canonical на іншу адресу": "JavaScript adds a canonical to another address",

	"Некоректний мовний, регіональний або script-код hreflang.":                                   "Wrong language, region or script code in hreflang.",
	"Hreflang потребує повного абсолютного HTTP(S) URL.":                                          "Hreflang needs a full absolute HTTP(S) address.",
	"Некоректний або небезпечний URL альтернативи.":                                               "The address of the alternate version is wrong or unsafe.",
	"Один hreflang-код указує на різні URL.":                                                      "One hreflang code points to different addresses.",
	"Альтернатива повернула не HTTP 200.":                                                         "The alternate version did not answer with HTTP 200.",
	"Мовна версія не посилається назад на цю сторінку.":                                           "The language version does not link back to this page.",
	"Canonical альтернативи вказує на іншу сторінку; перевірте узгодженість мовних версій.":       "The canonical of the alternate version points to another page.",
	"Сторінка не вказує себе у своєму наборі hreflang.":                                           "The page does not name itself in its hreflang set.",
	"Canonical цієї hreflang-сторінки вказує на інший URL; перевірте узгодженість мовних версій.": "The canonical of this page with hreflang points to another address.",

	"Некоректний синтаксис JSON-LD":                                                                       "Wrong JSON-LD syntax",
	"Коренем JSON-LD має бути об'єкт або масив":                                                           "The root of JSON-LD must be an object or an array",
	"Можливе повторне HTML-екранування значення; перевірте вихідну розмітку":                              "The value may be HTML-escaped twice",
	"Для Product snippets потрібна назва товару":                                                          "Product snippets need the name of the product",
	"Для Product snippets потрібне offers, review або aggregateRating; це не перевірка merchant listings": "Product snippets need offers, review or aggregateRating",
	"Для визначення організації рекомендовано name":                                                       "A name is recommended for an organization",
	"Для визначення організації рекомендовано url":                                                        "A url is recommended for an organization",
	"Для breadcrumb rich result потрібні щонайменше два ListItem":                                         "Breadcrumbs in results need at least two ListItem",
	"position має бути додатним цілим порядковим номером":                                                 "position must be a positive whole number",
	"Посилання @id на сутність цієї сторінки не знайдено у зібраних блоках":                               "An @id refers to an entity that is not on this page",
}

// englishLines перекладає рядки, у яких є числа та адреси. Після \x00 стоїть вкладена причина
// або правило: вона сама може бути сталим текстом.
var englishLines = func() (rules []englishLine) {
	for _, rule := range [][2]string{
		{`Canonical веде на головну: (.*)`, `The canonical points to the home page: $1`},
		{`Товар має canonical на сторінку іншого типу: (.*)`, `A product has a canonical to a page of another type: $1`},
		{`Стаття має canonical на сторінку іншого типу: (.*)`, `An article has a canonical to a page of another type: $1`},
		{`Canonical веде на іншу адресу: (.*)`, `The canonical points to another address: $1`},
		{`Правило robots\.txt для Googlebot: (.*)`, "robots.txt rule for Googlebot: \x00$1"},
		{`Закрита для Googlebot у robots\.txt: (.*)`, "Closed for Googlebot in robots.txt: \x00$1"},
		{`Закрита від індексації \(noindex\)`, `Closed for Google (noindex)`},
		{`Перенаправляє \((\w+)\) на невідому адресу`, `Redirects ($1) to an unknown address`},
		{`Перенаправляє \((\w+)\) на (.*)`, `Redirects ($1) to $2`},
		{`Сторінка не відкривається: (HTTP \d+)`, `The page does not open: $1`},
		{`Помилка сервера: (HTTP \d+)`, `Server error: $1`},
		{`Адрес у sitemap, що починаються з (.*): (\d+)\.`, `Addresses in the sitemap that start with $1: $2`},
		{`Одна картинка на багатьох сторінках: (.*)`, `One image on many pages: $1`},
		{`Картинка з шаблону сайту: (.*)`, `An image from the template of the site: $1`},
		{`Без alt: (\d+) із (\d+)`, `Without alt: $1 of $2`},
		{`Порожній alt: (\d+) із (\d+)`, `Empty alt: $1 of $2`},
		{`JavaScript прибирає (\w+)`, `JavaScript removes $1`},
		{`JavaScript додає (\w+)`, `JavaScript adds $1`},
		{`Рядок (\d+): невидимий символ BOM \(U\+FEFF\)`, `Line $1: an invisible BOM character (U+FEFF)`},
		{`Рядок (\d+): невидимий символ або нерозривний пробіл`, `Line $1: an invisible character or a non-breaking space`},
		{`Рядок (\d+): текст «(.*)»`, `Line $1: the text “$2”`},
		{`Рядок (\d+): (.*)`, `Line $1: $2`},
		{`Сторінка (\d+) вказує canonical на першу: (.*)`, `Page $1 has its canonical on the first page: $2`},
		{`Маршрут: (.*)`, `Route: $1`},
		{`Ризик: high`, `The HTML has almost no main text`},
		{`Ризик: (.*)`, `A large part of the main text comes from JavaScript`},
		{`(Схожий|Однаковий) текст \(збіг від (\d+)%\), сторінок у групі: (\d+)`, `Pages in the group: $3, the text matches by $2% or more`},
		{`Однаковий текст, сторінок у групі: (\d+)`, `Pages with the same text: $1`},
		{`Схожий текст, сторінок у групі: (\d+)`, `Pages with similar text: $1`},
		{`Власних слів: (\d+) \(усього на сторінці: (\d+)\)`, `Words of its own: $1 (on the whole page: $2)`},
		{`Власних слів: (\d+)`, `Words of its own: $1`},
		{`Перший байт: (\d+) мс без навантаження; (\d+) мс під час обходу`, `First byte: $1 ms with no load, $2 ms during the crawl`},
		{`Перший байт: (\d+) мс`, `First byte: $1 ms`},
		{`Уся сторінка: (\d+) мс.*`, `The whole page: $1 ms`},
		{`Веде на: (.*)`, `Leads to: $1`},
		{`Інша версія адреси сайту: основна — (\S+?)(?:\. Перевірка: .*)?`, `Another version of the site address, the main one is $1`},
		{`Внутрішніх сторінок із посиланням: (\d+)`, `Pages that link to it: $1`},
		{`Кліків: (\d+)`, `Clicks from the home page: $1`},
		{`У HTML: (.*)`, `In HTML: $1`},
		{`У заголовку: (.*)`, `In the header: $1`},
		{`Однакова адреса повторюється, разів: (\d+)\.`, `The same address is repeated $1 times`},
		{`robots\.txt: (.*)`, "robots.txt: \x00$1"},
		{`Сервер почав віддавати сторінку, але не віддав її до кінця: (.*)`, "The server started to send the page but did not finish: \x00$1"},
		{`HTML і sitemap вказують різні адреси для мов: (.*)\.`, `HTML and the sitemap name different addresses for the languages: $1`},
		{`Для Article рекомендовано властивість (\w+)`, `The property $1 is recommended for an article`},
		{`Один @id у різних сутностей: (.*) \(блок (\d+)\) і (.*) \(блок (\d+)\)`, `One @id for different entities: $1 (block $2) and $3 (block $4)`},
		{`Один @id має різні назви: (.*), блоки (\d+) і (\d+)`, `One @id has different names: $1, blocks $2 and $3`},
		{`Ще застережень: (\d+)`, `More warnings: $1`},
	} {
		rules = append(rules, englishLine{regexp.MustCompile(`^` + rule[0] + `$`), rule[1]})
	}
	return rules
}()

type englishLine struct {
	from *regexp.Regexp
	to   string
}

var (
	// Докази, зібрані з кількох частин.
	mobileLine   = regexp.MustCompile(`^(.+?)\. Комп'ютер: (.*)\. Телефон: (.*)\.$`)
	hreflangLine = regexp.MustCompile(`^(.+?\.) (?:Мови: (.+)\. Наприклад, )?([\w-]+: \S+)$`)
	jsonLDLine   = regexp.MustCompile(`^((?:Блок \d+)?(?:, )?(?:\$?[\w.\[\]@]+)?): (.+)$`)
	mobileParts  = strings.NewReplacer(" слів власного тексту", " words of its own text", "збігається ", "matches by ", "внутрішніх посилань: ", "internal links: ", "немає: ", "missing: ", "немає ", "missing ", ", наприклад ", ", for example ", "немає", "none")
	// Слова всередині маршруту: адреси навколо них не чіпаємо.
	routeParts = strings.NewReplacer("(код невідомий)", "(unknown code)", "(не перевірено)", "(not checked)")
)

// Доказ цих проблем — текст самого сайту, тому його показуємо як є.
var quotedEvidence = map[string]bool{"title_duplicate": true, "description_duplicate": true, "soft_404": true, "title_short": true, "title_wide": true, "description_wide": true,
	"canonical_other": true, "canonical_broken": true, "noindex": true, "googlebot_size": true, "h1_multiple": true}

func cyrillic(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) })
}

// englishEvidence перекладає рядок доказу. Невідомий український рядок краще не показати зовсім,
// ніж лишити його в англійському звіті.
func englishEvidence(key, line string) string {
	if word, known := englishWords[line]; known {
		return word
	}
	if word, known := englishWords[lowerFirst(line)]; known {
		return upperFirst(word)
	}
	if quotedEvidence[key] {
		return line
	}
	for _, rule := range englishLines {
		found := rule.from.FindStringSubmatchIndex(line)
		if found == nil {
			continue
		}
		text := string(rule.from.ExpandString(nil, rule.to, line, found))
		before, nested, _ := strings.Cut(text, "\x00")
		return routeParts.Replace(before + cmp.Or(englishWords[nested], nested))
	}
	if part := mobileLine.FindStringSubmatch(line); key == "mobile_differs" && part != nil && englishWords[part[1]] != "" {
		return englishWords[part[1]] + ". Computer: " + mobileParts.Replace(part[2]) + ". Phone: " + mobileParts.Replace(part[3]) + "."
	}
	if part := hreflangLine.FindStringSubmatch(line); key == "hreflang" && part != nil && englishWords[part[1]] != "" {
		if part[2] == "" {
			return englishWords[part[1]] + " " + part[3]
		}
		return englishWords[part[1]] + " Languages: " + strings.Replace(part[2], " та ще ", " and more: ", 1) + ". For example, " + part[3]
	}
	if part := jsonLDLine.FindStringSubmatch(line); key == "jsonld" && part != nil {
		if text := englishEvidence(key, part[2]); text != "" {
			return strings.Replace(part[1], "Блок ", "Block ", 1) + ": " + text
		}
	}
	if cyrillic(line) {
		return ""
	}
	return line
}

func upperFirst(text string) string {
	for i := range text {
		if i > 0 {
			return strings.ToUpper(text[:i]) + text[i:]
		}
	}
	return strings.ToUpper(text)
}

// englishReasons — чому обхід неповний.
var englishReasons = func() (rules []englishLine) {
	for _, rule := range [][2]string{
		{`аудит не завершено`, `the audit is not finished`},
		{`спрацював ліміт сторінок \((\d+)\)`, `the page limit was reached ($1)`},
		{`глибше (\d+)-го рівня залишилися сторінки \(знайдено (\d+)\).*`, `there are pages deeper than level $1 (found: $2)`},
		{`ще не перевірено сторінок: (\d+)`, `pages not checked yet: $1`},
		{`сторінок, які сайт не показав \(.*\): (\d+)`, `pages that the site did not show: $1`},
		{`за вашими винятками пропущено адрес: (\d+)`, `addresses skipped on purpose: $1`},
		{`sitemap прочитано не повністю`, `the sitemap was not read completely`},
		{`сторінок, де враховано не всі посилання: (\d+)`, `pages where not all links were counted: $1`},
		{`не всі знайдені адреси збережено`, `not all the found addresses were saved`},
	} {
		rules = append(rules, englishLine{regexp.MustCompile(`^` + rule[0] + `$`), rule[1]})
	}
	return rules
}()

// englishPartial перекладає «Перевірено не весь сайт: причина; причина.»
func englishPartial(partial string) string {
	_, list, _ := strings.Cut(strings.TrimSuffix(partial, "."), ": ")
	var reasons []string
	for _, reason := range strings.Split(list, "; ") {
		for _, rule := range englishReasons {
			if rule.from.MatchString(reason) {
				reasons = append(reasons, rule.from.ReplaceAllString(reason, rule.to))
				break
			}
		}
	}
	if len(reasons) == 0 {
		return "Not the whole site was checked."
	}
	return "Not the whole site was checked: " + strings.Join(reasons, "; ") + "."
}

var labelAddresses = regexp.MustCompile(`, ([\d\x{a0}]+) адрес[аи]?$`)

// englishSite перекладає назву аудиту за списком: «shop.test, 12 адрес».
func englishSite(site string) string {
	if site == "Список адрес" {
		return "List of addresses"
	}
	return labelAddresses.ReplaceAllString(site, ", $1 addresses")
}
