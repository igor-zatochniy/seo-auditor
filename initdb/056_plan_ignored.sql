-- +goose Up
-- Знахідку, яка для сайту не важлива, більше не показуємо в плані кожного аудиту.
ALTER TABLE site_plan_items DROP CONSTRAINT site_plan_items_state_check;
ALTER TABLE site_plan_items ADD CONSTRAINT site_plan_items_state_check
    CHECK (state IN ('todo', 'fixed', 'left', 'confirmed', 'unverified', 'ignored'));

-- Серйозні проблеми, яких у попередньому аудиті цього сайту не було: за ними
-- меню показує, де з'явилося нове. NULL — ще не порівняно.
ALTER TABLE audit_overviews ADD COLUMN fresh TEXT[];

-- +goose Down
ALTER TABLE audit_overviews DROP COLUMN fresh;
DELETE FROM site_plan_items WHERE state = 'ignored';
ALTER TABLE site_plan_items DROP CONSTRAINT site_plan_items_state_check;
ALTER TABLE site_plan_items ADD CONSTRAINT site_plan_items_state_check
    CHECK (state IN ('todo', 'fixed', 'left', 'confirmed', 'unverified'));
