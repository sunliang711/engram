package migrations

import (
	"context"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"engram/internal/project"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestProjectNameUniquenessUpgrade ensures migration 017 disambiguates active names that collide
// case-insensitively instead of failing, using the same rule as project.DisambiguatedName.
func TestProjectNameUniquenessUpgrade(t *testing.T) {
	dsn := os.Getenv("ENGRAM_MIGRATION_TEST_DSN")
	if dsn == "" {
		t.Skip("ENGRAM_MIGRATION_TEST_DSN is required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `CREATE SCHEMA name_upgrade; SET LOCAL search_path = name_upgrade, public`); err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	for _, name := range names {
		if name >= "017_" {
			break
		}
		source, err := FS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(source)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}

	tenantA, tenantB := uuid.New(), uuid.New()
	for _, tid := range []uuid.UUID{tenantA, tenantB} {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants(id,name) VALUES($1,$2)`, tid, tid.String()); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	longName := strings.Repeat("L", project.MaxNameRunes)
	type seed struct {
		id      uuid.UUID
		tenant  uuid.UUID
		name    string
		status  string
		age     int
		wantNew bool
	}
	seeds := []seed{
		{uuid.New(), tenantA, "Demo", "active", 0, false},
		{uuid.New(), tenantA, " demo ", "active", 1, true},
		{uuid.New(), tenantA, "DEMO", "active", 2, true},
		{uuid.New(), tenantA, "demo", "disabled", 3, false},
		{uuid.New(), tenantB, "demo", "active", 4, false},
		{uuid.New(), tenantA, longName, "active", 5, false},
		{uuid.New(), tenantA, strings.ToLower(longName), "active", 6, true},
	}
	for _, s := range seeds {
		if _, err := tx.Exec(ctx, `INSERT INTO projects(id,tenant_id,name,status,created_at) VALUES($1,$2,$3,$4,$5)`,
			s.id, s.tenant, s.name, s.status, base.Add(time.Duration(s.age)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}

	source, err := FS.ReadFile("017_spaces_links_and_cross_project.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(source)); err != nil {
		t.Fatalf("migration 017 failed on colliding names: %v", err)
	}

	for _, s := range seeds {
		var got string
		if err := tx.QueryRow(ctx, `SELECT name FROM projects WHERE id = $1`, s.id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		want := s.name
		if s.wantNew {
			want = project.DisambiguatedName(s.name, s.id)
		}
		if got != want {
			t.Errorf("project %q (%s): got name %q, want %q", s.name, s.status, got, want)
		}
	}
}
