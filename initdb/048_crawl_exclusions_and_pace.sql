-- +goose Up
ALTER TABLE audit_site_crawls ADD COLUMN exclude_patterns TEXT[] NOT NULL DEFAULT '{}'
    CONSTRAINT audit_site_crawls_exclude_patterns_check CHECK (cardinality(exclude_patterns) <= 20),
    ADD COLUMN skip_variants BOOLEAN NOT NULL DEFAULT FALSE;
-- Біт 8 позначає адресу, яку виключив користувач, біт 16 — пропущений однотипний варіант.
ALTER TABLE audit_crawl_inventory DROP CONSTRAINT audit_crawl_inventory_deferred_check;
ALTER TABLE audit_crawl_inventory ADD CONSTRAINT audit_crawl_inventory_deferred_check CHECK (deferred BETWEEN 0 AND 31);
-- Черга адрес із параметрами: вони обходяться останніми, а кожен набір
-- параметрів спершу перевіряється на вибірці.
ALTER TABLE audit_site_nodes ADD COLUMN variant TEXT;
CREATE TABLE audit_site_variants (
    run_id UUID NOT NULL REFERENCES audit_site_crawls(run_id) ON DELETE CASCADE,
    url_fingerprint BYTEA NOT NULL CHECK (octet_length(url_fingerprint) = 32),
    variant TEXT NOT NULL,
    request_url TEXT NOT NULL,
    frontier_depth INT NOT NULL CHECK (frontier_depth BETWEEN 0 AND 1010),
    PRIMARY KEY (run_id, url_fingerprint)
);
CREATE INDEX audit_site_variants_queue_idx ON audit_site_variants(run_id, variant, url_fingerprint);
-- Темп, який сайт дозволив минулого разу: наступний аудит не шукає його заново.
CREATE TABLE host_crawl_pace (
    host VARCHAR(255) PRIMARY KEY,
    interval_ms INT NOT NULL CHECK (interval_ms BETWEEN 1 AND 60000),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- +goose Down
DROP TABLE host_crawl_pace;
DROP TABLE audit_site_variants;
ALTER TABLE audit_site_nodes DROP COLUMN variant;
UPDATE audit_crawl_inventory SET deferred=deferred&7 WHERE deferred>7;
ALTER TABLE audit_crawl_inventory DROP CONSTRAINT audit_crawl_inventory_deferred_check;
ALTER TABLE audit_crawl_inventory ADD CONSTRAINT audit_crawl_inventory_deferred_check CHECK (deferred BETWEEN 0 AND 7);
ALTER TABLE audit_site_crawls DROP COLUMN skip_variants, DROP COLUMN exclude_patterns;
