-- +goose Up
-- Сторінки з кліками з Google Search Console. result — відповідь сайту для адрес,
-- яких немає в обході: видалену сторінку вже ніхто не згадує в посиланнях.
CREATE TABLE audit_search_pages (
    run_id UUID NOT NULL REFERENCES audit_site_crawls(run_id) ON DELETE CASCADE,
    fingerprint BYTEA NOT NULL CHECK (octet_length(fingerprint) = 32),
    safe_url TEXT NOT NULL CHECK (char_length(safe_url) <= 2048),
    clicks BIGINT NOT NULL CHECK (clicks >= 0),
    impressions BIGINT NOT NULL CHECK (impressions >= 0),
    collected_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    result JSONB CHECK (result IS NULL OR jsonb_typeof(result) = 'object' AND octet_length(result::TEXT) <= 32768),
    PRIMARY KEY (run_id, fingerprint)
);
CREATE INDEX audit_search_pages_clicks ON audit_search_pages(run_id, clicks DESC);

-- +goose Down
DROP TABLE audit_search_pages;
