-- Add space kind, description, tenant-scoped name uniqueness, project links,
-- and extended memory_discover index limits.

ALTER TABLE projects
    ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'repository',
    ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '';

ALTER TABLE projects DROP CONSTRAINT IF EXISTS projects_kind_check;
ALTER TABLE projects
    ADD CONSTRAINT projects_kind_check CHECK (kind IN ('repository', 'space'));

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'projects'::regclass
          AND conname = 'projects_tenant_id_id_key'
    ) THEN
        ALTER TABLE projects ADD CONSTRAINT projects_tenant_id_id_key UNIQUE (tenant_id, id);
    END IF;
END $$;

-- Active project names are unique per tenant, compared case-insensitively with surrounding
-- whitespace ignored. Names that collide under this rule keep the oldest project's name; the
-- others get the first 8 characters of their ID appended (the same rule the application uses
-- when importing colliding names), shortened so the result stays within 200 characters.
WITH ranked AS (
    SELECT id,
           row_number() OVER (
               PARTITION BY tenant_id, lower(btrim(name))
               ORDER BY created_at ASC, id ASC
           ) AS rn
    FROM projects
    WHERE status = 'active'
)
UPDATE projects p
SET name = left(btrim(p.name), 189) || ' (' || left(p.id::text, 8) || ')',
    updated_at = now()
FROM ranked r
WHERE p.id = r.id AND r.rn > 1;

CREATE UNIQUE INDEX IF NOT EXISTS idx_projects_tenant_active_name_lower
    ON projects (tenant_id, lower(btrim(name)))
    WHERE status = 'active';

CREATE TABLE IF NOT EXISTS project_links (
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    source_project_id UUID NOT NULL,
    target_project_id UUID NOT NULL,
    relation_note TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source_project_id, target_project_id),
    FOREIGN KEY (tenant_id, source_project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, target_project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE,
    CHECK (source_project_id <> target_project_id)
);

CREATE INDEX IF NOT EXISTS idx_project_links_tenant_source
    ON project_links (tenant_id, source_project_id);

CREATE INDEX IF NOT EXISTS idx_project_links_tenant_target
    ON project_links (tenant_id, target_project_id);

ALTER TABLE memory_index_settings
    ADD COLUMN IF NOT EXISTS discover_related_projects_limit INTEGER NOT NULL DEFAULT 10,
    ADD COLUMN IF NOT EXISTS discover_related_pinned_limit INTEGER NOT NULL DEFAULT 3,
    ADD COLUMN IF NOT EXISTS discover_global_spaces_limit INTEGER NOT NULL DEFAULT 20;

ALTER TABLE memory_index_settings DROP CONSTRAINT IF EXISTS memory_index_settings_discover_related_projects_limit_check;
ALTER TABLE memory_index_settings DROP CONSTRAINT IF EXISTS memory_index_settings_discover_related_pinned_limit_check;
ALTER TABLE memory_index_settings DROP CONSTRAINT IF EXISTS memory_index_settings_discover_global_spaces_limit_check;

ALTER TABLE memory_index_settings
    ADD CONSTRAINT memory_index_settings_discover_related_projects_limit_check CHECK (discover_related_projects_limit BETWEEN 0 AND 50),
    ADD CONSTRAINT memory_index_settings_discover_related_pinned_limit_check CHECK (discover_related_pinned_limit BETWEEN 0 AND 20),
    ADD CONSTRAINT memory_index_settings_discover_global_spaces_limit_check CHECK (discover_global_spaces_limit BETWEEN 0 AND 100);
