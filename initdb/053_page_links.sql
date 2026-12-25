-- +goose Up
-- Меню великих сайтів містить понад 256 посилань.
ALTER TABLE audit_site_edges DROP CONSTRAINT audit_site_edges_ordinal_check,
    ADD CONSTRAINT audit_site_edges_ordinal_check CHECK (ordinal BETWEEN 1 AND 1000);

-- +goose Down
-- Довші списки посилань лишаються: обмеження діє лише для нових.
ALTER TABLE audit_site_edges DROP CONSTRAINT audit_site_edges_ordinal_check,
    ADD CONSTRAINT audit_site_edges_ordinal_check CHECK (ordinal BETWEEN 1 AND 256) NOT VALID;
