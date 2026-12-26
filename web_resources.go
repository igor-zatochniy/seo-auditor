package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const resourcePageSize = 50

type resourceRow struct {
	URL           string   `json:"url"`
	Kind          string   `json:"kind"`
	Internal      bool     `json:"internal"`
	State         string   `json:"state"`
	HTTP          *int     `json:"http"`
	ContentType   string   `json:"content_type"`
	ContentLength *int64   `json:"content_length"`
	Reason        string   `json:"reason"`
	Anchor        string   `json:"anchor"`
	Pages         int      `json:"pages"`
	Samples       []string `json:"samples"`
}

type resourceSummary struct {
	State  string           `json:"state"`
	Total  int64            `json:"total"`
	Counts map[string]int64 `json:"counts"`
	Kinds  map[string]int64 `json:"kinds"`
}

type resourceCursor struct {
	Pages       int    `json:"p"`
	Fingerprint []byte `json:"f"`
}

var resourceFilters = map[string]string{
	"": "TRUE", "broken": "x.state='broken'", "redirect": "x.state='redirect'", "unverified": "x.state IN ('unverified','blocked')",
	"pending": "x.state='pending'", "ok": "x.state='ok'", "internal": "x.internal", "external": "NOT x.internal",
}

func loadResourceSummary(ctx context.Context, q reportQuerier, id string) (*resourceSummary, error) {
	s := resourceSummary{Counts: map[string]int64{}, Kinds: map[string]int64{}}
	var finished bool
	err := q.QueryRow(ctx, `SELECT s.resources_state,r.status<>'running' FROM audit_site_crawls s JOIN audit_runs r ON r.id=s.run_id WHERE s.run_id=$1`, id).Scan(&s.State, &finished)
	if err != nil {
		return nil, err
	}
	if finished && s.State == resourcesStatePending {
		s.State = resourcesStatePartial
	}
	rows, err := q.Query(ctx, `SELECT state,kind,COUNT(*) FROM audit_resources WHERE run_id=$1 GROUP BY state,kind`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state, kind string
		var count int64
		if err = rows.Scan(&state, &kind, &count); err != nil {
			return nil, err
		}
		s.Counts[state] += count
		s.Kinds[kind] += count
		s.Total += count
	}
	return &s, rows.Err()
}

func (s *webServer) resources(w http.ResponseWriter, r *http.Request) {
	id, ok := webRunID(w, r)
	if !ok {
		return
	}
	where, known := resourceFilters[r.URL.Query().Get("filter")]
	if !known {
		writeWebError(w, 400, "invalid_filter", "Некоректний фільтр")
		return
	}
	// Найпоширеніші ресурси йдуть першими, тому cursor має дві частини.
	cursor := resourceCursor{Pages: 1<<31 - 1, Fingerprint: []byte{}}
	if raw := r.URL.Query().Get("after"); raw != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(decoded, &cursor) != nil || len(cursor.Fingerprint) != 32 {
			writeWebError(w, 400, "invalid_cursor", "Некоректна сторінка")
			return
		}
	}
	summary, err := loadResourceSummary(r.Context(), s.pool, id)
	if err != nil {
		if err == pgx.ErrNoRows {
			writeWebError(w, 409, "site_crawl_required", "Потрібен аудит у режимі Site Crawl")
			return
		}
		webDBError(w, err)
		return
	}
	items, next, err := loadResourcePage(r.Context(), s.pool, id, where, cursor)
	if err != nil {
		webDBError(w, err)
		return
	}
	writeWebJSON(w, 200, map[string]any{"summary": summary, "items": items, "next": next})
}

func loadResourcePage(ctx context.Context, pool *pgxpool.Pool, id, where string, cursor resourceCursor) ([]resourceRow, string, error) {
	rows, err := pool.Query(ctx, `SELECT x.fingerprint,x.safe_url,x.kind,x.internal,x.state,x.status_code,x.content_type,x.content_length,x.error,x.anchor,x.pages,
		ARRAY(SELECT n.safe_url FROM unnest(x.sample_pages[1:5]) WITH ORDINALITY s(id,position) JOIN audit_site_nodes n ON n.run_id=x.run_id AND n.target_id=s.id ORDER BY s.position)
		FROM audit_resources x WHERE x.run_id=$1 AND (x.pages<$2 OR x.pages=$2 AND x.fingerprint>$3) AND (`+where+`)
		ORDER BY x.pages DESC,x.fingerprint LIMIT $4`, id, cursor.Pages, cursor.Fingerprint, resourcePageSize+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items, last := []resourceRow{}, resourceCursor{}
	for rows.Next() {
		if len(items) == resourcePageSize {
			raw, _ := json.Marshal(last)
			return items, base64.RawURLEncoding.EncodeToString(raw), nil
		}
		var row resourceRow
		if err = rows.Scan(&last.Fingerprint, &row.URL, &row.Kind, &row.Internal, &row.State, &row.HTTP, &row.ContentType, &row.ContentLength, &row.Reason, &row.Anchor, &row.Pages, &row.Samples); err != nil {
			return nil, "", err
		}
		last.Pages, last.Fingerprint = row.Pages, slices.Clone(last.Fingerprint)
		row.URL, row.Anchor = redactURL(row.URL), redactText(row.Anchor)
		for i := range row.Samples {
			row.Samples[i] = redactURL(row.Samples[i])
		}
		if label := resourceReasonLabels[row.Reason]; label != "" {
			row.Reason = label
		}
		items = append(items, row)
	}
	return items, "", rows.Err()
}

// addResourcePhase пояснює, чому аудит ще триває, коли всі сторінки перевірено.
func addResourcePhase(ctx context.Context, pool *pgxpool.Pool, p *webProgress) error {
	if p.Run.Mode != "site" || p.Counts["pending"]+p.Counts["running"] > 0 || p.Remaining > 0 {
		return nil
	}
	var total, checked int64
	err := pool.QueryRow(ctx, `SELECT COUNT(*),COUNT(*) FILTER(WHERE x.state<>'pending') FROM audit_site_crawls s JOIN audit_resources x ON x.run_id=s.run_id
		WHERE s.run_id=$1 AND s.graph_ready AND s.resources_state='pending'`, p.Run.ID).Scan(&total, &checked)
	if err == nil && total > 0 {
		p.Resources = &resourceProgress{Total: total, Checked: checked}
	}
	return err
}
