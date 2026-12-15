package memory_test

import (
	"fmt"
	"strings"
	"testing"

	"engram/internal/apperror"
	"engram/internal/memory"

	"github.com/google/uuid"
)

// TestSessionStartReads covers the calls that keep a session start short: discover with
// pinned bodies, discover without the global index, batch memory_read, and summary-free query.
func TestSessionStartReads(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()
	tenant, user, _, ctx := env.createTenantAndPrincipal(t, "SessionStart", "session-user", "global_writer")
	marker, hiddenMarker := uuid.New(), uuid.New()
	proj := env.registerProject(t, tenant, "session-repo", &marker, "", "")
	hidden := env.registerProject(t, tenant, "session-hidden", &hiddenMarker, "", "")
	env.addProjectMember(t, proj, user, "writer")
	env.addProjectMember(t, hidden, user, "writer")

	disc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectMarker: marker.String()})
	if err != nil {
		t.Fatal(err)
	}
	hiddenDisc, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectMarker: hiddenMarker.String()})
	if err != nil {
		t.Fatal(err)
	}

	longBody := "# Rule\n\n" + strings.Repeat("长正文内容。", 200)
	create := func(c memory.CreateRequest) memory.MemoryDetail {
		t.Helper()
		c.IdempotencyKey = uuid.NewString()
		res, err := env.svc.Create(ctx, c, c.IdempotencyKey)
		if err != nil {
			t.Fatalf("create %q: %v", c.Title, err)
		}
		return res.Memory
	}
	globalPinned := create(memory.CreateRequest{ProjectContext: disc.ProjectContext, Scope: "global", Category: "workflow", Title: "Global pinned", Content: longBody, IsPinned: true})
	globalRecent := create(memory.CreateRequest{ProjectContext: disc.ProjectContext, Scope: "global", Category: "workflow", Title: "Global recent", Content: longBody})
	projectPinned := create(memory.CreateRequest{ProjectContext: disc.ProjectContext, Scope: "project", Category: "workflow", Title: "Project pinned", Content: "project body", IsPinned: true})
	deleted := create(memory.CreateRequest{ProjectContext: disc.ProjectContext, Scope: "project", Category: "workflow", Title: "Deleted", Content: "gone"})
	if _, err := env.svc.Delete(ctx, memory.DeleteRequest{ProjectContext: disc.ProjectContext, MemoryID: deleted.ID.String(), ExpectedVersion: deleted.Version, IdempotencyKey: "del"}, "del"); err != nil {
		t.Fatal(err)
	}
	unreadable := create(memory.CreateRequest{ProjectContext: hiddenDisc.ProjectContext, Scope: "project", Category: "workflow", Title: "Hidden", Content: "secret"})
	if _, err := env.database.Pool.Exec(env.ctx, `DELETE FROM project_members WHERE project_id=$1 AND principal_id=$2`, hidden, user); err != nil {
		t.Fatal(err)
	}

	t.Run("discover returns pinned bodies on request", func(t *testing.T) {
		got, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectMarker: marker.String(), IncludePinnedContent: true})
		if err != nil {
			t.Fatal(err)
		}
		if got.GlobalIndex == nil || len(got.GlobalIndex.Pinned) != 1 {
			t.Fatalf("expected one global pinned entry, got %+v", got.GlobalIndex)
		}
		gp := got.GlobalIndex.Pinned[0]
		if gp.ID != globalPinned.ID || gp.Content != longBody || gp.Summary != "" {
			t.Fatalf("global pinned entry should carry the full body and no summary: %+v", gp)
		}
		if len(got.GlobalIndex.Recent) != 1 || got.GlobalIndex.Recent[0].ID != globalRecent.ID || got.GlobalIndex.Recent[0].Content != "" || got.GlobalIndex.Recent[0].Summary == "" {
			t.Fatalf("recent entries keep summaries: %+v", got.GlobalIndex.Recent)
		}
		if got.ProjectIndex == nil || len(got.ProjectIndex.Pinned) != 1 || got.ProjectIndex.Pinned[0].Content != "project body" {
			t.Fatalf("project pinned entry should carry the full body: %+v", got.ProjectIndex)
		}

		plain, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectMarker: marker.String()})
		if err != nil {
			t.Fatal(err)
		}
		if plain.GlobalIndex.Pinned[0].Content != "" || plain.GlobalIndex.Pinned[0].Summary == "" {
			t.Fatalf("default discover keeps pinned summaries only: %+v", plain.GlobalIndex.Pinned[0])
		}
	})

	t.Run("discover can skip the global index", func(t *testing.T) {
		got, err := env.svc.Discover(ctx, memory.DiscoverRequest{ProjectMarker: marker.String(), SkipGlobalIndex: true})
		if err != nil {
			t.Fatal(err)
		}
		if got.GlobalIndex != nil {
			t.Fatalf("global_index should be omitted, got %+v", got.GlobalIndex)
		}
		if got.ProjectIndex == nil || got.ProjectIndex.TotalCount != 1 {
			t.Fatalf("project_index still expected, got %+v", got.ProjectIndex)
		}
	})

	t.Run("batch read keeps order and reports unreadable ids together", func(t *testing.T) {
		missing := uuid.New()
		got, err := env.svc.ReadMany(ctx, memory.ReadRequest{
			ProjectContext: disc.ProjectContext,
			MemoryIDs: []string{
				projectPinned.ID.String(), missing.String(), globalPinned.ID.String(),
				deleted.ID.String(), unreadable.ID.String(), projectPinned.ID.String(),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Memories) != 2 || got.Memories[0].ID != projectPinned.ID || got.Memories[1].ID != globalPinned.ID || got.Memories[1].Content != longBody {
			t.Fatalf("unexpected memories: %+v", got.Memories)
		}
		want := []string{missing.String(), deleted.ID.String(), unreadable.ID.String()}
		if fmt.Sprint(got.NotFound) != fmt.Sprint(want) {
			t.Fatalf("not_found = %v, want %v", got.NotFound, want)
		}
		if got.LatestCursor == "" {
			t.Fatal("expected latest_cursor")
		}
	})

	t.Run("batch read validates its arguments", func(t *testing.T) {
		version := int64(1)
		tooMany := make([]string, memory.MaxReadManyIDs+1)
		for i := range tooMany {
			tooMany[i] = uuid.NewString()
		}
		for name, req := range map[string]memory.ReadRequest{
			"with memory_id": {MemoryID: projectPinned.ID.String(), MemoryIDs: []string{globalPinned.ID.String()}},
			"with version":   {MemoryIDs: []string{globalPinned.ID.String()}, Version: &version},
			"invalid id":     {MemoryIDs: []string{"not-a-uuid"}},
			"too many":       {MemoryIDs: tooMany},
			"empty":          {},
		} {
			req.ProjectContext = disc.ProjectContext
			_, err := env.svc.ReadMany(ctx, req)
			if err == nil {
				t.Fatalf("%s: expected an error", name)
			}
			assertAppErrorCode(t, err, apperror.CodeInvalidArgument)
		}
	})

	t.Run("query can omit summaries", func(t *testing.T) {
		got, err := env.svc.Query(ctx, memory.QueryRequest{ProjectContext: disc.ProjectContext, Query: "", OmitSummary: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Items) < 3 {
			t.Fatalf("expected global and project items, got %+v", got.Items)
		}
		for _, item := range got.Items {
			if item.Summary != "" || item.Title == "" {
				t.Fatalf("expected title-only item, got %+v", item)
			}
		}
	})
}
