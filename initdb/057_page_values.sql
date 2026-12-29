-- +goose Up
-- Цінність сторінок: скільки кожна приносить із Google за звичайний місяць. Її рахує
-- інша програма. Вона належить сайту, тому діє і для наступних аудитів.
CREATE TABLE site_value_imports (
    site_key TEXT PRIMARY KEY CHECK (octet_length(site_key) BETWEEN 1 AND 300),
    basis TEXT NOT NULL CHECK (basis IN ('money', 'clicks')),
    currency TEXT NOT NULL DEFAULT '' CHECK (currency ~ '^([A-Z]{3})?$'),
    total DOUBLE PRECISION NOT NULL CHECK (total > 0),
    pages INT NOT NULL CHECK (pages > 0),
    imported_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK ((basis = 'money') = (currency <> ''))
);
CREATE TABLE site_page_values (
    site_key TEXT NOT NULL REFERENCES site_value_imports(site_key) ON DELETE CASCADE,
    page_key TEXT NOT NULL CHECK (octet_length(page_key) BETWEEN 1 AND 2000),
    value DOUBLE PRECISION NOT NULL CHECK (value >= 0),
    PRIMARY KEY (site_key, page_key)
);

-- +goose Down
DROP TABLE site_page_values;
DROP TABLE site_value_imports;
