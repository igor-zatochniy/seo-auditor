package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

func iterateReportRecords(ctx context.Context, pool reportQuerier, id string, visit func(reportRecord) error, enrich ...bool) error {
	if len(enrich) > 0 && enrich[0] {
		return iterateEnrichedReportRecords(ctx, pool, id, visit)
	}
	rows, err := pool.Query(ctx, "SELECT row_to_json(p) FROM ("+reportSelectSQL()+" WHERE r.run_id=$1 ORDER BY r.target_id) p", id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		row, err := scanReportRecord(rows)
		if err != nil {
			return err
		}
		if err = visit(row); err != nil {
			return err
		}
	}
	return rows.Err()
}

func reportValue(v any) string {
	if v == nil {
		return ""
	}
	switch v.(type) {
	case map[string]any, []any:
		return structuredReportValue(v)
	}
	return fmt.Sprint(v)
}

func safeCSVCell(value string) string {
	trimmed := strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\ufeff' })
	if strings.HasPrefix(value, "\t") || strings.HasPrefix(value, "\r") || strings.HasPrefix(value, "\n") ||
		(len(trimmed) > 0 && strings.ContainsRune("=+-@", rune(trimmed[0]))) {
		return "'" + value
	}
	return value
}

func writeCSVReport(w io.Writer, visit func(func(reportRecord) error) error) error {
	writer := csv.NewWriter(w)
	header := make([]string, len(reportFields))
	for i, f := range reportFields {
		header[i] = f.Key
	}
	if err := writer.Write(header); err != nil {
		return err
	}
	if err := visit(func(record reportRecord) error {
		cells := make([]string, len(reportFields))
		for i, f := range reportFields {
			cells[i] = safeCSVCell(reportValue(record[f.Key]))
		}
		return writer.Write(cells)
	}); err != nil {
		return err
	}
	writer.Flush()
	return writer.Error()
}

type reportDetail struct{ Label, Value, Group string }

func recordDetails(record reportRecord) []reportDetail {
	fields := make([]reportDetail, 0, len(reportFields))
	for _, f := range reportFields {
		if record["html_parsed"] == false && isHTMLReportField(f.Key) {
			fields = append(fields, reportDetail{f.Label, "Не перевірено: HTML не розібрано", f.Group})
			continue
		}
		if f.Key == "geo_signals" {
			fields = append(fields, diagnosticReportDetails(record[f.Key])...)
			continue
		}
		if f.Key == "rendering" {
			fields = append(fields, renderingReportDetails(record[f.Key])...)
			continue
		}
		value := readableValue(f.Key, reportValue(record[f.Key]))
		if f.Key == "robots_allowed" && record[f.Key] == nil {
			value = "Не перевірено"
		}
		if f.Key == "soft_404_status" {
			value = map[string]string{"possible": "Можливий soft 404: HTTP 200 та заголовок сторінки помилки. Перевірте вручну; це не класифікація Google.", "not_checked": "Не перевірено", "not_detected": "Сигнал не виявлено"}[value]
		}
		if f.Key == "crawl_depth" && record["crawl_depth_provisional"] == true && record[f.Key] != nil {
			value += " · попередня оцінка за відомими шляхами"
		}
		fields = append(fields, reportDetail{f.Label, value, f.Group})
	}
	if details, ok := record["international_details"].([]reportDetail); ok {
		fields = append(fields, details...)
	}
	return fields
}

func iterateEnrichedReportRecords(ctx context.Context, q reportQuerier, id string, visit func(reportRecord) error) error {
	coverage, err := loadReportCoverage(ctx, q, id)
	if err != nil {
		return err
	}
	partial := coverage != nil && coverage.GraphPartial
	after := int64(math.MinInt64)
	for {
		records, more, err := loadReportRecordBatch(ctx, q, id, after, partial)
		if err != nil || len(records) == 0 {
			return err
		}
		for _, record := range records {
			if err = visit(record); err != nil {
				return err
			}
		}
		if !more {
			return nil
		}
		after, err = records[len(records)-1]["target_id"].(json.Number).Int64()
		if err != nil {
			return err
		}
	}
}

func loadReportRecordBatch(ctx context.Context, q reportQuerier, id string, after int64, confidence ...bool) ([]reportRecord, bool, error) {
	pages, more, err := loadInternationalPages(ctx, q, id, after)
	if err != nil || len(pages) == 0 {
		return nil, false, err
	}
	details := make(map[int64][]reportDetail, len(pages))
	for _, p := range pages {
		details[p.TargetID] = internationalReportDetails(p)
	}
	var partial *bool
	if len(confidence) > 0 {
		partial = &confidence[0]
	}
	rows, err := q.Query(ctx, "SELECT row_to_json(p) FROM ("+reportSelectSQLWithConfidence(partial)+" WHERE r.run_id=$1 AND r.target_id>$2 ORDER BY r.target_id LIMIT 50) p", id, after)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	records := make([]reportRecord, 0, 50)
	for rows.Next() {
		record, e := scanReportRecord(rows)
		if e != nil {
			return nil, false, e
		}
		n, e := record["target_id"].(json.Number).Int64()
		if e != nil {
			return nil, false, e
		}
		record["international_details"] = details[n]
		records = append(records, record)
	}
	return records, more, rows.Err()
}

