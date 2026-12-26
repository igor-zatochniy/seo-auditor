package main

import "math"

// Оцінка сайту — це 100 балів мінус втрати за знайденими проблемами. Кожна
// проблема забирає «важливість × частка сторінок», тому правки можна складати:
// прогноз після плану рахує та сама формула, що й наступний аудит.
// Це робоча оцінка програми, а не оцінка Google.
var scoreWeights = map[string]float64{issueCritical: 15, issueHigh: 10, issueMedium: 5, issueLow: 2}

// Сторінка, яку Google не може отримати або показати, втрачена повністю, хоч би
// якими добрими були решта її ознак.
var scoreWeightsByIssue = map[string]float64{
	"http_5xx":           100,
	"request_failed":     100,
	"robots_unavailable": 100,
	"googlebot_blocked":  60,
	"noindex":            50,
}

func scoreWeight(key, priority string) float64 {
	if issueNeedsReview(key, priority) {
		return 0
	}
	if weight, special := scoreWeightsByIssue[key]; special {
		for _, issue := range auditIssues {
			if issue.Key == key && issue.Priority == priority {
				return weight
			}
		}
	}
	return scoreWeights[priority]
}

// issuePoints — скільки балів забирає проблема. Частка поза межами 0–1 не буває.
func issuePoints(key, priority string, share float64) float64 {
	return scoreWeight(key, priority) * min(1, max(0, share))
}

// siteScore рахує оцінку за втратами. Без жодної перевіреної сторінки оцінки немає.
func siteScore(base int, issues []overviewIssue) *float64 {
	reached := base > 0
	score := 100.0
	for _, issue := range issues {
		score -= issue.Points
		reached = reached || issue.Points > 0
	}
	if !reached {
		return nil
	}
	score = math.Round(max(0, score)*100) / 100
	return &score
}

// pageShare — частка сторінок із проблемою серед основних сторінок. Сторінки
// поза основними, наприклад із помилкою сервера, розширюють знаменник.
func pageShare(affected map[int64]bool, base map[int64]bool) float64 {
	outside := 0
	for id := range affected {
		if !base[id] {
			outside++
		}
	}
	if len(affected) == 0 {
		return 0
	}
	return float64(len(affected)) / float64(len(base)+outside)
}
