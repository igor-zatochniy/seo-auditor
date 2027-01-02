package main

import (
	"context"
	"fmt"
	"github.com/igor-zatochniy/seo-auditor/internal/duplicates"
	"github.com/igor-zatochniy/seo-auditor/internal/international"
	"html/template"
)

type reportDiagnostics struct {
	Coverage   *reportCoverage
	Duplicates duplicates.Summary
	Clusters   []duplicates.Cluster
}

func (reportDiagnostics) ContextWords(context string) string {
	return map[string]string{"technical_candidate": "Можливий технічний дубль", "regional_review": "Мовний або регіональний варіант", "product_review": "Варіант товару"}[context]
}

func (reportDiagnostics) CanonicalWords(state string) string {
	return map[string]string{"consistent": "усі вказують на одну сторінку", "unverified": "не перевірено", "divergent": "вказують на різні сторінки", "missing": "немає"}[state]
}

func (c *reportCoverage) SitemapWords() string {
	return map[string]string{"done": "прочитано повністю", "partial": "прочитано не повністю", "pending": "не дочитано", "disabled": "вимкнено"}[c.SitemapState]
}

func loadReportDiagnostics(ctx context.Context, q reportQuerier, id string) (reportDiagnostics, error) {
	c, err := loadReportCoverage(ctx, q, id)
	if err != nil {
		return reportDiagnostics{}, err
	}
	summary, clusters, err := loadDuplicateAnalysis(ctx, q, id)
	return reportDiagnostics{c, summary, clusters}, err
}

func internationalReportDetails(p international.Page) []reportDetail {
	const group = "Міжнародне SEO / Response HTML і sitemap"
	details := []reportDetail{{"Статус hreflang", map[string]string{"not_checked": "Не перевірено", "ok": "Перевірено", "review": "Потребує перевірки", "error": "Знайдено порушення"}[p.Status], group}}
	observed := func(v *bool) string {
		if v == nil {
			return "не перевірено"
		}
		if *v {
			return "так"
		}
		return "ні"
	}
	for _, source := range []struct {
		name     string
		evidence *international.Evidence
	}{{"HTML", p.HTML}, {"Sitemap", p.Sitemap}} {
		if source.evidence == nil {
			continue
		}
		details = append(details, reportDetail{source.name + ": збір повний", fmt.Sprint(source.evidence.Complete), group})
		for _, link := range source.evidence.Links {
			o := p.Observations[link.Fingerprint]
			http := "не перевірено"
			if o.HTTP != nil {
				http = fmt.Sprint(*o.HTTP)
			}
			details = append(details, reportDetail{source.name + " / " + redactText(link.Language), fmt.Sprintf("%s\nHTTP: %s; взаємність: %s; self-canonical: %s", redactURL(link.URL), http, observed(o.Reciprocal), observed(o.CanonicalSelf)), group})
		}
	}
	for _, issue := range p.Issues {
		details = append(details, reportDetail{redactText(issue.Code) + " / " + issue.Source, redactText(issue.Message) + " " + redactURL(issue.URL), group})
	}
	return details
}

var reportDiagnosticsTemplate = template.Must(template.New("report-diagnostics").Parse(`
{{with .Coverage}}<section id="crawl-coverage"><h2>Повнота обходу</h2>
<p>{{.Root}} · ліміт {{.MaxPages}} сторінок · глибина обходу {{.MaxDepth}}.</p>
<p>Відомих адрес: <strong>{{.Known}}</strong>, із них сторінок для перевірки: <strong>{{.Expected}}</strong>; HTTP перевірено: <strong>{{.Checked}}</strong>.</p>
<p>Ймовірні ресурси за розширенням, не перевірені як HTML: <strong>{{.ResourceHints}}</strong>. Адрес, які віддають файл, а не HTML: <strong>{{.UnsupportedTypes}}</strong>; це не помилка сайту. Розширення URL — лише евристика, не підтвердження типу відповіді.</p>
{{if .SitemapKnown}}<p>Перевірено <strong>{{.SitemapChecked}} з {{.SitemapKnown}}</strong> відомих URL sitemap: <strong>{{printf "%.1f" .SitemapPercent}}%</strong>. Стан sitemap: {{.SitemapWords}}. Це частка від зібраного переліку, не гарантія повного охоплення сайту.</p>{{end}}
{{if .Excluded}}<p>Виключено з обходу за налаштуваннями аудиту: <strong>{{.Excluded}}</strong>.</p>{{end}}
{{if .SkippedVariants}}<p>Пропущено однотипних сторінок із параметрами, бо вибірка закрита від індексації: <strong>{{.SkippedVariants}}</strong>.</p>{{end}}
{{if .Partial}}<p><strong>Перевірено не весь сайт.</strong>{{range .Reasons}} {{.}}.{{end}}</p>{{end}}
{{if .GraphPartial}}<p>Глибина попередня: відомі шляхи можуть бути не найкоротшими на повному сайті. Вхідні посилання не знайдені лише серед перевірених сторінок. Нуль знайдених редиректів не виключає редиректів серед неперевірених цілей.</p>{{end}}
{{if .Warning}}<p>{{.Warning}}</p>{{end}}</section>{{end}}
<section id="duplicate-content"><h2>Дублі та схожий контент</h2>
<p>Порівнюється HTML, який віддав сервер. Розглянуто сторінок: {{.Duplicates.Pages}}; проаналізовано: {{.Duplicates.Analyzed}}; без даних для порівняння: {{.Duplicates.Unverified}}; закороткий текст: {{.Duplicates.ShortContent}}; понад ліміт аналізу: {{.Duplicates.CapacityExcluded}}.</p>
<p>Точних груп: {{.Duplicates.ExactClusters}}; схожих груп: {{.Duplicates.NearClusters}}; canonical варто перевірити: {{.Duplicates.CanonicalReviews}}. Пошук схожих {{if .Duplicates.NearSearchComplete}}повний{{else}}неповний{{end}}. Схожість не доводить канібалізацію; регіональні та товарні варіанти потребують контексту.</p>
{{range .Clusters}}<div><h3>Група {{.ID}} · {{if eq .Kind "exact"}}однаковий текст{{else}}схожий текст{{end}} · сторінок: {{.Count}}</h3><p>{{$.ContextWords .Context}} · canonical: {{$.CanonicalWords .Canonical}} · {{if .PotentialOverlap}}теми можуть перекриватися{{else}}теми не перекриваються{{end}}</p><p>Сторінки: {{range .TargetIDs}}<a href="#target-{{.}}">{{.}}</a> {{end}}</p></div>{{end}}</section>
`))