func isHTMLReportField(key string) bool {
	for _, field := range htmlReportFields {
		if field == key {
			return true
		}
	}
	return false
}

var extendedHeader = template.Must(reportHeadTemplate().New("full-header").Parse(`<!doctype html><html lang="uk"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Усі дані аудиту · {{.Plan.Site}}</title><style>
*{box-sizing:border-box}body{margin:0;background:#f6f8fa;color:#20262d;font:14px/1.5 system-ui,sans-serif;letter-spacing:0;overflow-wrap:anywhere}main{max-width:1200px;margin:32px auto;padding:0 24px}h1{font-size:28px}h2{font-size:20px}h3{font-size:15px}small{color:#53636a}.summary,.charts{display:grid;grid-template-columns:repeat(auto-fit,minmax(230px,1fr));gap:20px}.summary{padding:20px 0;border-block:1px solid #ccd8d5}.chart{border-bottom:1px solid #ccd8d5;padding-bottom:16px}.bar{display:grid;grid-template-columns:1fr auto;gap:8px;margin:8px 0}progress{width:100%;height:10px;accent-color:#087f68}.result{margin:32px 0;border-top:2px solid #087f68;padding-top:12px;break-inside:avoid}dl{display:grid;grid-template-columns:minmax(150px,1fr) 3fr;margin:0}dt,dd{padding:7px;border-bottom:1px solid #e0e5e7;overflow-wrap:anywhere;white-space:pre-wrap}dd{margin:0}dt{color:#52646d}{{template "head-style"}}.status{font-weight:700;color:#087f68}.error{color:#a43038}@media(max-width:600px){main{padding:0 14px}dl{grid-template-columns:1fr}dt{border:0;padding-bottom:0}}
</style></head><body><main>{{template "head" .Plan}}<section class="summary"><div>Стан аудиту: <strong>{{.Status}}</strong></div><div>Адрес в аудиті: <strong>{{.Run.Total}}</strong></div><div>Опрацьовано без збою, разом із кодами 3xx–5xx: {{.Run.Successful}}</div><div>Не вдалося опрацювати: {{.Run.Failed}}</div></section><h2>Технічні сигнали</h2><p>Розібрано сторінок: {{.Analytics.Parsed}}. Ширину title й description пораховано шрифтом, схожим на той, що у видачі. Це оцінка: остаточний вигляд вирішує Google. Title поміщається до 580 px, 581–600 px на межі, далі кінець обріжеться. Description поміщається до 680 px на телефоні й до 920 px на комп'ютері. Noindex рахується для будь-якого бота.</p><section class="charts">{{range .Analytics.Groups}}{{$group := .}}<div class="chart"><h3>{{.Label}}</h3>{{range .Buckets}}<div class="bar"><span>{{.Label}}</span><strong>{{.Shown}}</strong></div><progress max="{{$group.Maximum}}" value="{{.Value}}" aria-label="{{.Label}}"></progress>{{end}}</div>{{end}}</section>`))
var extendedRow = template.Must(template.New("full-row").Parse(`<article class="result" id="target-{{.target_id}}"><h3>{{.safe_url}}</h3><p class="status">{{.scan_status}}{{with .status_code}} · HTTP {{.}}{{end}}</p><details><summary>Повні метрики</summary><dl>{{range .details}}<dt>{{.Group}} / {{.Label}}</dt><dd>{{.Value}}</dd>{{end}}</dl></details></article>`))

