package admin

import (
	"context"
	"os"
	"testing"
	"time"

	"engram/internal/config"
	"engram/internal/db"
	"engram/internal/project"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// TestKnowledgeImportMatchesProjectNamesCaseInsensitively ensures a bundle project that differs
// only in case or surrounding whitespace merges into the existing project instead of colliding.
func TestKnowledgeImportMatchesProjectNamesCaseInsensitively(t *testing.T) {
	dsn := os.Getenv("ENGRAM_ADMIN_TEST_DSN")
	if dsn == "" {
		t.Skip("ENGRAM_ADMIN_TEST_DSN is required")
	}
	ctx := context.Background()
	cfg := config.Default()
	cfg.Database.DSN = dsn
	database, err := db.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	handler := &Handler{pool: database.Pool}

	target, existing := uuid.New(), uuid.New()
	t.Cleanup(func() {
		for _, statement := range []string{
			`DELETE FROM project_links WHERE tenant_id = $1`,
			`DELETE FROM project_name_aliases WHERE tenant_id = $1`,
			`DELETE FROM projects WHERE tenant_id = $1`,
			`DELETE FROM tenants WHERE id = $1`,
		} {
			if _, err := database.Pool.Exec(ctx, statement, target); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if _, err := database.Pool.Exec(ctx, `INSERT INTO tenants(id,name) VALUES($1,$2)`, target, "name-match-"+target.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO projects(id,tenant_id,name,kind) VALUES($1,$2,'Infra-Network','space')`, existing, target); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	srcTenant, srcSpace := uuid.New(), uuid.New()
	bundle := KnowledgeBundlePayload{
		Tenants: []snapshotTenant{{ID: srcTenant, Name: "source", Status: "active", CreatedAt: now}},
		Projects: []snapshotProject{
			{ID: srcSpace, TenantID: srcTenant, Name: " infra-network ", Kind: project.KindSpace, Status: "active", CreatedAt: now, UpdatedAt: now},
		},
	}
	counts, err := handler.importKnowledgeBundlePayload(ctx, bundle, KnowledgeImportOptions{TenantMode: "single", TargetTenantID: target})
	if err != nil {
		t.Fatalf("import bundle with case-different project name: %v", err)
	}
	if counts.ProjectsMatched != 1 || counts.ProjectsCreated != 0 {
		t.Fatalf("expected the bundle space to match the existing one: %+v", counts)
	}

	// A bundle project named after a former name merges into the renamed project, and the
	// bundle's own former names are imported unless another project already uses them.
	other := uuid.New()
	if _, err := database.Pool.Exec(ctx, `INSERT INTO projects(id,tenant_id,name,kind) VALUES($1,$2,'taken-elsewhere','space')`, other, target); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO project_name_aliases(tenant_id,project_id,alias) VALUES($1,$2,'old-infra')`, target, existing); err != nil {
		t.Fatal(err)
	}
	srcRenamed := uuid.New()
	bundle = KnowledgeBundlePayload{
		Tenants: []snapshotTenant{{ID: srcTenant, Name: "source", Status: "active", CreatedAt: now}},
		Projects: []snapshotProject{
			{ID: srcRenamed, TenantID: srcTenant, Name: "OLD-INFRA", Kind: project.KindSpace, Status: "active", CreatedAt: now, UpdatedAt: now},
		},
		ProjectAliases: []snapshotProjectAlias{
			{TenantID: srcTenant, ProjectID: srcRenamed, Alias: "ancient-infra", CreatedAt: now},
			{TenantID: srcTenant, ProjectID: srcRenamed, Alias: "Taken-Elsewhere", CreatedAt: now},
		},
	}
	counts, err = handler.importKnowledgeBundlePayload(ctx, bundle, KnowledgeImportOptions{TenantMode: "single", TargetTenantID: target})
	if err != nil {
		t.Fatalf("import bundle matching a former name: %v", err)
	}
	if counts.ProjectsMatched != 1 || counts.ProjectsCreated != 0 || counts.ProjectAliases != 1 {
		t.Fatalf("expected alias match and one imported alias: %+v", counts)
	}
	var aliasOwner uuid.UUID
	if err := database.Pool.QueryRow(ctx, `SELECT project_id FROM project_name_aliases WHERE tenant_id = $1 AND alias = 'ancient-infra'`, target).Scan(&aliasOwner); err != nil || aliasOwner != existing {
		t.Fatalf("bundle alias attached to %s (%v), want %s", aliasOwner, err, existing)
	}
	var total int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1`, target).Scan(&total); err != nil || total != 2 {
		t.Fatalf("imports must not create projects: got %d projects (%v), want the 2 seeded ones", total, err)
	}
}

// TestSnapshotImportDisambiguatesCollidingProjectNames restores a snapshot taken before names
// became case-insensitively unique; the oldest active project keeps its name.
func TestSnapshotImportDisambiguatesCollidingProjectNames(t *testing.T) {
	dsn := os.Getenv("ENGRAM_ADMIN_TEST_DSN")
	if dsn == "" {
		t.Skip("ENGRAM_ADMIN_TEST_DSN is required")
	}
	ctx := context.Background()
	cfg := config.Default()
	cfg.Database.DSN = dsn
	database, err := db.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	authMgr := NewAuthManager(database.Pool, "test-signing-key-at-least-32-bytes-long", time.Hour, false)
	handler := NewHandler(database.Pool, authMgr, nil, nil, zerolog.Nop())
	if preExisting, err := handler.targetHasBusinessData(ctx); err != nil {
		t.Fatal(err)
	} else if preExisting {
		t.Skip("skipping destructive snapshot import test against non-empty database")
	}
	t.Cleanup(func() {
		_, _ = database.Pool.Exec(ctx, `TRUNCATE TABLE idempotency_requests, memory_events, memory_revisions, memories, project_links, project_name_aliases, project_repositories, project_members, projects, api_tokens, tenant_members, principals, tenants RESTART IDENTITY CASCADE`)
		_, _ = database.Pool.Exec(ctx, `DELETE FROM audit_logs WHERE action LIKE 'migration.%'`)
	})

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	tid := uuid.New()
	oldest, newer, disabled := uuid.New(), uuid.New(), uuid.New()
	payload := SnapshotPayload{
		Tenants: []snapshotTenant{{ID: tid, Name: "default", Status: "active", CreatedAt: now}},
		Projects: []snapshotProject{
			{ID: oldest, TenantID: tid, Name: "Demo", Status: "active", CreatedAt: now, UpdatedAt: now},
			{ID: newer, TenantID: tid, Name: "demo", Status: "active", CreatedAt: now.Add(time.Hour), UpdatedAt: now},
			{ID: disabled, TenantID: tid, Name: "DEMO", Status: "disabled", CreatedAt: now.Add(2 * time.Hour), UpdatedAt: now},
		},
	}
	payload.ProjectAliases = []snapshotProjectAlias{{TenantID: tid, ProjectID: oldest, Alias: "Legacy Demo", CreatedAt: now}}
	if _, err := handler.importSnapshotPayload(ctx, payload, true); err != nil {
		t.Fatalf("import snapshot with colliding names: %v", err)
	}
	// Former names survive the restore and a later full export.
	exported, err := handler.exportSnapshotPayload(ctx, false)
	if err != nil {
		t.Fatalf("export snapshot: %v", err)
	}
	if len(exported.ProjectAliases) != 1 || exported.ProjectAliases[0].ProjectID != oldest || exported.ProjectAliases[0].Alias != "Legacy Demo" {
		t.Fatalf("project aliases not round-tripped: %+v", exported.ProjectAliases)
	}
	bundle, err := handler.exportKnowledgeBundlePayload(ctx, KnowledgeExportOptions{TenantIDs: []uuid.UUID{tid}})
	if err != nil {
		t.Fatalf("export knowledge bundle: %v", err)
	}
	if len(bundle.ProjectAliases) != 1 {
		t.Fatalf("knowledge bundle missing project aliases: %+v", bundle.ProjectAliases)
	}
	want := map[uuid.UUID]string{
		oldest:   "Demo",
		newer:    project.DisambiguatedName("demo", newer),
		disabled: "DEMO",
	}
	for id, name := range want {
		var got string
		if err := database.Pool.QueryRow(ctx, `SELECT name FROM projects WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != name {
			t.Errorf("project %s: got %q, want %q", id, got, name)
		}
	}
}
