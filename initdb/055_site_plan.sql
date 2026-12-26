-- +goose Up
-- Готовий підсумок аудиту: оцінка, правки та карта сторінок. Його можна
-- перебудувати з результатів, тому inputs каже, з яких саме даних він зроблений.
CREATE TABLE audit_overviews (
    run_id UUID PRIMARY KEY REFERENCES audit_runs(id) ON DELETE CASCADE,
    site_key TEXT NOT NULL CHECK (octet_length(site_key) BETWEEN 1 AND 300),
    label TEXT NOT NULL,
    inputs TEXT NOT NULL,
    score DOUBLE PRECISION CHECK (score BETWEEN 0 AND 100),
    pages INT NOT NULL CHECK (pages >= 0),
    problems INT NOT NULL CHECK (problems >= 0),
    serious INT NOT NULL CHECK (serious >= 0),
    body JSONB NOT NULL,
    built_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX audit_overviews_site_idx ON audit_overviews(site_key);

-- План правок належить сайту, а не одному аудиту: наступна перевірка його продовжує.
CREATE TABLE site_plan_items (
    site_key TEXT NOT NULL,
    issue_id TEXT NOT NULL CHECK (issue_id ~ '^[a-z0-9_]+(-[a-z]+)?$'),
    state TEXT NOT NULL CHECK (state IN ('todo', 'fixed', 'left', 'confirmed', 'unverified')),
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 1000),
    pages INT NOT NULL DEFAULT 0 CHECK (pages >= 0),
    left_pages INT NOT NULL DEFAULT 0 CHECK (left_pages >= 0),
    reason TEXT NOT NULL DEFAULT '',
    taken_run_id UUID REFERENCES audit_runs(id) ON DELETE SET NULL,
    checked_run_id UUID REFERENCES audit_runs(id) ON DELETE SET NULL,
    taken_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    changed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (site_key, issue_id)
);

-- Повторна перевірка лише змінених сторінок доповнює підсумок основного аудиту.
CREATE TABLE audit_rechecks (
    run_id UUID PRIMARY KEY REFERENCES audit_runs(id) ON DELETE CASCADE,
    parent_run_id UUID NOT NULL REFERENCES audit_runs(id) ON DELETE CASCADE,
    issue_ids TEXT[] NOT NULL CHECK (cardinality(issue_ids) BETWEEN 1 AND 100),
    result JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX audit_rechecks_parent_idx ON audit_rechecks(parent_run_id, created_at);

-- +goose Down
DROP TABLE audit_rechecks;
DROP TABLE site_plan_items;
DROP TABLE audit_overviews;
