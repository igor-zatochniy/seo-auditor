-- +goose Up
-- Підпис звіту для клієнта: хто робив аудит і як із ним зв'язатися. Один на програму.
CREATE TABLE report_author (
    only_one BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (only_one),
    name TEXT NOT NULL DEFAULT '' CHECK (char_length(name) <= 80),
    contact TEXT NOT NULL DEFAULT '' CHECK (char_length(contact) <= 120),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- +goose Down
DROP TABLE report_author;