func renderFullReport(w io.Writer, run webRun, plan *reportPlan, analytics webAnalytics, visit func(func(reportRecord) error) error, diagnostics ...reportDiagnostics) error {
	buffer := bufio.NewWriterSize(w, 64<<10)
	if err := extendedHeader.Execute(buffer, struct {
		Run       webRun
		Status    string
		Plan      *reportPlan
		Analytics webAnalytics
	}{run, reportStatusLabel(run.Status), plan, analytics}); err != nil {
		return err
	}
	if len(diagnostics) > 0 {
		if err := reportDiagnosticsTemplate.Execute(buffer, diagnostics[0]); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(buffer, "<h2>Повні результати</h2>"); err != nil {
		return err
	}
	if err := visit(func(record reportRecord) error {
		return extendedRow.Execute(buffer, map[string]any{"target_id": record["target_id"], "safe_url": record["safe_url"], "scan_status": reportStatusLabel(reportValue(record["scan_status"])), "status_code": record["status_code"], "details": recordDetails(record)})
	}); err != nil {
		return err
	}
	if err := reportFootTemplate.Execute(buffer, run); err != nil {
		return err
	}
	return buffer.Flush()
}

func (s *webServer) export(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	format := r.PathValue("format")
	issues := format == "issues-html" || format == "issues-csv"
	if format != "html" && format != "csv" && format != "pdf" && !issues {
		writeWebError(w, 400, "invalid_format", "Формат: pdf, html, csv, issues-html або issues-csv")
		return
	}
	// A repeatable-read transaction produces a consistent export, including during a resumed run.
	tx, err := s.pool.BeginTx(r.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		webDBError(w, err)
		return
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), effectiveDBWriteTimeout(s.cfg))
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	// Use the same connection for the summary, analytics and stream.
	run, err := scanWebRun(tx.QueryRow(r.Context(), "SELECT "+webRunColumns+" FROM audit_runs run WHERE run.id=$1", id, effectiveStaleRunThreshold(s.cfg).String()))
	if err != nil {
		webDBError(w, err)
		return
	}
	if run.Status == auditRunStatusRunning {
		writeWebError(w, 409, "audit_running", "Повний експорт доступний після завершення аудиту")
		return
	}
	if format == "pdf" {
		s.exportPDF(w, r, run)
		return
	}
	// Підсумок і підпис потрібні лише звітам, які читають люди.
	var plan *reportPlan
	if format == "html" || format == "issues-html" {
		if plan, err = s.loadReportPlan(r.Context(), id); err != nil {
			webOverviewError(w, err)
			return
		}
	}
	if issues {
		s.exportIssues(w, r, tx, run, plan)
		return
	}
	visit := func(fn func(reportRecord) error) error {
		return iterateReportRecords(r.Context(), tx, id, fn, format == "html")
	}
	var analytics webAnalytics
	var diagnostics reportDiagnostics
	if format == "html" {
		if !s.duplicateBusy.CompareAndSwap(false, true) {
			writeWebError(w, 429, "busy", "Аналіз дублів уже виконується. Спробуйте ще раз")
			return
		}
		defer s.duplicateBusy.Store(false)
		analytics, err = loadWebAnalytics(r.Context(), tx, id)
		if err != nil {
			webDBError(w, err)
			return
		}
		diagnostics, err = loadReportDiagnostics(r.Context(), tx, id)
		if err != nil {
			webDBError(w, err)
			return
		}
	}
	if !setExportName(w, r, tx, run, "seo-audit", format) {
		return
	}
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		err = writeCSVReport(w, visit)
	} else {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; sandbox")
		err = renderFullReport(w, run, plan, analytics, visit, diagnostics)
	}
	if err != nil {
		slog.Error("Не вдалося завершити експорт", "run_id", id, "error", sanitizeError(err))
		panic(http.ErrAbortHandler)
	}
}

// setExportName називає файл так, щоб його легко було впізнати серед інших: сайт, дата й час аудиту.
func setExportName(w http.ResponseWriter, r *http.Request, q reportQuerier, run webRun, kind, extension string) bool {
	var origin string
	if err := q.QueryRow(r.Context(), `SELECT COALESCE((SELECT origin FROM audit_site_crawls WHERE run_id=$1),'')`, run.ID).Scan(&origin); err != nil {
		webDBError(w, err)
		return false
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": exportName(kind, origin, run.StartedAt.Local(), extension)}))
	return true
}

func exportName(kind, origin string, started time.Time, extension string) string {
	if site, err := url.Parse(origin); err == nil && site.Hostname() != "" {
		kind += "-" + strings.ReplaceAll(strings.TrimPrefix(site.Hostname(), "www."), ":", "-")
	}
	return kind + "-" + started.Format("2006-01-02-1504") + "." + extension
}

// exportIssues пише список проблем: HTML із підсумком, а без нього CSV.
func (s *webServer) exportIssues(w http.ResponseWriter, r *http.Request, q reportQuerier, run webRun, plan *reportPlan) {
	asCSV := plan == nil
	extension, contentType := "html", "text/html; charset=utf-8"
	if asCSV {
		extension, contentType = "csv", "text/csv; charset=utf-8"
	}
	var report auditIssuesReport
	if !asCSV {
		var err error
		if report, err = loadIssuesReport(r.Context(), q, run); err != nil {
			webDBError(w, err)
			return
		}
		report.follow(plan)
	}
	if !setExportName(w, r, q, run, "seo-issues", extension) {
		return
	}
	w.Header().Set("Content-Type", contentType)
	var err error
	if asCSV {
		err = writeIssuesCSV(r.Context(), w, q, run.ID)
	} else {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; sandbox")
		err = issuesReportTemplate.Execute(w, report)
	}
	if err != nil {
		slog.Error("Не вдалося завершити експорт проблем", "run_id", run.ID, "error", sanitizeError(err))
		panic(http.ErrAbortHandler)
	}
}
