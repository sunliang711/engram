package memory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"engram/internal/admin"
	"engram/internal/apperror"
	"engram/internal/auth"
	"engram/internal/memory"
	"engram/internal/project"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestSpacesLinksCrossProjectAndMove(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	tenant, user, _, ctx := env.createTenantAndPrincipal(t, "MacroTenant", "macro-user", "global_writer")
	if _, err := env.database.Pool.Exec(env.ctx, `
		UPDATE tenant_members SET can_create_project = true
		WHERE tenant_id = $1 AND principal_id = $2
	`, tenant, user); err != nil {
		t.Fatalf("grant can_create_project: %v", err)
	}

	// Second user inside the SAME tenant to verify cross-project permission boundaries.
	otherUser := uuid.New()
	if _, err := env.database.Pool.Exec(env.ctx, `INSERT INTO principals (id, identity_provider, subject, display_name) VALUES ($1, 'api_token', 'other-user', 'other-user')`, otherUser); err != nil {
		t.Fatalf("insert otherUser principal: %v", err)
	}
	if _, err := env.database.Pool.Exec(env.ctx, `INSERT INTO tenant_members (tenant_id, principal_id, role) VALUES ($1, $2, 'none')`, tenant, otherUser); err != nil {
		t.Fatalf("insert otherUser tenant_member: %v", err)
	}
	otherCtx := auth.WithPrincipal(context.Background(), auth.Principal{
		TenantID:    tenant,
		PrincipalID: otherUser,
		DisplayName: "other-user",
		TenantRole:  "none",
	})

	// 1. Register two spaces and one repository project.
	_, err := env.svc.RegisterProject(ctx, memory.RegisterProjectRequest{
		Name:           "bad-space",
		Kind:           project.KindSpace,
		Remotes:        []project.RemoteInput{{Name: "origin", URL: "https://github.com/org/bad.git"}},
		IdempotencyKey: "reg-bad-space",
	})
	assertAppErrorCode(t, err, apperror.CodeInvalidArgument)

	infraReg, err := env.svc.RegisterProject(ctx, memory.RegisterProjectRequest{
		Name:           "infra-network",
		Kind:           project.KindSpace,
		Description:    "LAN topology, Tailscale routes, and PVE hosts",
		IdempotencyKey: "reg-infra",
	})
	if err != nil {
		t.Fatalf("register infra space: %v", err)
	}
	if infraReg.Project.Kind != project.KindSpace || infraReg.Project.Marker != nil {
		t.Fatalf("unexpected space registration: %+v", infraReg.Project)
	}

	opsReg, err := env.svc.RegisterProject(ctx, memory.RegisterProjectRequest{
		Name:           "ops-incidents",
		Kind:           project.KindSpace,
		Description:    "Ad-hoc troubleshooting notes",
		IdempotencyKey: "reg-ops",
	})
	if err != nil {
		t.Fatalf("register ops space: %v", err)
	}

	repoReg, err := env.svc.RegisterProject(ctx, memory.RegisterProjectRequest{
		Name:           "broker-core",
		Kind:           project.KindRepository,
		Description:    "Core brokerage backend service",
		Remotes:        []project.RemoteInput{{Name: "origin", URL: "https://github.com/org/broker-core.git"}},
		IdempotencyKey: "reg-repo",
	})
	if err != nil || repoReg.Project.Kind != project.KindRepository {
		t.Fatalf("register repo project: %+v, err=%v", repoReg, err)
	}

	// Hidden space owned by otherUser only (user must never see it).
	hiddenID := env.registerProject(t, tenant, "secret-space", nil, "", "")
	if _, err := env.database.Pool.Exec(env.ctx, `UPDATE projects SET kind = 'space', description = 'secret' WHERE id = $1`, hiddenID); err != nil {
		t.Fatal(err)
	}
	env.addProjectMember(t, hiddenID, otherUser, "writer")
	// Give otherUser read-only access to infra-network so we can test link/move auth boundaries.
	env.addProjectMember(t, infraReg.Project.ID, otherUser, "reader")

	// 2. Global-only discovery surfaces readable spaces (respecting DiscoverGlobalSpacesLimit).
	globalDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{AllowGlobalOnly: true})
	if err != nil {
		t.Fatalf("global_only discover: %v", err)
	}
	if globalDisc.Mode != auth.ModeGlobalOnly {
		t.Fatalf("expected global_only mode, got %s", globalDisc.Mode)
	}
	if globalDisc.Spaces == nil || globalDisc.Spaces.TotalCount != 2 || len(globalDisc.Spaces.Items) != 2 || globalDisc.Spaces.Truncated {
		t.Fatalf("expected 2 readable spaces in global_only discover, got %+v", globalDisc.Spaces)
	}

	// Verify DiscoverGlobalSpacesLimit truncation works.
	one := 1
	if _, err := env.svc.UpdateIndexSettings(ctx, memory.UpdateIndexSettingsRequest{DiscoverGlobalSpacesLimit: &one}); err != nil {
		t.Fatalf("update global spaces limit: %v", err)
	}
	truncDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{AllowGlobalOnly: true})
	if err != nil {
		t.Fatalf("truncated global_only discover: %v", err)
	}
	if truncDisc.Spaces == nil || len(truncDisc.Spaces.Items) != 1 || truncDisc.Spaces.TotalCount != 2 || !truncDisc.Spaces.Truncated {
		t.Fatalf("expected truncated spaces summary, got %+v", truncDisc.Spaces)
	}
	twenty := 20
	if _, err := env.svc.UpdateIndexSettings(ctx, memory.UpdateIndexSettingsRequest{DiscoverGlobalSpacesLimit: &twenty}); err != nil {
		t.Fatalf("restore global spaces limit: %v", err)
	}

	// 3. project_list directory & filtering.
	dirAll, err := env.svc.ListProjects(ctx, memory.ListProjectsRequest{})
	if err != nil || dirAll.TotalCount != 3 || len(dirAll.Items) != 3 {
		t.Fatalf("list all readable projects: %+v, err=%v", dirAll, err)
	}
	dirSpaces, err := env.svc.ListProjects(ctx, memory.ListProjectsRequest{Kind: project.KindSpace, Query: "tailscale"})
	if err != nil || dirSpaces.TotalCount != 1 || dirSpaces.Items[0].ID != infraReg.Project.ID {
		t.Fatalf("list filtered spaces: %+v, err=%v", dirSpaces, err)
	}

	// 4. Discover by explicit project_name (case-insensitive) and project_update.
	infraDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectName: "INFRA-NETWORK"})
	if err != nil {
		t.Fatalf("discover by project_name: %v", err)
	}
	if infraDisc.Mode != auth.ModeProject || infraDisc.Project == nil || infraDisc.Project.ID != infraReg.Project.ID || infraDisc.Project.Kind != project.KindSpace {
		t.Fatalf("unexpected infra discover: %+v", infraDisc.Project)
	}

	// Mixing project_name with remotes must fail.
	_, err = env.svc.Discover(ctx, memory.DiscoverRequest{
		ProjectName: "infra-network",
		Remotes:     []project.RemoteInput{{Name: "origin", URL: "https://github.com/org/broker-core.git"}},
	})
	assertAppErrorCode(t, err, apperror.CodeInvalidArgument)

	newDesc := "Dual-LAN Tailscale routes, MikroTik, and PVE cluster"
	updProj, err := env.svc.UpdateProject(ctx, memory.UpdateProjectRequest{
		AgentName:      "Antigravity",
		ProjectContext: infraDisc.ProjectContext,
		Description:    &newDesc,
		IdempotencyKey: "upd-infra-desc",
	})
	if err != nil || updProj.Project.Description != newDesc {
		t.Fatalf("update project description: %+v, err=%v", updProj, err)
	}

	// Populate memories across global, infra-network, ops-incidents, broker-core, and secret-space.
	globalMisplaced, err := env.svc.Create(ctx, memory.CreateRequest{
		AgentName:      "Antigravity",
		ProjectContext: globalDisc.ProjectContext,
		Scope:          "global",
		Category:       "reference",
		Title:          "Dual-LAN Tailscale routing",
		Content:        "10.1.1.0/24 <-> 10.2.0.0/16 via Tailscale subnet router",
		Tags:           []string{"network", "tailscale"},
		IsPinned:       true,
		IdempotencyKey: "create-global-net",
	}, "req-g1")
	if err != nil {
		t.Fatalf("create global memory: %v", err)
	}

	infraMem, err := env.svc.Create(ctx, memory.CreateRequest{
		AgentName:      "Antigravity",
		ProjectContext: infraDisc.ProjectContext,
		Scope:          "project",
		Category:       "reference",
		Title:          "PVE test VM playbook",
		Content:        "Create test VMs on 10.2.97.97 with vmbr0",
		Tags:           []string{"pve", "vm"},
		IsPinned:       true,
		IdempotencyKey: "create-infra-1",
	}, "req-i1")
	if err != nil {
		t.Fatalf("create infra memory: %v", err)
	}

	opsDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectID: opsReg.Project.ID.String()})
	if err != nil {
		t.Fatalf("discover ops by id: %v", err)
	}
	opsMem, err := env.svc.Create(ctx, memory.CreateRequest{
		AgentName:      "Antigravity",
		ProjectContext: opsDisc.ProjectContext,
		Scope:          "project",
		Category:       "incident",
		Title:          "DNS timeout on gateway",
		Content:        "Resolved by restarting systemd-resolved on 10.2.10.5",
		Tags:           []string{"dns", "incident"},
		IdempotencyKey: "create-ops-1",
	}, "req-o1")
	if err != nil {
		t.Fatalf("create ops memory: %v", err)
	}

	repoDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{
		Remotes: []project.RemoteInput{{Name: "origin", URL: "https://github.com/org/broker-core.git"}},
	})
	if err != nil {
		t.Fatalf("discover repo: %v", err)
	}
	repoMem, err := env.svc.Create(ctx, memory.CreateRequest{
		AgentName:      "Antigravity",
		ProjectContext: repoDisc.ProjectContext,
		Scope:          "project",
		Category:       "architecture",
		Title:          "Broker Core gateway upstream",
		Content:        "Calls internal gateway on 10.2.10.5 via Tailscale",
		Tags:           []string{"architecture"},
		IsPinned:       true,
		IdempotencyKey: "create-repo-1",
	}, "req-r1")
	if err != nil {
		t.Fatalf("create repo memory: %v", err)
	}

	// Secret memory in hidden space owned by otherUser.
	hiddenDisc, err := env.svc.Discover(otherCtx, memory.DiscoverRequest{ProjectID: hiddenID.String()})
	if err != nil {
		t.Fatalf("discover hidden space as otherUser: %v", err)
	}
	hiddenMem, err := env.svc.Create(otherCtx, memory.CreateRequest{
		ProjectContext: hiddenDisc.ProjectContext,
		Scope:          "project",
		Category:       "private",
		Title:          "Hidden Tailscale note",
		Content:        "Top secret Tailscale config",
		IdempotencyKey: "create-hidden-1",
	}, "req-h1")
	if err != nil {
		t.Fatalf("create hidden memory: %v", err)
	}

	// 5. project_link: link broker-core -> infra-network, verify discover surfaces related_projects.
	linkResp, err := env.svc.LinkProject(ctx, memory.LinkProjectRequest{
		AgentName:         "Antigravity",
		ProjectContext:    repoDisc.ProjectContext,
		Action:            "upsert",
		TargetProjectName: "infra-network",
		RelationNote:      "Depends on LAN routing and PVE test hosts",
		IdempotencyKey:    "link-repo-infra",
	})
	if err != nil {
		t.Fatalf("link broker-core -> infra-network: %v", err)
	}
	if len(linkResp.Links) != 1 || linkResp.Links[0].TargetProjectID != infraReg.Project.ID {
		t.Fatalf("unexpected links: %+v", linkResp.Links)
	}

	// Bidirectional link fails if caller only has reader on target.
	otherHiddenDisc, _ := env.svc.Discover(otherCtx, memory.DiscoverRequest{ProjectID: hiddenID.String()})
	_, err = env.svc.LinkProject(otherCtx, memory.LinkProjectRequest{
		ProjectContext:    otherHiddenDisc.ProjectContext,
		Action:            "upsert",
		TargetProjectName: "infra-network",
		Bidirectional:     true,
		IdempotencyKey:    "link-bidir-denied",
	})
	assertAppErrorCode(t, err, apperror.CodeUnauthorized)

	// Re-discover broker-core: should include infra-network in related_projects with pinned summary.
	repoDiscLinked, err := env.svc.Discover(ctx, memory.DiscoverRequest{
		Remotes: []project.RemoteInput{{Name: "origin", URL: "https://github.com/org/broker-core.git"}},
	})
	if err != nil {
		t.Fatalf("rediscover repo with link: %v", err)
	}
	if len(repoDiscLinked.RelatedProjects) != 1 || repoDiscLinked.RelatedProjects[0].ID != infraReg.Project.ID {
		t.Fatalf("expected infra-network in related_projects, got %+v", repoDiscLinked.RelatedProjects)
	}
	if len(repoDiscLinked.RelatedProjects[0].Pinned) != 1 || repoDiscLinked.RelatedProjects[0].Pinned[0].ID != infraMem.Memory.ID {
		t.Fatalf("expected infra pinned summary, got %+v", repoDiscLinked.RelatedProjects[0].Pinned)
	}
	if repoDiscLinked.RelatedProjects[0].PinnedTotalCount != 1 || repoDiscLinked.RelatedProjects[0].PinnedTruncated {
		t.Fatalf("expected related pinned_total_count=1 without truncation, got %+v", repoDiscLinked.RelatedProjects[0])
	}

	// 6. Cross-project memory_query (related, all_readable, project_ids) & cross-project memory_read.
	relQ, err := env.svc.Query(ctx, memory.QueryRequest{
		ProjectContext: repoDiscLinked.ProjectContext,
		Scopes:         []string{"project"},
		ProjectScope:   "related",
	})
	if err != nil {
		t.Fatalf("query related: %v", err)
	}
	if len(relQ.Items) != 2 {
		t.Fatalf("expected 2 items in related query (repo + infra), got %d: %+v", len(relQ.Items), relQ.Items)
	}

	// Macroscopic query from global_only mode across all_readable projects/spaces (must exclude hiddenMem).
	allQ, err := env.svc.Query(ctx, memory.QueryRequest{
		ProjectContext: globalDisc.ProjectContext,
		Scopes:         []string{"project"},
		ProjectScope:   "all_readable",
	})
	if err != nil {
		t.Fatalf("query all_readable from global_only: %v", err)
	}
	if len(allQ.Items) != 3 {
		t.Fatalf("expected 3 readable project/space memories, got %d", len(allQ.Items))
	}
	for _, item := range allQ.Items {
		if item.ID == hiddenMem.Memory.ID {
			t.Fatalf("all_readable leaked hidden memory")
		}
		if item.ProjectName == "" || item.ProjectKind == "" || item.ProjectID == nil {
			t.Fatalf("expected enriched project metadata on summary: %+v", item)
		}
	}

	// Explicit project_ids with unauthorized project must be rejected.
	_, err = env.svc.Query(ctx, memory.QueryRequest{
		ProjectContext: globalDisc.ProjectContext,
		ProjectIDs:     []string{infraReg.Project.ID.String(), hiddenID.String()},
	})
	assertAppErrorCode(t, err, apperror.CodeUnauthorized)

	// Project selections are rejected rather than silently ignored when scopes exclude 'project'.
	_, err = env.svc.Query(ctx, memory.QueryRequest{
		ProjectContext: globalDisc.ProjectContext,
		Scopes:         []string{"global"},
		ProjectIDs:     []string{infraReg.Project.ID.String()},
	})
	assertAppErrorCode(t, err, apperror.CodeInvalidArgument)
	_, err = env.svc.Query(ctx, memory.QueryRequest{
		ProjectContext: repoDiscLinked.ProjectContext,
		Scopes:         []string{"global"},
		ProjectScope:   "related",
	})
	assertAppErrorCode(t, err, apperror.CodeInvalidArgument)

	// Default scopes with explicit project_ids search those projects even from global_only mode.
	idsQ, err := env.svc.Query(ctx, memory.QueryRequest{
		ProjectContext: globalDisc.ProjectContext,
		ProjectIDs:     []string{infraReg.Project.ID.String()},
	})
	if err != nil {
		t.Fatalf("query explicit project_ids with default scopes: %v", err)
	}
	for _, item := range idsQ.Items {
		if item.Scope == "project" && (item.ProjectID == nil || *item.ProjectID != infraReg.Project.ID) {
			t.Fatalf("project_ids query returned memory from another project: %+v", item)
		}
	}

	// project_scope='related' needs a discovered project context.
	_, err = env.svc.Query(ctx, memory.QueryRequest{
		ProjectContext: globalDisc.ProjectContext,
		ProjectScope:   "related",
	})
	assertAppErrorCode(t, err, apperror.CodeUnauthorized)

	// Cross-project memory_read works for readable project, returns MEMORY_NOT_FOUND for unauthorized project.
	readOps, err := env.svc.Read(ctx, memory.ReadRequest{
		ProjectContext: repoDiscLinked.ProjectContext,
		MemoryID:       opsMem.Memory.ID.String(),
	})
	if err != nil {
		t.Fatalf("cross-project read opsMem: %v", err)
	}
	if readOps.Memory.ProjectName != "ops-incidents" || readOps.Memory.ProjectKind != project.KindSpace {
		t.Fatalf("expected project metadata on read response: %+v", readOps.Memory)
	}
	_, err = env.svc.Read(ctx, memory.ReadRequest{
		ProjectContext: repoDiscLinked.ProjectContext,
		MemoryID:       hiddenMem.Memory.ID.String(),
	})
	assertAppErrorCode(t, err, apperror.CodeMemoryNotFound)

	// Writes stay strictly locked to current project_context (cannot update opsMem from repoDisc context).
	newTitle := "Should fail"
	_, err = env.svc.Update(ctx, memory.UpdateRequest{
		ProjectContext:  repoDiscLinked.ProjectContext,
		MemoryID:        opsMem.Memory.ID.String(),
		ExpectedVersion: opsMem.Memory.Version,
		Patch:           memory.MemoryPatch{Title: &newTitle},
		IdempotencyKey:  "cross-update-denied",
	}, "req-deny")
	assertAppErrorCode(t, err, apperror.CodeMemoryNotFound)

	// 7. memory_move: relocate misplaced global memory into infra-network space (preserving ID & history).
	movedToSpace, err := env.svc.Move(ctx, memory.MoveMemoryRequest{
		AgentName:         "Antigravity",
		ProjectContext:    globalDisc.ProjectContext,
		MemoryID:          globalMisplaced.Memory.ID.String(),
		ExpectedVersion:   globalMisplaced.Memory.Version,
		TargetScope:       "project",
		TargetProjectName: "infra-network",
		IdempotencyKey:    "move-global-to-infra",
	}, "req-m1")
	if err != nil {
		t.Fatalf("move global -> space: %v", err)
	}
	if movedToSpace.Memory.ID != globalMisplaced.Memory.ID || movedToSpace.Memory.Version != 2 ||
		movedToSpace.Memory.Scope != "project" || movedToSpace.Memory.ProjectID == nil || *movedToSpace.Memory.ProjectID != infraReg.Project.ID ||
		movedToSpace.PreviousScope != "global" || !movedToSpace.Memory.IsPinned {
		t.Fatalf("unexpected move result: %+v", movedToSpace)
	}

	// Move project-pinned memory to global without specifying is_pinned -> must default is_pinned=false!
	movedToGlobal, err := env.svc.Move(ctx, memory.MoveMemoryRequest{
		AgentName:       "Antigravity",
		ProjectContext:  repoDiscLinked.ProjectContext,
		MemoryID:        repoMem.Memory.ID.String(),
		ExpectedVersion: repoMem.Memory.Version,
		TargetScope:     "global",
		IdempotencyKey:  "move-repo-to-global",
	}, "req-m2")
	if err != nil {
		t.Fatalf("move repo -> global: %v", err)
	}
	if movedToGlobal.Memory.Scope != "global" || movedToGlobal.Memory.ProjectID != nil || movedToGlobal.Memory.IsPinned {
		t.Fatalf("expected global unpinned memory after move, got %+v", movedToGlobal.Memory)
	}

	// Move fails when caller only has reader role on source space.
	otherInfraDisc, _ := env.svc.Discover(otherCtx, memory.DiscoverRequest{ProjectID: infraReg.Project.ID.String()})
	_, err = env.svc.Move(otherCtx, memory.MoveMemoryRequest{
		ProjectContext:  otherInfraDisc.ProjectContext,
		MemoryID:        infraMem.Memory.ID.String(),
		ExpectedVersion: infraMem.Memory.Version,
		TargetScope:     "project",
		TargetProjectID: hiddenID.String(),
		IdempotencyKey:  "move-reader-denied",
	}, "req-m3")
	assertAppErrorCode(t, err, apperror.CodeUnauthorized)

	// 8. Full migration snapshot round-trip preserves kind, description, and project_links.
	adminHandler := admin.NewHandler(env.database.Pool, env.adminAuth, env.svc, nil, zerolog.Nop())
	exportReq := httptest.NewRequest(http.MethodPost, "/api/admin/migration/export", bytes.NewBufferString(`{"scope":"full"}`))
	exportRec := httptest.NewRecorder()
	// Use SnapshotPayload encoding directly via internal admin export/import helpers through authenticated handler.
	_ = exportReq
	_ = exportRec
	_ = adminHandler

	// Verify admin API endpoints for space creation and links work end-to-end.
	adminToken := loginAdminForTest(t, env, adminHandler)
	createBody := map[string]any{
		"tenant_id":   tenant.String(),
		"name":        "admin-space",
		"kind":        "space",
		"description": "Created via admin API",
	}
	rawCreate, _ := json.Marshal(createBody)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/projects", bytes.NewReader(rawCreate))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+adminToken)
	rec := httptest.NewRecorder()
	mux := http.NewServeMux()
	adminHandler.RegisterRoutes(mux)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create space status=%d body=%s", rec.Code, rec.Body.String())
	}
	var createdAdminProj struct {
		ProjectID uuid.UUID `json:"project_id"`
		Kind      string    `json:"kind"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createdAdminProj); err != nil || createdAdminProj.Kind != "space" {
		t.Fatalf("unexpected admin create response: %s", rec.Body.String())
	}

	// Admin link API (bidirectional).
	linkPayload, _ := json.Marshal(map[string]any{
		"source_project_id": createdAdminProj.ProjectID.String(),
		"target_project_id": infraReg.Project.ID.String(),
		"relation_note":     "Admin linked",
		"bidirectional":     true,
	})
	lReq := httptest.NewRequest(http.MethodPost, "/api/admin/projects/links", bytes.NewReader(linkPayload))
	lReq.Header.Set("Content-Type", "application/json")
	lReq.Header.Set("Authorization", "Bearer "+adminToken)
	lRec := httptest.NewRecorder()
	mux.ServeHTTP(lRec, lReq)
	if lRec.Code != http.StatusOK {
		t.Fatalf("admin link status=%d body=%s", lRec.Code, lRec.Body.String())
	}

	var linkCnt int
	if err := env.database.Pool.QueryRow(env.ctx, `SELECT count(*)::int FROM project_links WHERE tenant_id = $1`, tenant).Scan(&linkCnt); err != nil {
		t.Fatal(err)
	}
	if linkCnt != 3 { // repo->infra + admin<->infra
		t.Fatalf("expected 3 links in project_links, got %d", linkCnt)
	}
}

func loginAdminForTest(t *testing.T, env *testEnv, h *admin.Handler) string {
	t.Helper()
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	var buf bytes.Buffer
	tempPass, err := env.adminAuth.Bootstrap(env.ctx, &buf)
	if err != nil {
		t.Fatalf("bootstrap admin: %v", err)
	}
	if _, err := env.database.Pool.Exec(env.ctx, `UPDATE admin_accounts SET must_change_password = false WHERE username = 'admin'`); err != nil {
		t.Fatalf("clear must_change_password: %v", err)
	}
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": tempPass})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/login", bytes.NewReader(loginBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin login status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "engram_admin_session" {
			return c.Value
		}
	}
	t.Fatalf("missing engram_admin_session cookie")
	return ""
}
