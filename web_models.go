package main

import (
	"math"
	"strconv"
	"strings"
	"time"
)

type webRun struct {
	RenderJavaScript bool       `json:"render_javascript"`
	ID               string     `json:"id"`
	Mode             string     `json:"mode"`
	Status           string     `json:"status"`
	Total            int64      `json:"total"`
	Successful       int64      `json:"successful"`
	Failed           int64      `json:"failed"`
	StartedAt        time.Time  `json:"started_at"`
	FinishedAt       *time.Time `json:"finished_at"`
	Resumable        bool       `json:"resumable"`
}

type webProgress struct {
	Run        webRun           `json:"run"`
	Counts     map[string]int64 `json:"counts"`
	Percentage float64          `json:"percentage"`
	Notice     *siteNotice      `json:"notice,omitempty"`
	Throttled  string           `json:"throttled_host,omitempty"`
	Offline    string           `json:"offline_host,omitempty"`
	// Темп і прогноз є лише для активного аудиту.
	PagesPerMinute   float64 `json:"pages_per_minute,omitempty"`
	Remaining        int64   `json:"remaining,omitempty"`
	RemainingSeconds int64   `json:"remaining_seconds,omitempty"`
	// Resources — останній етап після обходу: картинки, файли, чужі сайти.
	Resources *resourceProgress `json:"resources,omitempty"`
}

type resourceProgress struct {
	Total   int64 `json:"total"`
	Checked int64 `json:"checked"`
}

type reportField struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Group string `json:"group"`
}

