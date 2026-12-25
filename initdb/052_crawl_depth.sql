-- +goose Up
-- Каталоги з посиланням лише на наступну сторінку списку глибші за десять рівнів.
ALTER TABLE audit_site_crawls DROP CONSTRAINT audit_site_crawls_max_depth_check,
    ADD CONSTRAINT audit_site_crawls_max_depth_check CHECK (max_depth BETWEEN 0 AND 100);
ALTER TABLE audit_site_nodes DROP CONSTRAINT audit_site_nodes_frontier_depth_check,
    ADD CONSTRAINT audit_site_nodes_frontier_depth_check CHECK (frontier_depth BETWEEN 0 AND 1100);
ALTER TABLE audit_site_variants DROP CONSTRAINT audit_site_variants_frontier_depth_check,
    ADD CONSTRAINT audit_site_variants_frontier_depth_check CHECK (frontier_depth BETWEEN 0 AND 1100);

-- +goose Down
-- Глибші аудити лишаються: обмеження діє лише для нових.
ALTER TABLE audit_site_variants DROP CONSTRAINT audit_site_variants_frontier_depth_check,
    ADD CONSTRAINT audit_site_variants_frontier_depth_check CHECK (frontier_depth BETWEEN 0 AND 1010) NOT VALID;
ALTER TABLE audit_site_nodes DROP CONSTRAINT audit_site_nodes_frontier_depth_check,
    ADD CONSTRAINT audit_site_nodes_frontier_depth_check CHECK (frontier_depth BETWEEN 0 AND 1010) NOT VALID;
ALTER TABLE audit_site_crawls DROP CONSTRAINT audit_site_crawls_max_depth_check,
    ADD CONSTRAINT audit_site_crawls_max_depth_check CHECK (max_depth BETWEEN 0 AND 10) NOT VALID;
