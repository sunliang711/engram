package memory_test

import (
	"testing"

	"engram/internal/apperror"
	"engram/internal/auth"
	"engram/internal/memory"
)

func TestCreateIntoExplicitTargetProject(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()
	f := newSpaceFixture(t, env, "target")
	ctx := f.ctx

	infra, err := f.registerSpace("infra-network", "LAN topology and Tailscale routes", "reg-infra", false)
	if err != nil {
		t.Fatalf("register infra-network: %v", err)
	}
	hiddenID := f.hiddenSpace(t, "vault-secrets")
	repoID := env.registerProject(t, f.tenant, "target-repo", nil, "https://github.com/org/target-repo.git", "")
	env.addProjectMember(t, repoID, f.user, "writer")
	readOnlyID := env.registerProject(t, f.tenant, "read-only-project", nil, "", "")
	env.addProjectMember(t, readOnlyID, f.user, "reader")

	repoDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectID: repoID.String()})
	if err != nil || repoDisc.Mode != auth.ModeProject {
		t.Fatalf("discover repo: %+v, %v", repoDisc, err)
	}
	globalDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{AllowGlobalOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	create := func(projectContext, scope, targetID, targetName, key string) (*memory.WriteMemoryResponse, error) {
		return env.svc.Create(ctx, memory.CreateRequest{
			ProjectContext: projectContext, Scope: scope, Category: "reference",
			Title: "Tailscale subnet router " + key, Content: "Routes 10.1.1.0/24 via the PVE node. " + key,
			TargetProjectID: targetID, TargetProjectName: targetName, IdempotencyKey: key,
		}, "req-"+key)
	}

	created, err := create(repoDisc.ProjectContext, "project", "", "INFRA-NETWORK", "create-target-name")
	if err != nil {
		t.Fatalf("create into named space: %v", err)
	}
	if created.Memory.ProjectID == nil || *created.Memory.ProjectID != infra.Project.ID {
		t.Fatalf("memory landed in the wrong container: %+v", created.Memory.ProjectID)
	}
	replay, err := create(repoDisc.ProjectContext, "project", "", "INFRA-NETWORK", "create-target-name")
	if err != nil || replay.Memory.ID != created.Memory.ID {
		t.Fatalf("idempotent replay of targeted create: %+v, %v", replay, err)
	}
	if _, err := create(globalDisc.ProjectContext, "project", infra.Project.ID.String(), "", "create-target-id"); err != nil {
		t.Fatalf("create by target id from global_only: %v", err)
	}
	inRepo, err := create(repoDisc.ProjectContext, "project", "", "", "create-context")
	if err != nil || inRepo.Memory.ProjectID == nil || *inRepo.Memory.ProjectID != repoID {
		t.Fatalf("create into context project: %+v, %v", inRepo, err)
	}

	_, err = create(repoDisc.ProjectContext, "project", hiddenID.String(), "", "create-hidden")
	assertAppErrorCode(t, err, apperror.CodeProjectNotRegistered)
	_, err = create(repoDisc.ProjectContext, "project", readOnlyID.String(), "", "create-reader")
	assertAppErrorCode(t, err, apperror.CodeUnauthorized)
	_, err = create(repoDisc.ProjectContext, "global", infra.Project.ID.String(), "", "create-global-target")
	assertAppErrorCode(t, err, apperror.CodeInvalidArgument)
	_, err = create(repoDisc.ProjectContext, "project", infra.Project.ID.String(), "infra-network", "create-both")
	assertAppErrorCode(t, err, apperror.CodeInvalidArgument)
	_, err = create(globalDisc.ProjectContext, "project", "", "", "create-no-context")
	assertAppErrorCode(t, err, apperror.CodeUnauthorized)

	// A replay re-checks where the memory lives now: once it has been moved into a project the
	// caller can no longer read, the cached response is withheld.
	ops, err := f.registerSpace("ops-notes", "", "reg-ops", false)
	if err != nil {
		t.Fatalf("register ops-notes: %v", err)
	}
	if _, err := env.svc.Move(ctx, memory.MoveMemoryRequest{
		ProjectContext: repoDisc.ProjectContext, MemoryID: created.Memory.ID.String(), ExpectedVersion: created.Memory.Version,
		TargetScope: "project", TargetProjectID: ops.Project.ID.String(), IdempotencyKey: "move-to-ops",
	}, "req-move"); err != nil {
		t.Fatalf("move created memory: %v", err)
	}
	if _, err := env.database.Pool.Exec(env.ctx, `DELETE FROM project_members WHERE project_id = $1 AND principal_id = $2`, ops.Project.ID, f.user); err != nil {
		t.Fatal(err)
	}
	_, err = create(repoDisc.ProjectContext, "project", "", "INFRA-NETWORK", "create-target-name")
	assertAppErrorCode(t, err, apperror.CodeMemoryNotFound)

	// Losing write access on the requested target blocks the request before any replay.
	if _, err := env.database.Pool.Exec(env.ctx, `UPDATE project_members SET role = 'reader' WHERE project_id = $1 AND principal_id = $2`, infra.Project.ID, f.user); err != nil {
		t.Fatal(err)
	}
	_, err = create(repoDisc.ProjectContext, "project", "", "INFRA-NETWORK", "create-target-name")
	assertAppErrorCode(t, err, apperror.CodeUnauthorized)
}
