package memory_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"engram/internal/admin"
	"engram/internal/apperror"
	"engram/internal/auth"
	"engram/internal/config"
	"engram/internal/db"
	"engram/internal/exporter"
	"engram/internal/mcp"
	"engram/internal/memory"
	"engram/internal/notify"
	"engram/internal/observability"
	"engram/internal/project"
	"engram/internal/security"

	"github.com/google/uuid"
	"io"
	"mime/multipart"
)

type testEnv struct {
	ctx       context.Context
	cfg       config.Config
	database  *db.Database
	svc       *memory.Service
	adminAuth *admin.AuthManager
	mcpServer *httptest.Server
	cleanup   func()
}

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dsn := os.Getenv("ENGRAM_TEST_DSN")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@localhost:5432/engram_test?sslmode=disable"
	}

	ctx := context.Background()
	cfg := config.Default()
	cfg.Database.DSN = dsn
	cfg.Database.AutoMigrate = true
	cfg.Export.OutputDir = t.TempDir()

	database, err := db.Open(ctx, cfg.Database)
	if err != nil {
		t.Skipf("skipping postgres integration test (database unavailable at %s): %v", dsn, err)
	}

	// Clean all tables before test
	_, err = database.Pool.Exec(ctx, `
		TRUNCATE TABLE
			admin_accounts,
			idempotency_requests,
			memory_events,
			memory_revisions,
			memories,
			project_repositories,
			project_members,
			projects,
			api_tokens,
			tenant_members,
			principals,
			tenants
		RESTART IDENTITY CASCADE
	`)
	if err != nil {
		database.Close()
		t.Fatalf("truncate tables: %v", err)
	}
	// Index settings fall back to the built-in defaults without a stored row.
	if _, err := database.Pool.Exec(ctx, `DELETE FROM memory_index_settings`); err != nil {
		database.Close()
		t.Fatalf("reset index settings: %v", err)
	}

	log := observability.NewLogger("error", os.Stderr)
	authenticator, err := auth.NewAuthenticator(database.Pool, cfg.Auth)
	if err != nil {
		database.Close()
		t.Fatalf("new authenticator: %v", err)
	}
	signer := auth.NewTokenSigner(cfg.Server.ContextSignKey, cfg.Server.ContextTTL)
	rateLimiter := auth.NewRateLimiter(1000, 200)
	resolver := project.NewResolver(database.Pool)
	metrics := observability.NewMetrics()
	hub := notify.NewHub(database.Pool, signer, log)
	exp := exporter.NewExporter(database.Pool, cfg.Export, metrics, log)
	adminAuth := admin.NewAuthManager(database.Pool, cfg.Server.ContextSignKey, cfg.Server.ContextTTL, false)

	listenCtx, cancelListen := context.WithCancel(ctx)
	go hub.RunListenLoop(listenCtx)

	svc := memory.NewService(database.Pool, cfg, authenticator, signer, rateLimiter, resolver, hub, metrics, log)
	mcpSrv := mcp.NewServer(database, authenticator, signer, svc, hub, metrics, log)
	adminHandler := admin.NewHandler(database.Pool, adminAuth, svc, exp, log)
	adminHandler.RegisterRoutes(mcpSrv.Mux())

	httpSrv := httptest.NewServer(mcpSrv.Handler())

	return &testEnv{
		ctx:       ctx,
		cfg:       cfg,
		database:  database,
		svc:       svc,
		adminAuth: adminAuth,
		mcpServer: httpSrv,
		cleanup: func() {
			cancelListen()
			httpSrv.Close()
			database.Close()
		},
	}
}

func (e *testEnv) createTenantAndPrincipal(t *testing.T, tenantName, subject, tenantRole string) (uuid.UUID, uuid.UUID, string, context.Context) {
	t.Helper()
	tenantID := uuid.New()
	principalID := uuid.New()
	rawToken := "aim_test_" + uuid.NewString()

	_, err := e.database.Pool.Exec(e.ctx, `INSERT INTO tenants (id, name, status) VALUES ($1, $2, 'active')`, tenantID, tenantName)
	if err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	_, err = e.database.Pool.Exec(e.ctx, `
		INSERT INTO principals (id, identity_provider, subject, display_name, status)
		VALUES ($1, 'api_token', $2, $3, 'active')
	`, principalID, subject, subject)
	if err != nil {
		t.Fatalf("insert principal: %v", err)
	}
	_, err = e.database.Pool.Exec(e.ctx, `
		INSERT INTO tenant_members (tenant_id, principal_id, role)
		VALUES ($1, $2, $3)
	`, tenantID, principalID, tenantRole)
	if err != nil {
		t.Fatalf("insert tenant_member: %v", err)
	}
	_, err = e.database.Pool.Exec(e.ctx, `
		INSERT INTO api_tokens (id, token_hash, token_prefix, tenant_id, principal_id, name)
		VALUES ($1, $2, $3, $4, $5, 'test')
	`, uuid.New(), auth.HashToken(rawToken), rawToken[:12], tenantID, principalID)
	if err != nil {
		t.Fatalf("insert api_token: %v", err)
	}

	pCtx := auth.WithPrincipal(e.ctx, auth.Principal{
		TenantID:    tenantID,
		PrincipalID: principalID,
		TenantRole:  tenantRole,
		DisplayName: subject,
	})
	return tenantID, principalID, rawToken, pCtx
}

func (e *testEnv) registerProject(t *testing.T, tenantID uuid.UUID, name string, marker *uuid.UUID, remoteURL, wsPath string) uuid.UUID {
	t.Helper()
	projID := uuid.New()
	_, err := e.database.Pool.Exec(e.ctx, `
		INSERT INTO projects (id, tenant_id, name, marker, status)
		VALUES ($1, $2, $3, $4, 'active')
	`, projID, tenantID, name, marker)
	if err != nil {
		t.Fatalf("insert project: %v", err)
	}
	if remoteURL != "" {
		canon, err := project.NormalizeRemote(remoteURL)
		if err != nil {
			t.Fatalf("normalize remote: %v", err)
		}
		_, err = e.database.Pool.Exec(e.ctx, `
			INSERT INTO project_repositories (id, tenant_id, project_id, canonical_remote, workspace_path, is_primary)
			VALUES ($1, $2, $3, $4, $5, true)
		`, uuid.New(), tenantID, projID, canon, wsPath)
		if err != nil {
			t.Fatalf("insert project_repository: %v", err)
		}
	}
	return projID
}

func (e *testEnv) addProjectMember(t *testing.T, projectID, principalID uuid.UUID, role string) {
	t.Helper()
	_, err := e.database.Pool.Exec(e.ctx, `
		INSERT INTO project_members (project_id, principal_id, role)
		VALUES ($1, $2, $3)
		ON CONFLICT (project_id, principal_id) DO UPDATE SET role = EXCLUDED.role
	`, projectID, principalID, role)
	if err != nil {
		t.Fatalf("insert project_member: %v", err)
	}
}

