package memory_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"engram/internal/admin"
	"engram/internal/apperror"
	"engram/internal/memory"

	"github.com/rs/zerolog"
)

func TestRenamedProjectKeepsFormerNameAsAlias(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()
	f := newSpaceFixture(t, env, "alias")
	ctx := f.ctx

	infra, err := f.registerSpace("infra-network", "LAN topology and Tailscale routes", "reg-infra", false)
	if err != nil {
		t.Fatalf("register infra-network: %v", err)
	}
	if _, err := f.registerSpace("billing-research", "Invoice notes", "reg-billing", false); err != nil {
		t.Fatal(err)
	}
	repoID := env.registerProject(t, f.tenant, "alias-repo", nil, "https://github.com/org/alias-repo.git", "")
	env.addProjectMember(t, repoID, f.user, "writer")

	infraDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectName: "infra-network"})
	if err != nil {
		t.Fatal(err)
	}
	newName := "homelab-network"
	if _, err := env.svc.UpdateProject(ctx, memory.UpdateProjectRequest{ProjectContext: infraDisc.ProjectContext, Name: &newName, IdempotencyKey: "rename-1"}); err != nil {
		t.Fatalf("rename space: %v", err)
	}

	// The former name still resolves, for discovery and for targeted writes.
	byOld, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectName: " Infra-Network "})
	if err != nil || byOld.Project == nil || byOld.Project.ID != infra.Project.ID || byOld.Project.MatchedBy != "alias" || byOld.Project.Name != newName {
		t.Fatalf("old name must resolve as alias: %+v, %v", byOld.Project, err)
	}
	repoDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectID: repoID.String()})
	if err != nil {
		t.Fatal(err)
	}
	created, err := env.svc.Create(ctx, memory.CreateRequest{
		ProjectContext: repoDisc.ProjectContext, Scope: "project", Category: "reference",
		Title: "Router note", Content: "Written through a former name.",
		TargetProjectName: "infra-network", IdempotencyKey: "create-via-alias",
	}, "req-alias")
	if err != nil || created.Memory.ProjectID == nil || *created.Memory.ProjectID != infra.Project.ID {
		t.Fatalf("create via former name: %+v, %v", created, err)
	}
	dir, err := env.svc.ListProjects(ctx, memory.ListProjectsRequest{Query: "homelab"})
	if err != nil || len(dir.Items) != 1 || len(dir.Items[0].Aliases) != 1 || dir.Items[0].Aliases[0] != "infra-network" {
		t.Fatalf("project_list must show the former name: %+v, %v", dir, err)
	}

	// Nobody else may take the former name, as a new space or by renaming.
	_, err = f.registerSpace("INFRA-NETWORK", "", "reg-take-alias", true)
	assertAppErrorCode(t, err, apperror.CodeProjectExists)
	otherDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectName: "billing-research"})
	if err != nil {
		t.Fatal(err)
	}
	taken := "infra-network"
	_, err = env.svc.UpdateProject(ctx, memory.UpdateProjectRequest{ProjectContext: otherDisc.ProjectContext, Name: &taken, IdempotencyKey: "rename-take-alias"})
	assertAppErrorCode(t, err, apperror.CodeProjectExists)

	// The project itself may take its former name back; the name it leaves becomes the alias.
	back := "Infra-Network"
	if _, err := env.svc.UpdateProject(ctx, memory.UpdateProjectRequest{ProjectContext: infraDisc.ProjectContext, Name: &back, IdempotencyKey: "rename-back"}); err != nil {
		t.Fatalf("rename back to former name: %v", err)
	}
	var aliases []string
	if err := env.database.Pool.QueryRow(env.ctx, `SELECT array_agg(alias ORDER BY alias) FROM project_name_aliases WHERE project_id = $1`, infra.Project.ID).Scan(&aliases); err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 1 || aliases[0] != "homelab-network" {
		t.Fatalf("unexpected aliases after renaming back: %v", aliases)
	}

	// An administrator can release a former name, after which it is free again.
	adminHandler := admin.NewHandler(env.database.Pool, env.adminAuth, env.svc, nil, zerolog.Nop())
	adminToken := loginAdminForTest(t, env, adminHandler)
	mux := http.NewServeMux()
	adminHandler.RegisterRoutes(mux)
	body, _ := json.Marshal(map[string]string{"project_id": infra.Project.ID.String(), "alias": "HOMELAB-network"})
	req := httptest.NewRequest(http.MethodDelete, "/api/admin/projects/aliases", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+adminToken)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin alias delete status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := f.registerSpace("homelab-network", "", "reg-released", true); err != nil {
		t.Fatalf("released former name must be available: %v", err)
	}
}
