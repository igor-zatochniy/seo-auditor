-- +goose Up
-- checks: тип вмісту, заголовки безпеки, мікророзмітка, порожні alt і власний текст сторінки.
ALTER TABLE audit_results ADD COLUMN checks JSONB
    CONSTRAINT audit_results_checks_check CHECK (checks IS NULL OR jsonb_typeof(checks) = 'object' AND octet_length(checks::TEXT) <= 65536);
-- template_blocks: відбитки текстів, спільних для сторінок сайту (меню, підвал).
ALTER TABLE audit_site_crawls ADD COLUMN template_blocks BIGINT[],
    ADD COLUMN check_resources BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN resources_state TEXT NOT NULL DEFAULT 'disabled'
        CONSTRAINT audit_site_crawls_resources_state_check CHECK (resources_state IN ('disabled', 'pending', 'done', 'partial'));
CREATE TABLE audit_resources (
    run_id UUID NOT NULL REFERENCES audit_site_crawls(run_id) ON DELETE CASCADE,
    fingerprint BYTEA NOT NULL CHECK (octet_length(fingerprint) = 32),
    kind TEXT NOT NULL CHECK (kind IN ('image', 'script', 'style', 'file', 'external')),
    internal BOOLEAN NOT NULL,
    request_url TEXT NOT NULL,
    safe_url TEXT NOT NULL,
    anchor TEXT NOT NULL DEFAULT '',
    pages INT NOT NULL DEFAULT 1 CHECK (pages > 0),
    sample_pages BIGINT[] NOT NULL DEFAULT '{}',
    state TEXT NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'ok', 'redirect', 'broken', 'unverified', 'blocked')),
    status_code INT CHECK (status_code BETWEEN 100 AND 999),
    content_type TEXT NOT NULL DEFAULT '',
    content_length BIGINT CHECK (content_length >= 0),
    error TEXT NOT NULL DEFAULT '',
    checked_at TIMESTAMPTZ,
    PRIMARY KEY (run_id, fingerprint)
);
CREATE INDEX audit_resources_state_idx ON audit_resources(run_id, state, pages DESC);
-- Файли з кодом 200, наприклад Excel, раніше записувались як збій перевірки.
CREATE TEMPORARY TABLE file_results ON COMMIT DROP AS
    SELECT run_id, target_id FROM audit_results WHERE error_code = 'unsupported_content_type' AND scan_status = 'failed';
UPDATE audit_results r SET scan_status = 'file', error_code = '', error_message = ''
    FROM file_results f WHERE r.run_id = f.run_id AND r.target_id = f.target_id;
UPDATE audit_run_targets t SET status = 'completed', last_error = ''
    FROM file_results f WHERE t.run_id = f.run_id AND t.target_id = f.target_id AND t.status = 'failed';
UPDATE audit_runs a SET failed_urls = GREATEST(a.failed_urls - f.files, 0),
        successful_urls = a.successful_urls + LEAST(f.files, a.failed_urls),
        status = CASE WHEN a.status = 'completed_with_errors' AND a.failed_urls <= f.files THEN 'completed' ELSE a.status END
    FROM (SELECT run_id, COUNT(*)::INT files FROM file_results GROUP BY run_id) f WHERE a.id = f.run_id AND a.status <> 'running';

-- +goose Down
CREATE TEMPORARY TABLE file_results ON COMMIT DROP AS SELECT run_id, target_id FROM audit_results WHERE scan_status = 'file';
UPDATE audit_results r SET scan_status = 'failed', error_code = 'unsupported_content_type', error_message = 'unsupported content type'
    FROM file_results f WHERE r.run_id = f.run_id AND r.target_id = f.target_id;
UPDATE audit_run_targets t SET status = 'failed', last_error = 'unsupported content type'
    FROM file_results f WHERE t.run_id = f.run_id AND t.target_id = f.target_id AND t.status = 'completed';
UPDATE audit_runs a SET successful_urls = GREATEST(a.successful_urls - f.files, 0),
        failed_urls = a.failed_urls + LEAST(f.files, a.successful_urls),
        status = CASE WHEN a.status = 'completed' THEN 'completed_with_errors' ELSE a.status END
    FROM (SELECT run_id, COUNT(*)::INT files FROM file_results GROUP BY run_id) f WHERE a.id = f.run_id AND a.status <> 'running';
DROP TABLE audit_resources;
ALTER TABLE audit_site_crawls DROP COLUMN resources_state, DROP COLUMN check_resources, DROP COLUMN template_blocks;
ALTER TABLE audit_results DROP COLUMN checks;
