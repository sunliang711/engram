package admin

import (
	"testing"
	"time"

	"engram/internal/project"

	"github.com/google/uuid"
)

func TestSnapshotAndKnowledgeArchivePreserveSpacesAndLinks(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	tid := uuid.New()
	repoID := uuid.New()
	spaceID := uuid.New()

	payload := SnapshotPayload{
		Tenants: []snapshotTenant{
			{ID: tid, Name: "default", Status: "active", CreatedAt: now},
		},
		Projects: []snapshotProject{
			{ID: repoID, TenantID: tid, Name: "engram", Kind: project.KindRepository, Description: "Memory server", Status: "active", CreatedAt: now, UpdatedAt: now},
			{ID: spaceID, TenantID: tid, Name: "infra-network", Kind: project.KindSpace, Description: "LAN & Tailscale topology", Status: "active", CreatedAt: now, UpdatedAt: now},
		},
		ProjectLinks: []snapshotProjectLink{
			{TenantID: tid, SourceProjectID: repoID, TargetProjectID: spaceID, RelationNote: "Runs on homelab infra", CreatedAt: now, UpdatedAt: now},
		},
	}

	raw, manifest, err := EncodeSnapshotArchive(payload, "", now)
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	if manifest.Counts.ProjectLinks != 1 {
		t.Fatalf("expected manifest.Counts.ProjectLinks=1, got %d", manifest.Counts.ProjectLinks)
	}
	_, decoded, err := DecodeSnapshotArchive(raw, "")
	if err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if len(decoded.Projects) != 2 || decoded.Projects[1].Kind != project.KindSpace || decoded.Projects[1].Description != "LAN & Tailscale topology" {
		t.Fatalf("decoded projects mismatch: %+v", decoded.Projects)
	}
	if len(decoded.ProjectLinks) != 1 || decoded.ProjectLinks[0].RelationNote != "Runs on homelab infra" {
		t.Fatalf("decoded project links mismatch: %+v", decoded.ProjectLinks)
	}

	kbPayload := KnowledgeBundlePayload{
		Tenants:      payload.Tenants,
		Projects:     payload.Projects,
		ProjectLinks: payload.ProjectLinks,
	}
	kbRaw, kbManifest, err := EncodeKnowledgeArchive(kbPayload, "", now)
	if err != nil {
		t.Fatalf("encode knowledge bundle: %v", err)
	}
	if kbManifest.Counts.ProjectLinks != 1 {
		t.Fatalf("expected kb manifest.Counts.ProjectLinks=1, got %d", kbManifest.Counts.ProjectLinks)
	}
	kbArchive, err := DecodeMigrationArchive(kbRaw, "")
	if err != nil {
		t.Fatalf("decode knowledge bundle: %v", err)
	}
	if kbArchive.KnowledgeBundle == nil || len(kbArchive.KnowledgeBundle.ProjectLinks) != 1 || kbArchive.KnowledgeBundle.Projects[1].Kind != project.KindSpace {
		t.Fatalf("decoded knowledge bundle mismatch: %+v", kbArchive.KnowledgeBundle)
	}
}
