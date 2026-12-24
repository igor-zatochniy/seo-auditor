-- +goose Up
-- site_checks: перевірки всього сайту, а не окремої сторінки. Наприклад, адреси
-- sitemap з іншим протоколом, відповіді на неіснуючі адреси та варіанти www.
ALTER TABLE audit_site_crawls ADD COLUMN site_checks JSONB
    CONSTRAINT audit_site_crawls_site_checks_check CHECK (site_checks IS NULL OR jsonb_typeof(site_checks) = 'object' AND octet_length(site_checks::TEXT) <= 262144);

-- +goose Down
ALTER TABLE audit_site_crawls DROP COLUMN site_checks;
