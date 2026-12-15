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
