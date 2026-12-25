-- +goose Up
-- Неперевірені посилання рахуються один раз після обходу: інакше звіт і таблиця
-- сторінок щоразу перечитували б усі посилання сайту.
ALTER TABLE audit_site_nodes ADD COLUMN unchecked_internal_links INT
    CONSTRAINT audit_site_nodes_unchecked_internal_links_check CHECK (unchecked_internal_links >= 0);

-- +goose Down
ALTER TABLE audit_site_nodes DROP COLUMN unchecked_internal_links;