// TestV1AcceptanceSuite verifies memory operations across isolated scopes and console management.
func TestV1AcceptanceSuite(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	// Setup Tenant A and Tenant B
	tenantA, userA, tokenA, ctxA := env.createTenantAndPrincipal(t, "Tenant-A", "alice", "global_writer")
	tenantB, userB, _, ctxB := env.createTenantAndPrincipal(t, "Tenant-B", "bob", "global_writer")

	// Register Project A1 (with SSH remote and alias) and Project A2 in Tenant A
	rootMarkerA1 := uuid.New()
	projA1 := env.registerProject(t, tenantA, "project-a1", &rootMarkerA1, "git@github.com:eagle/project-a.git", "")
	env.addProjectMember(t, projA1, userA, "writer")

	// Add an alias remote to Project A1
	_, err := env.database.Pool.Exec(env.ctx, `
		INSERT INTO project_repositories (id, tenant_id, project_id, canonical_remote, workspace_path, is_primary)
		VALUES ($1, $2, $3, 'gitlab.example.com/eagle/project-a-mirror', '', false)
	`, uuid.New(), tenantA, projA1)
	if err != nil {
		t.Fatalf("insert alias remote: %v", err)
	}

	// Register Monorepo subprojects under github.com/eagle/project-a:
	// - services/api (by remote + workspace_path)
	// - services/payment (by subproject marker)
	projMonoAPI := env.registerProject(t, tenantA, "mono-api", nil, "https://github.com/eagle/project-a.git", "services/api")
	env.addProjectMember(t, projMonoAPI, userA, "writer")

	subMarkerPayment := uuid.New()
	projMonoPayment := env.registerProject(t, tenantA, "mono-payment", &subMarkerPayment, "", "")
	env.addProjectMember(t, projMonoPayment, userA, "writer")

	// Register Project A2 in Tenant A
	projA2 := env.registerProject(t, tenantA, "project-a2", nil, "git@github.com:eagle/project-a2.git", "")
	env.addProjectMember(t, projA2, userA, "writer")

	// Register Project B1 in Tenant B
	markerB1 := uuid.New()
	projB1 := env.registerProject(t, tenantB, "project-b1", &markerB1, "git@github.com:tenantb/secret-repo.git", "")
	env.addProjectMember(t, projB1, userB, "writer")
	adminActor := uuid.New()
	if _, err := env.database.Pool.Exec(env.ctx, `INSERT INTO principals(id,identity_provider,subject,display_name) VALUES($1,'system_webui','admin','Console')`, adminActor); err != nil {
		t.Fatal(err)
	}

	// =========================================================================
	// Acceptance 6 & 7: Remote Normalization, Aliases, and Monorepo Precedence
	// =========================================================================
	t.Run("Acceptance_6_and_7_RemoteAliases_And_MonorepoPrecedence", func(t *testing.T) {
		// SSH, HTTPS, and alias resolve to projA1 when at root
		for _, remoteURL := range []string{
			"git@github.com:eagle/project-a.git",
			"https://github.com/eagle/project-a.git",
			"ssh://git@github.com/eagle/project-a.git",
			"https://gitlab.example.com/eagle/project-a-mirror.git",
		} {
			disc, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
				Remotes: []project.RemoteInput{{Name: "origin", URL: remoteURL}},
			})
			if err != nil {
				t.Fatalf("Discover(%s) failed: %v", remoteURL, err)
			}
			if disc.Project == nil || disc.Project.ID != projA1 {
				t.Fatalf("Discover(%s) resolved project %v, want %v", remoteURL, disc.Project, projA1)
			}
		}

		// Monorepo Rule 4: Git root Marker MUST NOT override more specific registered workspace_path ("services/api/v1")
		discAPI, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
			ProjectMarker: rootMarkerA1.String(),
			MarkerPath:    "", // found at Git root
			Remotes:       []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-a.git"}},
			WorkspacePath: "services/api/handlers",
		})
		if err != nil {
			t.Fatalf("Discover monorepo workspace_path failed: %v", err)
		}
		if discAPI.Project == nil || discAPI.Project.ID != projMonoAPI {
			t.Fatalf("expected monorepo subproject %v, got %v", projMonoAPI, discAPI.Project)
		}

		// Monorepo Rule 2: Subproject Marker ("services/payment") takes priority over Git root and repo
		discPay, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
			ProjectMarker: subMarkerPayment.String(),
			MarkerPath:    "services/payment",
			Remotes:       []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-a.git"}},
			WorkspacePath: "services/payment/internal",
		})
		if err != nil {
			t.Fatalf("Discover monorepo subproject marker failed: %v", err)
		}
		if discPay.Project == nil || discPay.Project.ID != projMonoPayment {
			t.Fatalf("expected monorepo payment project %v, got %v", projMonoPayment, discPay.Project)
		}

		// Absolute local path alone or with remotes must return INVALID_ARGUMENT (not silent global_only)
		_, err = env.svc.Discover(ctxA, memory.DiscoverRequest{
			WorkspacePath: "/Users/eagle/project-a",
		})
		assertAppErrorCode(t, err, apperror.CodeInvalidArgument)

		_, err = env.svc.Discover(ctxA, memory.DiscoverRequest{
			WorkspacePath: "/Users/eagle/project-a",
			Remotes:       []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-a.git"}},
		})
		assertAppErrorCode(t, err, apperror.CodeInvalidArgument)

		// Relative workspace_path without remotes or project_marker must require allow_global_only
		_, err = env.svc.Discover(ctxA, memory.DiscoverRequest{
			WorkspacePath: "services/api",
		})
		assertAppErrorCode(t, err, apperror.CodeInvalidArgument)

		// Empty DiscoverRequest (non-Git workspace) falls back to global_only
		discEmpty, err := env.svc.Discover(ctxA, memory.DiscoverRequest{})
		if err != nil {
			t.Fatalf("Discover empty request failed: %v", err)
		}
		if discEmpty.Mode != auth.ModeGlobalOnly {
			t.Fatalf("expected mode global_only for empty discover, got %q", discEmpty.Mode)
		}
	})

	// Discover contexts for Project A1, Project A2, and Project B1
	discA1, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
		Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-a.git"}},
	})
	if err != nil {
		t.Fatalf("discover A1: %v", err)
	}
	discA2, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
		Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-a2.git"}},
	})
	if err != nil {
		t.Fatalf("discover A2: %v", err)
	}
	discB1, err := env.svc.Discover(ctxB, memory.DiscoverRequest{
		Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:tenantb/secret-repo.git"}},
	})
	if err != nil {
		t.Fatalf("discover B1: %v", err)
	}

	// =========================================================================
	// Acceptance 1 & 5: Optimistic Locking Conflict & Idempotency
	// =========================================================================
	var memA1ID uuid.UUID
	t.Run("Acceptance_1_and_5_OptimisticLock_And_Idempotency", func(t *testing.T) {
		createReq := memory.CreateRequest{
			ProjectContext: discA1.ProjectContext,
			Scope:          "project",
			Category:       "architecture",
			Title:          "鉴权与分布式事务规范",
			Content:        "在微服务架构中，网关负责统一鉴权，核心账务使用幂等键与分布式锁保证一致性。",
			Tags:           []string{"auth", "transaction"},
			IsPinned:       true,
			SourceRefs: []security.SourceRef{
				{Type: "file", Ref: "DESIGN.md", Title: "Architecture Spec"},
			},
			IdempotencyKey: "idem-create-a1-1",
		}
		created1, err := env.svc.Create(ctxA, createReq, "req-1")
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		memA1ID = created1.Memory.ID

		// Repeat exact same request with same idempotency_key -> returns identical memory & version 1
		created2, err := env.svc.Create(ctxA, createReq, "req-2")
		if err != nil {
			t.Fatalf("Idempotent Create replay failed: %v", err)
		}
		if created2.Memory.ID != created1.Memory.ID || created2.Memory.Version != 1 {
			t.Fatalf("Idempotent replay mismatch: got %v v%d, want %v v1", created2.Memory.ID, created2.Memory.Version, created1.Memory.ID)
		}

		// Same idempotency_key with different content -> IDEMPOTENCY_CONFLICT
		conflictReq := createReq
		conflictReq.Content = "Different content body"
		_, err = env.svc.Create(ctxA, conflictReq, "req-3")
		assertAppErrorCode(t, err, apperror.CodeIdempotencyConflict)

		// Two concurrent Agents updating based on expected_version = 1: only 1 succeeds, the other gets VERSION_CONFLICT
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				newBody := "并发更新内容-" + string(rune('A'+idx)) + "：包含鉴权、幂等与分布式锁说明。"
				_, errs[idx] = env.svc.Update(ctxA, memory.UpdateRequest{
					ProjectContext:  discA1.ProjectContext,
					MemoryID:        memA1ID.String(),
					ExpectedVersion: 1,
					Patch: memory.MemoryPatch{
						Content: &newBody,
					},
					IdempotencyKey: "concurrent-update-" + uuid.NewString(),
				}, "req-conc")
			}(i)
		}
		wg.Wait()

		successCount := 0
		conflictCount := 0
		for _, e := range errs {
			if e == nil {
				successCount++
			} else {
				var appErr *apperror.Error
				if errors.As(e, &appErr) && appErr.Code == apperror.CodeVersionConflict {
					conflictCount++
				} else {
					t.Fatalf("unexpected error in concurrent update: %v", e)
				}
			}
		}
		if successCount != 1 || conflictCount != 1 {
			t.Fatalf("expected 1 success and 1 VERSION_CONFLICT, got success=%d conflict=%d", successCount, conflictCount)
		}
	})

	// =========================================================================
	// Acceptance 3 & 4: Project Scope Isolation & Cross-Tenant Anti-Probing
	// =========================================================================
	t.Run("Acceptance_3_and_4_ProjectAndTenantIsolation", func(t *testing.T) {
		// Create a memory in Project A2 and Project B1
		memA2, err := env.svc.Create(ctxA, memory.CreateRequest{
			ProjectContext: discA2.ProjectContext,
			Scope:          "project",
			Category:       "ops",
			Title:          "Project A2 Secret Deployment",
			Content:        "Only visible inside Project A2.",
			IdempotencyKey: "create-a2-1",
		}, "req-a2")
		if err != nil {
			t.Fatalf("create A2 memory: %v", err)
		}

		memB1, err := env.svc.Create(ctxB, memory.CreateRequest{
			ProjectContext: discB1.ProjectContext,
			Scope:          "project",
			Category:       "security",
			Title:          "Tenant B Confidential Architecture",
			Content:        "Strictly confidential to Tenant B.",
			IdempotencyKey: "create-b1-1",
		}, "req-b1")
		if err != nil {
			t.Fatalf("create B1 memory: %v", err)
		}

		// Project A1 query cannot see Project A2's memory or Tenant B's memory
		qRes, err := env.svc.Query(ctxA, memory.QueryRequest{
			ProjectContext: discA1.ProjectContext,
			Scopes:         []string{"global", "project"},
		})
		if err != nil {
			t.Fatalf("query A1: %v", err)
		}
		for _, item := range qRes.Items {
			if item.ID == memA2.Memory.ID || item.ID == memB1.Memory.ID {
				t.Fatalf("Project A1 query leaked unauthorized memory %v", item.ID)
			}
		}

		// Project A1 can Read Project A2's memory directly because userA is an authorized member of Project A2,
		// but cannot Update it from Project A1's context, and cannot Read Tenant B's memory (no existence leak).
		crossRead, err := env.svc.Read(ctxA, memory.ReadRequest{
			ProjectContext: discA1.ProjectContext,
			MemoryID:       memA2.Memory.ID.String(),
		})
		if err != nil || crossRead.Memory.ID != memA2.Memory.ID || crossRead.Memory.ProjectName != "project-a2" {
			t.Fatalf("expected authorized cross-project read of A2 memory, got %+v err=%v", crossRead, err)
		}

		crossTitle := "Cross-project write denied"
		_, err = env.svc.Update(ctxA, memory.UpdateRequest{
			ProjectContext:  discA1.ProjectContext,
			MemoryID:        memA2.Memory.ID.String(),
			ExpectedVersion: 1,
			Patch:           memory.MemoryPatch{Title: &crossTitle},
			IdempotencyKey:  "probe-a2-write",
		}, "req-probe-a2")
		assertAppErrorCode(t, err, apperror.CodeMemoryNotFound)

		_, err = env.svc.Read(ctxA, memory.ReadRequest{
			ProjectContext: discA1.ProjectContext,
			MemoryID:       memB1.Memory.ID.String(),
		})
		assertAppErrorCode(t, err, apperror.CodeMemoryNotFound)

		newTitle := "Probe Update"
		_, err = env.svc.Update(ctxA, memory.UpdateRequest{
			ProjectContext:  discA1.ProjectContext,
			MemoryID:        memB1.Memory.ID.String(),
			ExpectedVersion: 1,
			Patch:           memory.MemoryPatch{Title: &newTitle},
			IdempotencyKey:  "probe-b1",
		}, "req-probe")
		assertAppErrorCode(t, err, apperror.CodeMemoryNotFound)

		// Tenant A probing Tenant B's project remote or marker -> PROJECT_NOT_REGISTERED
		_, err = env.svc.Discover(ctxA, memory.DiscoverRequest{
			ProjectMarker: markerB1.String(),
			Remotes:       []project.RemoteInput{{Name: "origin", URL: "git@github.com:tenantb/secret-repo.git"}},
		})
		assertAppErrorCode(t, err, apperror.CodeProjectNotRegistered)
		_ = projB1
	})

	// =========================================================================
	// Acceptance 8: 1-char, 2-char, and Longer Chinese & English FTS Search
	// =========================================================================
	t.Run("Acceptance_8_ChineseAndEnglishSearch", func(t *testing.T) {
		for _, kw := range []string{"锁", "鉴权", "幂等", "分布式"} {
			res, err := env.svc.Query(ctxA, memory.QueryRequest{
				ProjectContext: discA1.ProjectContext,
				Query:          kw,
			})
			if err != nil {
				t.Fatalf("search(%q) failed: %v", kw, err)
			}
			if len(res.Items) == 0 || res.Items[0].ID != memA1ID {
				t.Fatalf("search(%q) did not match expected memory %v; got %+v", kw, memA1ID, res.Items)
			}
		}
	})

	// =========================================================================
	// Acceptance 2, 12, 13: Event Ordering, Changes Feed, Promote, Delete & Restore
	// =========================================================================
	t.Run("Acceptance_2_12_13_Changes_Promote_Delete_Restore", func(t *testing.T) {
		// Record initial cursor from empty string
		initChanges, err := env.svc.Changes(ctxA, memory.ChangesRequest{
			ProjectContext: discA1.ProjectContext,
			Cursor:         "",
		})
		if err != nil {
			t.Fatalf("initial changes failed: %v", err)
		}
		cursor := initChanges.NextCursor

		// Promote memA1ID (version 2 after concurrent update) to Global Memory
		promoted, err := env.svc.Promote(ctxA, memory.PromoteRequest{
			ProjectContext:  discA1.ProjectContext,
			MemoryID:        memA1ID.String(),
			ExpectedVersion: 2,
			IdempotencyKey:  "promote-a1-1",
		}, "req-promote")
		if err != nil {
			t.Fatalf("Promote failed: %v", err)
		}
		if promoted.Memory.Scope != "global" || promoted.Memory.SourceMemoryID == nil || *promoted.Memory.SourceMemoryID != memA1ID {
			t.Fatalf("unexpected promoted memory: %+v", promoted.Memory)
		}
		// Original project memory must NOT be flagged as duplicate candidate of the new global memory
		if len(promoted.DuplicateCandidates) != 0 {
			t.Fatalf("expected 0 duplicate candidates on first promote, got %v", promoted.DuplicateCandidates)
		}

		// Soft-delete memA1ID (expected_version = 2)
		delRes, err := env.svc.Delete(ctxA, memory.DeleteRequest{
			ProjectContext:  discA1.ProjectContext,
			MemoryID:        memA1ID.String(),
			ExpectedVersion: 2,
			IdempotencyKey:  "delete-a1-1",
		}, "req-delete")
		if err != nil {
			t.Fatalf("Delete failed: %v", err)
		}
		if delRes.Version != 3 {
			t.Fatalf("expected deleted version 3, got %d", delRes.Version)
		}

		// Reading latest version of deleted memory returns MEMORY_NOT_FOUND, but reading version=2 works!
		_, err = env.svc.Read(ctxA, memory.ReadRequest{
			ProjectContext: discA1.ProjectContext,
			MemoryID:       memA1ID.String(),
		})
		assertAppErrorCode(t, err, apperror.CodeMemoryNotFound)

		v2 := int64(2)
		histRead, err := env.svc.Read(ctxA, memory.ReadRequest{
			ProjectContext: discA1.ProjectContext,
			MemoryID:       memA1ID.String(),
			Version:        &v2,
		})
		if err != nil || histRead.Memory.Version != 2 {
			t.Fatalf("expected historical read version 2 to succeed, got err=%v", err)
		}

		// Management Restore (expected_version = 3 -> version = 4)
		restored, err := env.svc.Restore(env.ctx, memory.RestoreRequest{
			TenantID:        tenantA,
			ActorID:         adminActor,
			MemoryID:        memA1ID,
			ExpectedVersion: 3,
			RequestID:       "req-restore",
		})
		if err != nil {
			t.Fatalf("Restore failed: %v", err)
		}
		if restored.Version != 4 || restored.DeletedAt != nil {
			t.Fatalf("expected restored version 4 with nil DeletedAt, got %+v", restored)
		}

		// Management console pin, soft delete, and restore keep versions, revisions, and state consistent.
		wasPinned := restored.IsPinned
		pinned, err := env.svc.AdminSetPinned(env.ctx, memory.AdminPinRequest{TenantID: tenantA, ActorID: adminActor, MemoryID: memA1ID, ExpectedVersion: 4, IsPinned: !wasPinned})
		if err != nil || pinned.IsPinned == wasPinned || pinned.Version != 5 {
			t.Fatalf("AdminSetPinned: %+v err=%v", pinned, err)
		}
		_, err = env.svc.AdminSetPinned(env.ctx, memory.AdminPinRequest{TenantID: tenantA, ActorID: adminActor, MemoryID: memA1ID, ExpectedVersion: 4, IsPinned: wasPinned})
		assertAppErrorCode(t, err, apperror.CodeVersionConflict)
		deleted, err := env.svc.AdminDelete(env.ctx, memory.AdminDeleteRequest{TenantID: tenantA, ActorID: adminActor, MemoryID: memA1ID, ExpectedVersion: 5})
		if err != nil || deleted.DeletedAt == nil || deleted.Version != 6 || deleted.IsPinned == wasPinned {
			t.Fatalf("AdminDelete: %+v err=%v", deleted, err)
		}
		_, err = env.svc.AdminDelete(env.ctx, memory.AdminDeleteRequest{TenantID: tenantA, ActorID: adminActor, MemoryID: memA1ID, ExpectedVersion: 6})
		assertAppErrorCode(t, err, apperror.CodeInvalidArgument)
		if restored, err = env.svc.Restore(env.ctx, memory.RestoreRequest{TenantID: tenantA, ActorID: adminActor, MemoryID: memA1ID, ExpectedVersion: 6}); err != nil || restored.Version != 7 {
			t.Fatalf("Restore after AdminDelete: %+v err=%v", restored, err)
		}
		var revisionOps []string
		rows, err := env.database.Pool.Query(env.ctx, `SELECT operation FROM memory_revisions WHERE memory_id = $1 AND version > 4 ORDER BY version`, memA1ID)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var op string
			if err := rows.Scan(&op); err != nil {
				t.Fatal(err)
			}
			revisionOps = append(revisionOps, op)
		}
		rows.Close()
		if strings.Join(revisionOps, ",") != "update,delete,restore" {
			t.Fatalf("admin revision operations = %v", revisionOps)
		}

		// Pull incremental changes from cursor -> must contain promote, delete, and restore in strict monotonic order
		delta, err := env.svc.Changes(ctxA, memory.ChangesRequest{
			ProjectContext: discA1.ProjectContext,
			Cursor:         cursor,
		})
		if err != nil {
			t.Fatalf("Changes delta failed: %v", err)
		}
		if len(delta.Events) != 6 {
			t.Fatalf("expected 6 delta events (promote, delete, restore, update, delete, restore), got %d: %+v", len(delta.Events), delta.Events)
		}
		wantOps := []string{"promote", "delete", "restore", "update", "delete", "restore"}
		for i, wantOp := range wantOps {
			if delta.Events[i].Operation != wantOp {
				t.Fatalf("event[%d] operation = %s, want %s", i, delta.Events[i].Operation, wantOp)
			}
			if i > 0 && delta.Events[i].Revision <= delta.Events[i-1].Revision {
				t.Fatalf("events not strictly increasing: %d <= %d", delta.Events[i].Revision, delta.Events[i-1].Revision)
			}
		}

		// Concurrent writers with incremental cursor polling must never miss any event (Acceptance 2)
		pollCursor := delta.NextCursor
		const workers = 8
		var wg sync.WaitGroup
		createdIDs := make(map[uuid.UUID]bool)
		var mu sync.Mutex

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				res, cErr := env.svc.Create(ctxA, memory.CreateRequest{
					ProjectContext: discA1.ProjectContext,
					Scope:          "project",
					Category:       "concurrency",
					Title:          "Concurrent Event Ordering Test",
					Content:        "Testing advisory lock event serialization.",
					IdempotencyKey: "conc-event-" + uuid.NewString(),
				}, "req-ce")
				if cErr != nil {
					t.Errorf("concurrent create error: %v", cErr)
					return
				}
				mu.Lock()
				createdIDs[res.Memory.ID] = true
				mu.Unlock()
			}(w)
		}

		// Poll changes concurrently while transactions are committing
		seenInFeed := make(map[uuid.UUID]bool)
		donePolling := make(chan struct{})
		go func() {
			defer close(donePolling)
			for i := 0; i < 20; i++ {
				chRes, cErr := env.svc.Changes(ctxA, memory.ChangesRequest{
					ProjectContext: discA1.ProjectContext,
					Cursor:         pollCursor,
					Limit:          2,
				})
				if cErr == nil {
					for _, ev := range chRes.Events {
						seenInFeed[ev.MemoryID] = true
					}
					pollCursor = chRes.NextCursor
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()

		wg.Wait()
		<-donePolling

		// Drain any remaining events after workers complete
		for {
			chRes, err := env.svc.Changes(ctxA, memory.ChangesRequest{
				ProjectContext: discA1.ProjectContext,
				Cursor:         pollCursor,
				Limit:          10,
			})
			if err != nil {
				t.Fatalf("final drain changes: %v", err)
			}
			for _, ev := range chRes.Events {
				seenInFeed[ev.MemoryID] = true
			}
			pollCursor = chRes.NextCursor
			if !chRes.HasMore {
				break
			}
		}

		for id := range createdIDs {
			if !seenInFeed[id] {
				t.Fatalf("missed event for concurrently committed memory %v!", id)
			}
		}
	})

	// =========================================================================
	// Acceptance 9 & 10: Tenant-Isolated Deterministic Markdown Export
	// =========================================================================
	t.Run("Acceptance_9_and_10_MarkdownExport", func(t *testing.T) {
		log := observability.NewLogger("error", os.Stderr)
		metrics := observability.NewMetrics()
		exp := exporter.NewExporter(env.database.Pool, env.cfg.Export, metrics, log)

		count1, err := exp.ExportAll(env.ctx)
		if err != nil || count1 == 0 {
			t.Fatalf("ExportAll failed: count=%d err=%v", count1, err)
		}

		expectedPath := filepath.Join(env.cfg.Export.OutputDir, "tenants", tenantA.String(), "projects", projA1.String(), memA1ID.String()+".md")
		bytes1, err := os.ReadFile(expectedPath)
		if err != nil {
			t.Fatalf("expected exported markdown file at %s: %v", expectedPath, err)
		}

		// Repeat export -> byte-for-byte identical
		_, err = exp.ExportAll(env.ctx)
		if err != nil {
			t.Fatalf("second ExportAll failed: %v", err)
		}
		bytes2, err := os.ReadFile(expectedPath)
		if err != nil || !bytes.Equal(bytes1, bytes2) {
			t.Fatalf("deterministic export check failed")
		}
	})

	// =========================================================================
	// End-to-End MCP Streamable HTTP Transport Check
	// =========================================================================
	t.Run("MCP_StreamableHTTP_EndToEnd", func(t *testing.T) {
		rpcBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "memory_discover",
				"arguments": map[string]any{
					"remotes": []map[string]string{
						{"name": "origin", "url": "git@github.com:eagle/project-a.git"},
					},
				},
			},
		})
		req, err := http.NewRequest(http.MethodPost, env.mcpServer.URL+"/mcp", bytes.NewReader(rpcBody))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+tokenA)
		req.Header.Set("Content-Type", "application/json")

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do mcp http request: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected HTTP 200, got %d", resp.StatusCode)
		}
		var out struct {
			Result map[string]json.RawMessage `json:"result"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode mcp response: %v", err)
		}
		if _, hasStructured := out.Result["structuredContent"]; hasStructured {
			t.Fatalf("expected structuredContent to be omitted to avoid duplicate payload, got %s", string(out.Result["structuredContent"]))
		}
		var resultPayload struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		rawResult, _ := json.Marshal(out.Result)
		if err := json.Unmarshal(rawResult, &resultPayload); err != nil {
			t.Fatalf("unmarshal mcp result: %v", err)
		}
		if resultPayload.IsError || len(resultPayload.Content) != 1 || resultPayload.Content[0].Type != "text" {
			t.Fatalf("unexpected mcp discover result: %+v", resultPayload)
		}
		var discResp memory.DiscoverResponse
		if err := json.Unmarshal([]byte(resultPayload.Content[0].Text), &discResp); err != nil {
			t.Fatalf("unmarshal content text: %v", err)
		}
		if discResp.ProjectContext == "" {
			t.Fatalf("expected non-empty project_context in discover response: %+v", discResp)
		}
	})

	// =========================================================================
	// Web UI Admin Bootstrap, Forced Password Change, RESET_ADMIN, & Quickstart
	// =========================================================================
	t.Run("WebUI_Bootstrap_ResetAdmin_And_Quickstart", func(t *testing.T) {
		var buf bytes.Buffer
		tempPass1, err := env.adminAuth.Bootstrap(env.ctx, &buf)
		if err != nil || tempPass1 == "" {
			t.Fatalf("expected first-boot temporary password, got %q err=%v", tempPass1, err)
		}

		// Second startup without RESET_ADMIN must not regenerate password
		tempPassAgain, err := env.adminAuth.Bootstrap(env.ctx, &buf)
		if err != nil || tempPassAgain != "" {
			t.Fatalf("expected empty password on second boot without RESET_ADMIN, got %q err=%v", tempPassAgain, err)
		}

		// Login with temporary password -> must_change_password == true
		sessToken, state, err := env.adminAuth.Login(env.ctx, "admin", tempPass1)
		if err != nil || !state.Authenticated || !state.MustChangePassword {
			t.Fatalf("expected authenticated with must_change_password=true, got %+v err=%v", state, err)
		}

		// Accessing management endpoint before changing password must return 403 Forbidden
		req, _ := http.NewRequest(http.MethodGet, env.mcpServer.URL+"/api/admin/overview", nil)
		req.Header.Set("Authorization", "Bearer "+sessToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request overview: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden before password change, got %d", resp.StatusCode)
		}

		// Change password in Web UI
		changeBody, _ := json.Marshal(map[string]string{"new_password": "StrongAdminPassword2026!"})
		changeReq, _ := http.NewRequest(http.MethodPost, env.mcpServer.URL+"/api/admin/change-password", bytes.NewReader(changeBody))
		changeReq.Header.Set("Authorization", "Bearer "+sessToken)
		changeReq.Header.Set("Content-Type", "application/json")
		changeResp, err := http.DefaultClient.Do(changeReq)
		if err != nil {
			t.Fatalf("change password request: %v", err)
		}
		var newSessCookie string
		for _, c := range changeResp.Cookies() {
			if c.Name == admin.SessionCookieName {
				newSessCookie = c.Value
			}
		}
		changeResp.Body.Close()
		if changeResp.StatusCode != http.StatusOK || newSessCookie == "" {
			t.Fatalf("expected 200 OK and new session cookie, got status=%d", changeResp.StatusCode)
		}

		// Old temporary password must no longer work
		if _, _, err := env.adminAuth.Login(env.ctx, "admin", tempPass1); err == nil {
			t.Fatalf("expected old temporary password to be rejected after password change")
		}

		// Voluntary password change without current_password must be rejected (401 Unauthenticated)
		volBadBody, _ := json.Marshal(map[string]string{"new_password": "AnotherPassword2026!"})
		volBadReq, _ := http.NewRequest(http.MethodPost, env.mcpServer.URL+"/api/admin/change-password", bytes.NewReader(volBadBody))
		volBadReq.Header.Set("Authorization", "Bearer "+newSessCookie)
		volBadReq.Header.Set("Content-Type", "application/json")
		volBadResp, err := http.DefaultClient.Do(volBadReq)
		if err != nil {
			t.Fatalf("voluntary bad change password request: %v", err)
		}
		volBadResp.Body.Close()
		if volBadResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized when changing password without current_password, got %d", volBadResp.StatusCode)
		}

		// Passing a change-feed cursor (cur_...) into memory_query must return INVALID_ARGUMENT
		badCur := discA1.LatestCursor
		_, err = env.svc.Query(ctxA, memory.QueryRequest{
			ProjectContext: discA1.ProjectContext,
			Cursor:         &badCur,
		})
		assertAppErrorCode(t, err, apperror.CodeInvalidArgument)

		// Keyset pagination in memory_query returns qcur_... and advances without overlap
		page1, err := env.svc.Query(ctxA, memory.QueryRequest{
			ProjectContext: discA1.ProjectContext,
			Limit:          2,
		})
		if err != nil || page1.NextCursor == nil {
			t.Fatalf("expected page1 with NextCursor, got err=%v", err)
		}
		page2, err := env.svc.Query(ctxA, memory.QueryRequest{
			ProjectContext: discA1.ProjectContext,
			Cursor:         page1.NextCursor,
			Limit:          2,
		})
		if err != nil || len(page2.Items) == 0 {
			t.Fatalf("expected page2 items, got err=%v", err)
		}
		if page1.Items[0].ID == page2.Items[0].ID {
			t.Fatalf("pagination returned duplicate item %v across page1 and page2", page1.Items[0].ID)
		}

		// Quickstart via Web UI with new session
		qsBody, _ := json.Marshal(map[string]string{
			"tenant_name":            "webui-tenant",
			"principal_subject":      "webui-agent",
			"principal_display_name": "WebUI Agent",
			"tenant_role":            "global_writer",
			"project_name":           "webui-project",
			"remote_url":             "git@github.com:eagle/webui-project.git",
		})
		qsReq, _ := http.NewRequest(http.MethodPost, env.mcpServer.URL+"/api/admin/quickstart", bytes.NewReader(qsBody))
		qsReq.Header.Set("Authorization", "Bearer "+newSessCookie)
		qsReq.Header.Set("Content-Type", "application/json")
		qsResp, err := http.DefaultClient.Do(qsReq)
		if err != nil {
			t.Fatalf("quickstart request: %v", err)
		}
		var qsOut struct {
			TokenID     string `json:"token_id"`
			Token       string `json:"token"`
			TenantID    string `json:"tenant_id"`
			PrincipalID string `json:"principal_id"`
			ProjectID   string `json:"project_id"`
		}
		_ = json.NewDecoder(qsResp.Body).Decode(&qsOut)
		qsResp.Body.Close()
		if qsResp.StatusCode != http.StatusOK || qsOut.Token == "" || qsOut.TokenID == "" {
			t.Fatalf("expected quickstart 200 OK with token and token_id, got status=%d", qsResp.StatusCode)
		}

		// Admin can repeatedly reveal the sealed token
		revBody, _ := json.Marshal(map[string]string{"id": qsOut.TokenID})
		revReq, _ := http.NewRequest(http.MethodPost, env.mcpServer.URL+"/api/admin/tokens/reveal", bytes.NewReader(revBody))
		revReq.Header.Set("Authorization", "Bearer "+newSessCookie)
		revReq.Header.Set("Content-Type", "application/json")
		revResp, err := http.DefaultClient.Do(revReq)
		if err != nil {
			t.Fatalf("reveal token request: %v", err)
		}
		var revOut struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(revResp.Body).Decode(&revOut)
		revResp.Body.Close()
		if revResp.StatusCode != http.StatusOK || revOut.Token != qsOut.Token {
			t.Fatalf("expected revealed token %q, got status=%d token=%q", qsOut.Token, revResp.StatusCode, revOut.Token)
		}

		// Bulk purge: the backup archive and the purge must cover exactly the same memory versions.
		for i, scope := range []string{"project", "project", "global"} {
			var projectID any
			if scope == "project" {
				projectID = qsOut.ProjectID
			}
			if _, err := env.database.Pool.Exec(env.ctx, `
				INSERT INTO memories (id, tenant_id, scope, project_id, category, title, content_md, content_hash, created_by, updated_by)
				VALUES (gen_random_uuid(), $1, $2, $3, 'note', $4, 'purge fixture body', 'purge-fixture', $5, $5)
			`, qsOut.TenantID, scope, projectID, fmt.Sprintf("purge fixture %d", i), qsOut.PrincipalID); err != nil {
				t.Fatalf("insert purge fixture: %v", err)
			}
		}
		adminPost := func(path string, body any) *http.Response {
			t.Helper()
			payload, _ := json.Marshal(body)
			req, _ := http.NewRequest(http.MethodPost, env.mcpServer.URL+path, bytes.NewReader(payload))
			req.Header.Set("Authorization", "Bearer "+newSessCookie)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST %s: %v", path, err)
			}
			return resp
		}
		backupScope := func(body map[string]string, wantCount string) (string, []string) {
			t.Helper()
			resp := adminPost("/api/admin/memories/purge/backup", body)
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Purge-Count") != wantCount || resp.Header.Get("X-Purge-Token") == "" {
				t.Fatalf("purge backup: status=%d count=%q body=%s", resp.StatusCode, resp.Header.Get("X-Purge-Count"), data)
			}
			zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatalf("read purge backup zip: %v", err)
			}
			var names []string
			for _, f := range zr.File {
				names = append(names, f.Name)
			}
			return resp.Header.Get("X-Purge-Token"), names
		}
		backup := func() (string, []string) {
			t.Helper()
			return backupScope(map[string]string{"tenant_id": qsOut.TenantID, "scope": "project", "project_id": qsOut.ProjectID}, "2")
		}
		purge := func(token string) int {
			t.Helper()
			resp := adminPost("/api/admin/memories/purge", map[string]string{"purge_token": token})
			defer resp.Body.Close()
			var out struct {
				Purged int `json:"purged"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&out)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("purge status=%d", resp.StatusCode)
			}
			return out.Purged
		}
		token, names := backup()
		if len(names) != 3 || names[0] != "manifest.json" {
			t.Fatalf("purge backup entries = %v", names)
		}
		// A memory changed after the backup blocks the purge so nothing unbacked-up is removed.
		if _, err := env.database.Pool.Exec(env.ctx, `UPDATE memories SET version = version + 1 WHERE tenant_id = $1 AND title = 'purge fixture 0'`, qsOut.TenantID); err != nil {
			t.Fatal(err)
		}
		if resp := adminPost("/api/admin/memories/purge", map[string]string{"purge_token": token}); resp.StatusCode != http.StatusConflict {
			t.Fatalf("stale purge status=%d, want 409", resp.StatusCode)
		}
		token, _ = backup()
		purgeResp := adminPost("/api/admin/memories/purge", map[string]string{"purge_token": token})
		var purgeOut struct {
			Purged int `json:"purged"`
		}
		_ = json.NewDecoder(purgeResp.Body).Decode(&purgeOut)
		purgeResp.Body.Close()
		if purgeResp.StatusCode != http.StatusOK || purgeOut.Purged != 2 {
			t.Fatalf("purge status=%d purged=%d", purgeResp.StatusCode, purgeOut.Purged)
		}
		var activeProject, activeGlobal, deleteRevisions int
		if err := env.database.Pool.QueryRow(env.ctx, `
			SELECT count(*) FILTER (WHERE scope = 'project' AND deleted_at IS NULL),
			       count(*) FILTER (WHERE scope = 'global' AND deleted_at IS NULL),
			       (SELECT count(*) FROM memory_revisions r JOIN memories m ON m.id = r.memory_id WHERE m.tenant_id = $1 AND r.operation = 'delete')
			FROM memories WHERE tenant_id = $1 AND title LIKE 'purge fixture %'
		`, qsOut.TenantID).Scan(&activeProject, &activeGlobal, &deleteRevisions); err != nil {
			t.Fatal(err)
		}
		if activeProject != 0 || activeGlobal != 1 || deleteRevisions != 2 {
			t.Fatalf("after purge: project=%d global=%d delete revisions=%d", activeProject, activeGlobal, deleteRevisions)
		}
		if resp := adminPost("/api/admin/memories/purge", map[string]string{"purge_token": token}); resp.StatusCode != http.StatusConflict {
			t.Fatalf("replayed purge status=%d, want 409", resp.StatusCode)
		}

		// Emptying the project's recycle bin removes rows and snapshots but keeps change events.
		var purgedIDs []uuid.UUID
		idRows, err := env.database.Pool.Query(env.ctx, `SELECT id FROM memories WHERE tenant_id = $1 AND scope = 'project' AND title LIKE 'purge fixture %'`, qsOut.TenantID)
		if err != nil {
			t.Fatal(err)
		}
		for idRows.Next() {
			var id uuid.UUID
			_ = idRows.Scan(&id)
			purgedIDs = append(purgedIDs, id)
		}
		idRows.Close()
		trashToken, _ := backupScope(map[string]string{"tenant_id": qsOut.TenantID, "scope": "project", "project_id": qsOut.ProjectID, "mode": "trash"}, "2")
		if n := purge(trashToken); n != 2 {
			t.Fatalf("trash purge removed %d, want 2", n)
		}
		var leftRows, leftRevisions, keptEvents int
		if err := env.database.Pool.QueryRow(env.ctx, `
			SELECT (SELECT count(*) FROM memories WHERE id = ANY($1)),
			       (SELECT count(*) FROM memory_revisions WHERE memory_id = ANY($1)),
			       (SELECT count(*) FROM memory_events WHERE memory_id = ANY($1))
		`, purgedIDs).Scan(&leftRows, &leftRevisions, &keptEvents); err != nil {
			t.Fatal(err)
		}
		if leftRows != 0 || leftRevisions != 0 || keptEvents < 2 {
			t.Fatalf("after trash purge: rows=%d revisions=%d events=%d", leftRows, leftRevisions, keptEvents)
		}

		// Permanently deleting one active memory leaves a final delete event for change-feed clients.
		var globalID uuid.UUID
		if err := env.database.Pool.QueryRow(env.ctx, `SELECT id FROM memories WHERE tenant_id = $1 AND title = 'purge fixture 2'`, qsOut.TenantID).Scan(&globalID); err != nil {
			t.Fatal(err)
		}
		hardToken, hardNames := backupScope(map[string]string{"tenant_id": qsOut.TenantID, "mode": "hard", "memory_id": globalID.String()}, "1")
		if len(hardNames) != 2 {
			t.Fatalf("single-memory backup entries = %v", hardNames)
		}
		if n := purge(hardToken); n != 1 {
			t.Fatalf("hard purge removed %d, want 1", n)
		}
		var stillThere int
		var lastOp string
		if err := env.database.Pool.QueryRow(env.ctx, `
			SELECT (SELECT count(*) FROM memories WHERE id = $1),
			       (SELECT operation FROM memory_events WHERE memory_id = $1 ORDER BY revision DESC LIMIT 1)
		`, globalID).Scan(&stillThere, &lastOp); err != nil {
			t.Fatal(err)
		}
		if stillThere != 0 || lastOp != "delete" {
			t.Fatalf("after hard purge: rows=%d last event=%q", stillThere, lastOp)
		}

		// Export full encrypted system migration snapshot and re-import with confirm_replace=true
		expBody, _ := json.Marshal(map[string]string{"passphrase": "migration-passphrase"})
		expReq, _ := http.NewRequest(http.MethodPost, env.mcpServer.URL+"/api/admin/migration/export", bytes.NewReader(expBody))
		expReq.Header.Set("Authorization", "Bearer "+newSessCookie)
		expReq.Header.Set("Content-Type", "application/json")
		expResp, err := http.DefaultClient.Do(expReq)
		if err != nil {
			t.Fatalf("migration export request: %v", err)
		}
		snapZip, _ := io.ReadAll(expResp.Body)
		expResp.Body.Close()
		if expResp.StatusCode != http.StatusOK || len(snapZip) == 0 {
			t.Fatalf("expected migration export 200 OK, got status=%d len=%d", expResp.StatusCode, len(snapZip))
		}

		// Importing without confirm_replace on non-empty DB must be rejected with 409 Conflict
		buildImportReq := func(confirm bool) *http.Request {
			var mpBuf bytes.Buffer
			mw := multipart.NewWriter(&mpBuf)
			fw, _ := mw.CreateFormFile("file", "snapshot.zip")
			_, _ = fw.Write(snapZip)
			_ = mw.WriteField("passphrase", "migration-passphrase")
			if confirm {
				_ = mw.WriteField("confirm_replace", "true")
			}
			_ = mw.Close()
			req, _ := http.NewRequest(http.MethodPost, env.mcpServer.URL+"/api/admin/migration/import", &mpBuf)
			req.Header.Set("Authorization", "Bearer "+newSessCookie)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			return req
		}

		noConfirmResp, err := http.DefaultClient.Do(buildImportReq(false))
		if err != nil {
			t.Fatalf("migration import without confirm: %v", err)
		}
		noConfirmResp.Body.Close()
		if noConfirmResp.StatusCode != http.StatusConflict {
			t.Fatalf("expected 409 Conflict when confirm_replace=false on non-empty DB, got %d", noConfirmResp.StatusCode)
		}

		importResp, err := http.DefaultClient.Do(buildImportReq(true))
		if err != nil {
			t.Fatalf("migration import with confirm: %v", err)
		}
		importResp.Body.Close()
		if importResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 OK for confirmed migration import, got %d", importResp.StatusCode)
		}

		// Simulate RESET_ADMIN=true startup -> resets password to new temporary password and invalidates previous session
		resetMgr := admin.NewAuthManager(env.database.Pool, env.cfg.Server.ContextSignKey, env.cfg.Server.ContextTTL, true)
		tempPassReset, err := resetMgr.Bootstrap(env.ctx, &buf)
		if err != nil || tempPassReset == "" || tempPassReset == tempPass1 {
			t.Fatalf("expected new temporary password on RESET_ADMIN=true, got %q err=%v", tempPassReset, err)
		}

		// Previous session token must now be invalid because password_version incremented
		if _, err := resetMgr.VerifySession(env.ctx, newSessCookie); err == nil {
			t.Fatalf("expected previous session to be invalidated after RESET_ADMIN")
		}
	})

	t.Run("Discover_ProjectIndex_Catalog_And_Global_Truncation", func(t *testing.T) {
		projIdx := env.registerProject(t, tenantA, "project-index-catalog", nil, "git@github.com:eagle/project-index-catalog.git", "")
		env.addProjectMember(t, projIdx, userA, "writer")
		discIdx, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
			Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-index-catalog.git"}},
		})
		if err != nil {
			t.Fatalf("discover index catalog project: %v", err)
		}

		// Add 6 non-pinned global memories and 7 non-pinned project memories across categories
		// so global_index truncates at 5 while project_index returns all 7 with summaries.
		for i := 0; i < 6; i++ {
			_, err := env.svc.Create(ctxA, memory.CreateRequest{
				ProjectContext: discIdx.ProjectContext,
				Scope:          "global",
				Category:       "workflow",
				Title:          fmt.Sprintf("Global item %d", i),
				Content:        fmt.Sprintf("---\ndescription: \"Global rule %d\"\n---\n\nDetails %d", i, i),
				IdempotencyKey: fmt.Sprintf("idx-global-%d", i),
			}, fmt.Sprintf("req-idx-g-%d", i))
			if err != nil {
				t.Fatalf("create global %d: %v", i, err)
			}
		}
		for i := 0; i < 7; i++ {
			cat := "architecture"
			if i >= 5 {
				cat = "configuration"
			}
			_, err := env.svc.Create(ctxA, memory.CreateRequest{
				ProjectContext: discIdx.ProjectContext,
				Scope:          "project",
				Category:       cat,
				Title:          fmt.Sprintf("Project item %d", i),
				Content:        fmt.Sprintf("---\ndescription: \"Project summary %d\"\n---\n\nFull body %d", i, i),
				IdempotencyKey: fmt.Sprintf("idx-proj-%d", i),
			}, fmt.Sprintf("req-idx-p-%d", i))
			if err != nil {
				t.Fatalf("create project %d: %v", i, err)
			}
		}

		disc, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
			Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-index-catalog.git"}},
		})
		if err != nil {
			t.Fatalf("discover index project after bulk create: %v", err)
		}
		if disc.GlobalIndex.TotalCount < 6 || len(disc.GlobalIndex.Recent) != 5 || !disc.GlobalIndex.Truncated {
			t.Fatalf("expected truncated global_index with 5 recent items, got total=%d recent=%d truncated=%v",
				disc.GlobalIndex.TotalCount, len(disc.GlobalIndex.Recent), disc.GlobalIndex.Truncated)
		}
		if disc.ProjectIndex == nil || disc.ProjectIndex.TotalCount != 7 || len(disc.ProjectIndex.Recent) != 7 || disc.ProjectIndex.Truncated {
			t.Fatalf("expected complete project_index with 7 items and truncated=false, got %+v", disc.ProjectIndex)
		}
		if disc.ProjectIndex.Recent[0].Summary == "" {
			t.Fatalf("expected compact summary in project_index item, got %+v", disc.ProjectIndex.Recent[0])
		}

		// global_only mode omits project_index while preserving global_index counts.
		discGlobalOnly, err := env.svc.Discover(ctxA, memory.DiscoverRequest{AllowGlobalOnly: true})
		if err != nil {
			t.Fatalf("discover global_only: %v", err)
		}
		if discGlobalOnly.Mode != "global_only" || discGlobalOnly.ProjectIndex != nil || !discGlobalOnly.GlobalIndex.Truncated {
			t.Fatalf("unexpected global_only discover response: %+v", discGlobalOnly)
		}

		// Non-active (deprecated/archived) and soft-deleted memories must be excluded from TotalCount and Truncated.
		depCreated, err := env.svc.Create(ctxA, memory.CreateRequest{
			ProjectContext: discIdx.ProjectContext,
			Scope:          "project",
			Category:       "architecture",
			Title:          "Deprecated project entry",
			Content:        "Should not appear in active index",
			IdempotencyKey: "idx-proj-dep",
		}, "req-idx-dep")
		if err != nil {
			t.Fatalf("create deprecated candidate: %v", err)
		}
		depStatus := "deprecated"
		if _, err := env.svc.Update(ctxA, memory.UpdateRequest{
			ProjectContext:  discIdx.ProjectContext,
			MemoryID:        depCreated.Memory.ID.String(),
			ExpectedVersion: 1,
			Patch:           memory.MemoryPatch{Status: &depStatus},
			IdempotencyKey:  "idx-proj-dep-upd",
		}, "req-idx-dep-upd"); err != nil {
			t.Fatalf("deprecate candidate: %v", err)
		}
		delCreated, err := env.svc.Create(ctxA, memory.CreateRequest{
			ProjectContext: discIdx.ProjectContext,
			Scope:          "project",
			Category:       "architecture",
			Title:          "Deleted project entry",
			Content:        "Should be soft deleted",
			IdempotencyKey: "idx-proj-del",
		}, "req-idx-del")
		if err != nil {
			t.Fatalf("create deleted candidate: %v", err)
		}
		if _, err := env.svc.Delete(ctxA, memory.DeleteRequest{
			ProjectContext:  discIdx.ProjectContext,
			MemoryID:        delCreated.Memory.ID.String(),
			ExpectedVersion: 1,
			IdempotencyKey:  "idx-proj-del-op",
		}, "req-idx-del-op"); err != nil {
			t.Fatalf("delete candidate: %v", err)
		}

		// Exceed 50 recent items in project_index -> capped at 50 with Truncated=true.
		for i := 7; i < 51; i++ {
			_, err := env.svc.Create(ctxA, memory.CreateRequest{
				ProjectContext: discIdx.ProjectContext,
				Scope:          "project",
				Category:       "architecture",
				Title:          fmt.Sprintf("Project item %d", i),
				Content:        fmt.Sprintf("Body %d", i),
				IdempotencyKey: fmt.Sprintf("idx-proj-%d", i),
			}, fmt.Sprintf("req-idx-p-%d", i))
			if err != nil {
				t.Fatalf("create project %d: %v", i, err)
			}
		}
		disc51, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
			Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-index-catalog.git"}},
		})
		if err != nil {
			t.Fatalf("discover index project with 51 recent project memories: %v", err)
		}
		if disc51.ProjectIndex == nil || disc51.ProjectIndex.TotalCount != 51 || len(disc51.ProjectIndex.Recent) != 50 || !disc51.ProjectIndex.Truncated {
			t.Fatalf("expected truncated project_index (total=51, recent=50), got %+v", disc51.ProjectIndex)
		}

		// Exceed 10 pinned items -> capped at 10 pinned with Summary populated and Truncated=true.
		for i := 0; i < 11; i++ {
			_, err := env.svc.Create(ctxA, memory.CreateRequest{
				ProjectContext: discIdx.ProjectContext,
				Scope:          "project",
				Category:       "architecture",
				Title:          fmt.Sprintf("Pinned item %d", i),
				Content:        fmt.Sprintf("---\ndescription: \"Pinned summary %d\"\n---\n\nPinned body %d", i, i),
				IsPinned:       true,
				IdempotencyKey: fmt.Sprintf("idx-proj-pin-%d", i),
			}, fmt.Sprintf("req-idx-pin-%d", i))
			if err != nil {
				t.Fatalf("create pinned %d: %v", i, err)
			}
		}
		discPinned, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
			Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-index-catalog.git"}},
		})
		if err != nil {
			t.Fatalf("discover index project with 11 pinned memories: %v", err)
		}
		if discPinned.ProjectIndex == nil || discPinned.ProjectIndex.TotalCount != 62 || len(discPinned.ProjectIndex.Pinned) != 10 || len(discPinned.ProjectIndex.Recent) != 50 || !discPinned.ProjectIndex.Truncated {
			t.Fatalf("expected pinned cap 10 + recent cap 50 (total=62, truncated=true), got %+v", discPinned.ProjectIndex)
		}
		if discPinned.ProjectIndex.PinnedTotalCount != 11 || !discPinned.ProjectIndex.PinnedTruncated {
			t.Fatalf("expected pinned_total_count=11 and pinned_truncated=true, got total=%d truncated=%v",
				discPinned.ProjectIndex.PinnedTotalCount, discPinned.ProjectIndex.PinnedTruncated)
		}
		if disc51.ProjectIndex.PinnedTotalCount != 0 || disc51.ProjectIndex.PinnedTruncated {
			t.Fatalf("expected no pinned truncation before pinning, got total=%d truncated=%v",
				disc51.ProjectIndex.PinnedTotalCount, disc51.ProjectIndex.PinnedTruncated)
		}
		if discPinned.ProjectIndex.Pinned[0].Summary == "" {
			t.Fatalf("expected compact summary on pinned index item, got %+v", discPinned.ProjectIndex.Pinned[0])
		}

		// Updating persisted index settings immediately applies to subsequent Discover calls.
		newProjLimit := 100
		zeroSummary := 0
		updatedSettings, err := env.svc.UpdateIndexSettings(ctxA, memory.UpdateIndexSettingsRequest{
			DiscoverProjectRecentLimit: &newProjLimit,
			IndexSummaryMaxRunes:       &zeroSummary,
		})
		if err != nil {
			t.Fatalf("update index settings: %v", err)
		}
		if updatedSettings.DiscoverProjectRecentLimit != 100 || updatedSettings.IndexSummaryMaxRunes != 0 || updatedSettings.UpdatedAt == nil {
			t.Fatalf("unexpected updated index settings: %+v", updatedSettings)
		}
		discCustom, err := env.svc.Discover(ctxA, memory.DiscoverRequest{
			Remotes: []project.RemoteInput{{Name: "origin", URL: "git@github.com:eagle/project-index-catalog.git"}},
		})
		if err != nil {
			t.Fatalf("discover after updating index settings: %v", err)
		}
		if discCustom.ProjectIndex == nil || len(discCustom.ProjectIndex.Recent) != 51 || !discCustom.ProjectIndex.Truncated {
			t.Fatalf("expected all 51 non-pinned items with limit=100 (and 10/11 pinned so truncated=true), got %+v", discCustom.ProjectIndex)
		}
		if discCustom.ProjectIndex.Recent[0].Summary != "" || discCustom.ProjectIndex.Pinned[0].Summary != "" {
			t.Fatalf("expected summaries omitted when index_summary_max_runes=0, got recent=%q pinned=%q",
				discCustom.ProjectIndex.Recent[0].Summary, discCustom.ProjectIndex.Pinned[0].Summary)
		}
	})
}

func assertAppErrorCode(t *testing.T, err error, want apperror.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %s, got nil", want)
	}
	var appErr *apperror.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *apperror.Error (%s), got %T: %v", want, err, err)
	}
	if appErr.Code != want {
		t.Fatalf("expected error code %s, got %s (%s)", want, appErr.Code, appErr.Message)
	}
}
