package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	sharedImageMinPages = 8  // на меншій кількості сторінок шаблон не відрізнити
	sharedImagePercent  = 50 // частка сторінок, з якої картинка належить шаблону всього сайту
)

// altIssueRows показує одним рядком картинку, яка повторюється на багатьох
// сторінках: у меню, підвалі або шаблоні розділу. Сторінки перелічує лише за
// їхніми власними картинками.
func altIssueRows(field, column, label string) func(context.Context, reportQuerier, string, func(auditIssueRow) error) error {
	pages := `pages AS (SELECT r.target_id,r.safe_url,(` + column + `)::INT missing,r.total_images,
		CASE WHEN jsonb_typeof(r.checks->'` + field + `')='array' THEN r.checks->'` + field + `' ELSE '[]'::JSONB END images
		FROM audit_results r WHERE r.run_id=$1 AND ` + issueIndexable + `),
		listed AS (SELECT p.target_id,i.src FROM pages p,jsonb_array_elements_text(p.images) i(src)),
		shared AS (SELECT src,COUNT(DISTINCT target_id) pages,MIN(target_id) target_id FROM listed GROUP BY src
		 HAVING COUNT(DISTINCT target_id)>=` + fmt.Sprint(sharedImageMinPages) + `)`
	return func(ctx context.Context, q reportQuerier, id string, visit func(auditIssueRow) error) error {
		rows, err := q.Query(ctx, `WITH `+pages+` SELECT s.target_id,p.safe_url,s.src,s.pages,(SELECT COUNT(*) FROM pages) FROM shared s JOIN pages p USING(target_id) ORDER BY s.pages DESC,s.src`, id)
		if err != nil {
			return err
		}
		var row auditIssueRow
		var source string
		var found, total int
		var shared []auditIssueRow
		if _, err = pgx.ForEachRow(rows, []any{&row.TargetID, &row.URL, &source, &found, &total}, func() error {
			row.HTTP = "200"
			place := "Одна картинка на багатьох сторінках"
			if found*100 >= total*sharedImagePercent {
				place = "Картинка з шаблону сайту"
			}
			row.Evidence = fmt.Sprintf("%s: %s\n%s на сторінках: %d із %d. Достатньо виправити один раз.", place, source, label, found, total)
			shared = append(shared, row)
			return nil
		}); err != nil {
			return err
		}
		for _, item := range shared {
			if err = visit(item); err != nil {
				return err
			}
		}
		rows, err = q.Query(ctx, `WITH `+pages+`,own AS (SELECT p.*,p.missing-(SELECT COUNT(*) FROM jsonb_array_elements_text(p.images) i(src) WHERE i.src IN (SELECT src FROM shared)) left_over FROM pages p WHERE p.missing>0)
			SELECT target_id,safe_url,left_over,total_images,COALESCE((SELECT i.src FROM jsonb_array_elements_text(own.images) i(src) WHERE i.src NOT IN (SELECT src FROM shared) LIMIT 1),'') FROM own WHERE left_over>0 ORDER BY target_id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			row = auditIssueRow{HTTP: "200"}
			if err = rows.Scan(&row.TargetID, &row.URL, &found, &total, &source); err != nil {
				return err
			}
			row.Evidence = fmt.Sprintf("%s: %d із %d", label, found, total)
			if source != "" {
				row.Evidence += "\nНаприклад: " + source
			} else {
				row.Evidence += "\nАдреси картинки немає: src порожній або картинку вбудовано просто в HTML."
			}
			if err = visit(row); err != nil {
				return err
			}
		}
		return rows.Err()
	}
}
