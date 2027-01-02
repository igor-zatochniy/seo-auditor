package main

// Значення з бази звіти показують словами: «May truncate» людині нічого не каже.
// Те саме словом у слово є у web/static/app.js.
var statusWords = map[string]string{
	"Missing": "Немає", "Too Short": "Закороткий", "Too Long": "Задовгий", "Recommended": "Поміститься", "Borderline": "На межі", "High truncation risk": "Кінець обріжеться",
	"Safe": "Поміститься", "May truncate": "Може обрізатися", "Likely truncate": "Імовірно, обріжеться",
	"OK": "Менше 2 МіБ", "Googlebot cutoff risk": "Понад 2 МіБ: Google прочитає не все", "Unknown (incomplete HTML)": "Невідомо: HTML прочитано не повністю",
}

var readableFields = map[string]map[string]string{
	"title_status": statusWords, "description_status": statusWords, "description_mobile_status": statusWords, "googlebot_2mb_status": statusWords,
	"robots_outcome":   {robotsOutcomeAllowed: "Дозволено", robotsOutcomeDisallowed: "Заборонено", robotsOutcomeUnavailable: "robots.txt недоступний"},
	"rendering_status": {"disabled": "Вимкнено", "not_applicable": "Не застосовується", "completed": "Виконано", "failed": "Не вдалося", "partial": "Не повністю"},
	"h2_to_h6_status":  {"No sub-headers (H2-H6)": "Немає підзаголовків"},
}

// readableValue перекладає технічне значення поля. Невідоме лишає як є.
func readableValue(key, value string) string {
	switch value {
	case "true":
		return "Так"
	case "false":
		return "Ні"
	}
	if key == "scan_status" {
		return reportStatusLabel(value)
	}
	if word := readableFields[key][value]; word != "" {
		return word
	}
	return value
}
