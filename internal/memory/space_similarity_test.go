package memory_test

import (
	"context"
	"errors"
	"testing"

	"engram/internal/apperror"
	"engram/internal/memory"
	"engram/internal/project"

	"github.com/google/uuid"
)

// spaceFixture is a tenant with a project-creating writer and a second member without grants.
type spaceFixture struct {
	env       *testEnv
	tenant    uuid.UUID
	user      uuid.UUID
	otherUser uuid.UUID
	ctx       context.Context
}

func newSpaceFixture(t *testing.T, env *testEnv, tenantName string) spaceFixture {
	t.Helper()
	tenant, user, _, ctx := env.createTenantAndPrincipal(t, tenantName, tenantName+"-user", "global_writer")
	if _, err := env.database.Pool.Exec(env.ctx, `UPDATE tenant_members SET can_create_project = true WHERE tenant_id = $1 AND principal_id = $2`, tenant, user); err != nil {
		t.Fatal(err)
	}
	other := uuid.New()
	if _, err := env.database.Pool.Exec(env.ctx, `INSERT INTO principals (id, identity_provider, subject, display_name) VALUES ($1, 'api_token', $2, $2)`, other, tenantName+"-other"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.database.Pool.Exec(env.ctx, `INSERT INTO tenant_members (tenant_id, principal_id, role) VALUES ($1, $2, 'none')`, tenant, other); err != nil {
		t.Fatal(err)
	}
	return spaceFixture{env: env, tenant: tenant, user: user, otherUser: other, ctx: ctx}
}

func (f spaceFixture) registerSpace(name, desc, key string, confirm bool) (*memory.RegisterProjectResponse, error) {
	return f.env.svc.RegisterProject(f.ctx, memory.RegisterProjectRequest{
		Name: name, Kind: project.KindSpace, Description: desc, IdempotencyKey: key, ConfirmNewSpace: confirm,
	})
}

// hiddenSpace creates a space only otherUser can access.
func (f spaceFixture) hiddenSpace(t *testing.T, name string) uuid.UUID {
	t.Helper()
	id := f.env.registerProject(t, f.tenant, name, nil, "", "")
	if _, err := f.env.database.Pool.Exec(f.env.ctx, `UPDATE projects SET kind = 'space' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	f.env.addProjectMember(t, id, f.otherUser, "writer")
	return id
}

func TestRegisterSpaceRejectsSimilarReadableSpaces(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()
	f := newSpaceFixture(t, env, "similar")

	infra, err := f.registerSpace("infra-network", "LAN topology and Tailscale routes", "reg-infra", false)
	if err != nil {
		t.Fatalf("register infra-network: %v", err)
	}
	_, err = f.registerSpace("Infra", "", "reg-infra-short", false)
	assertAppErrorCode(t, err, apperror.CodeSimilarSpacesExist)
	var appErr *apperror.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("expected app error, got %v", err)
	}
	similar, ok := appErr.Details["similar_spaces"].([]memory.SimilarSpace)
	if !ok || len(similar) != 1 || similar[0].ID != infra.Project.ID {
		t.Fatalf("expected infra-network as the similar space, got %#v", appErr.Details["similar_spaces"])
	}
	// A retry with the same idempotency key may confirm the separate space.
	if _, err := f.registerSpace("Infra", "", "reg-infra-short", true); err != nil {
		t.Fatalf("confirmed registration: %v", err)
	}
	_, err = f.registerSpace("tailscale routes", "LAN topology and Tailscale routes", "reg-desc-dup", false)
	assertAppErrorCode(t, err, apperror.CodeSimilarSpacesExist)

	if _, err := f.registerSpace("网络拓扑", "", "reg-cjk", false); err != nil {
		t.Fatalf("register 网络拓扑: %v", err)
	}
	_, err = f.registerSpace("家庭网络拓扑", "", "reg-cjk-dup", false)
	assertAppErrorCode(t, err, apperror.CodeSimilarSpacesExist)

	if _, err := f.registerSpace("billing-research", "Invoice and payment provider notes", "reg-unrelated", false); err != nil {
		t.Fatalf("unrelated space was blocked: %v", err)
	}

	// Spaces the caller cannot read are never reported.
	f.hiddenSpace(t, "vault-secrets")
	if _, err := f.registerSpace("vault-secrets-archive", "", "reg-hidden-similar", false); err != nil {
		t.Fatalf("hidden space leaked through similarity gate: %v", err)
	}
}
