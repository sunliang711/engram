-- Former names of renamed projects and spaces. A former name keeps resolving to its project,
-- and no other project in the tenant may take it as a name or alias. Aliases compare
-- case-insensitively with surrounding whitespace ignored, like project names; uniqueness
-- between aliases and active project names is enforced under the tenant registration lock.

CREATE TABLE IF NOT EXISTS project_name_aliases (
    tenant_id UUID NOT NULL,
    project_id UUID NOT NULL,
    alias TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id) ON DELETE CASCADE,
    CHECK (btrim(alias) <> '')
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_project_name_aliases_tenant_alias_lower
    ON project_name_aliases (tenant_id, lower(btrim(alias)));

CREATE INDEX IF NOT EXISTS idx_project_name_aliases_project
    ON project_name_aliases (project_id);