// This allowlist is shared by the API, HTML and CSV; private storage fields are absent.
var reportFields = []reportField{
	{"target_id", "Номер сторінки", "Огляд"}, {"safe_url", "URL", "Огляд"},
	{"status_code", "HTTP", "Огляд"}, {"scan_status", "Статус", "Огляд"},
	{"http_response_status", "HTTP поточної перевірки", "Огляд"}, {"reused_from_run_id", "Знімок повторно використано з аудиту", "Огляд"},
	{"html_parsed", "HTML-метрики перевірено", "Огляд"},
	{"soft_404_status", "Можливий soft 404 (евристика)", "Технічні сигнали"},
	{"is_redirect", "Редирект", "Огляд"}, {"redirect_url", "Адреса редиректу", "Огляд"},
	{"title", "Title", "Метадані"}, {"title_char_count", "Title: символів", "Метадані"},
	{"title_width_px", "Title: ширина, px", "Метадані"}, {"title_status", "Title: чи поміститься", "Метадані"},
	{"description", "Description", "Метадані"}, {"description_char_count", "Description: символів", "Метадані"},
	{"description_width_px", "Description: ширина, px", "Метадані"},
	{"description_status", "Description: на комп'ютері", "Метадані"}, {"description_mobile_status", "Description: на телефоні", "Метадані"},
	{"serp_width_model", "Модель оцінки ширини", "Метадані"}, {"serp_width_approximate", "Ширина приблизна: складне письмо", "Метадані"},
	{"h1", "H1", "Заголовки"}, {"h1_count", "Кількість H1", "Заголовки"}, {"h2_to_h6_status", "H2–H6", "Заголовки"},
	{"canonical_url", "Canonical", "Canonical"}, {"is_self_canonical", "Canonical на саму сторінку", "Canonical"},
	{"meta_robots", "Meta robots", "Robots"}, {"x_robots_tag", "X-Robots-Tag", "Robots"},
	{"robots_allowed", "Доступ robots.txt", "Robots"}, {"robots_outcome", "Результат robots.txt", "Robots"},
	{"og_title", "OG title", "Соціальні метадані"}, {"og_description", "OG description", "Соціальні метадані"},
	{"og_image", "OG image", "Соціальні метадані"}, {"twitter_card", "Twitter card", "Соціальні метадані"},
	{"internal_links_count", "Внутрішні посилання", "Посилання"}, {"external_links_count", "Зовнішні посилання", "Посилання"},
	{"links_count", "Усі посилання", "Посилання"}, {"total_images", "Зображення", "Зображення"},
	{"images_missing_alt", "Без атрибута alt", "Зображення"}, {"images_empty_alt", "З порожнім alt", "Зображення"}, {"has_json_ld", "JSON-LD", "Технічні сигнали"},
	{"structured_data", "Діагностика JSON-LD", "Структуровані дані"},
	{"has_viewport", "Viewport", "Технічні сигнали"}, {"word_count", "Слова", "Контент"},
	{"own_words", "Власні слова, без меню й підвалу", "Контент"}, {"content_type", "Тип вмісту", "Технічні сигнали"},
	{"microdata", "Microdata", "Структуровані дані"}, {"rdfa", "RDFa", "Структуровані дані"},
	{"security_headers", "Заголовки безпеки", "Технічні сигнали"},
	{"html_raw_bytes", "HTML після розпакування, байтів", "Розмір HTML"},
	{"html_size_complete", "HTML прочитано повністю", "Розмір HTML"},
	{"googlebot_2mb_status", "Чи прочитає Googlebot усе (2 МіБ)", "Розмір HTML"},
	{"rendering_status", "JavaScript: статус", "JavaScript"},
	{"rendering", "HTML відповіді / DOM після JavaScript", "JavaScript"},
	{"geo_signals", "Доступ ботів і фрагменти контенту", "GEO-діагностика"},
	{"crawl_depth", "Кліків від старту серед відомих шляхів", "Граф сайту"},
	{"crawl_depth_provisional", "Глибина попередня: граф неповний", "Граф сайту"},
	{"in_sitemap", "Є в sitemap", "Граф сайту"},
	{"internal_inlinks_count", "Вхідні внутрішні сторінки", "Граф сайту"},
	{"internal_outlinks_count", "Унікальні внутрішні URL", "Граф сайту"},
	{"broken_internal_links", "Внутрішні URL з HTTP 4xx/5xx", "Граф сайту"},
	{"redirecting_internal_links", "Відомі внутрішні URL з редиректом", "Граф сайту"},
	{"unchecked_internal_links", "Внутрішні цілі без перевіреного HTTP", "Граф сайту"},
	{"orphan_candidate", "Кандидат: вхідні посилання не знайдені серед перевірених сторінок", "Граф сайту"},
	{"links_truncated", "Ліміт збору посилань", "Граф сайту"},
	{"site_graph_ready", "Метрики зібраного графа обчислено", "Граф сайту"},
	{"response_ms", "Відповідь сервера, мс", "Час"}, {"calm_response_ms", "Відповідь без навантаження, мс", "Час"},
	{"duration_ms", "Тривалість перевірки з чергою, мс", "Час"}, {"created_at", "Збережено", "Час"},
	{"attempts", "Спроби", "Час"}, {"started_at", "Початок перевірки", "Час"}, {"finished_at", "Кінець перевірки", "Час"},
	{"error_code", "Код помилки", "Помилки"}, {"error_message", "Помилка", "Помилки"},
}

var truncationFields = []string{"safe_url", "redirect_url", "title", "h1", "og_title", "og_image", "twitter_card", "canonical_url", "meta_robots", "x_robots_tag"}

func init() {
	for _, name := range truncationFields {
		reportFields = append(reportFields, reportField{name + "_truncated", name + ": обрізано", "Зберігання"},
			reportField{name + "_original_length", name + ": початкова довжина", "Зберігання"})
	}
}

type reportRecord map[string]any

type analyticsBucket struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

// Shown — число для файла: цілі без дробу, решта з комою.
func (b analyticsBucket) Shown() string {
	if b.Value == math.Trunc(b.Value) {
		return groupedNumber(int64(b.Value))
	}
	return strings.Replace(strconv.FormatFloat(b.Value, 'f', 1, 64), ".", ",", 1)
}

type analyticsGroup struct {
	Label   string            `json:"label"`
	Buckets []analyticsBucket `json:"buckets"`
	Maximum float64           `json:"-"`
}
type webAnalytics struct {
	Total  int64            `json:"total"`
	Parsed int64            `json:"parsed"`
	Groups []analyticsGroup `json:"groups"`
}
