package main

import "math"

// Оцінка сайту — це 100 балів мінус втрати за знайденими проблемами. Кожна
// проблема забирає «важливість × частка сторінок», де ключові сторінки важать
// більше за звичайні. Правки можна складати:
// прогноз після плану рахує та сама формула, що й наступний аудит.
// Це робоча оцінка програми, а не оцінка Google.
var scoreWeights = map[string]float64{issueCritical: 15, issueHigh: 10, issueMedium: 5, issueLow: 2}

// Сторінка, яку Google не може отримати або показати, втрачена повністю, хоч би
// якими добрими були решта її ознак. Заголовки безпеки потрібні людям, але на позиції
// не впливають, тому не мають випереджати справжні помилки SEO.
var scoreWeightsByIssue = map[string]float64{
	"http_5xx":           100,
	"request_failed":     100,
	"robots_unavailable": 100,
	"googlebot_blocked":  60,
	"noindex":            50,
	"canonical_wrong":    30,
	"security_headers":   0.5,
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
// поза основними, наприклад із помилкою сервера, розширюють знаменник. kinds
// робить частку зваженою: ключова сторінка важить як десять звичайних.
func pageShare(affected, base map[int64]bool, kinds map[int64]string) float64 {
	if len(affected) == 0 {
		return 0
	}
	hit, all := 0.0, 0.0
	for id := range base {
		all += pageWeight(kinds[id])
	}
	for id := range affected {
		weight := pageWeight(kinds[id])
		hit += weight
		if !base[id] {
			all += weight
		}
	}
	return hit / all
}
