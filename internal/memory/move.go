package memory

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"engram/internal/apperror"
	"engram/internal/auth"
	"engram/internal/security"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MoveMemoryRequest relocates an existing memory between global scope and any writable project/space.
type MoveMemoryRequest struct {
	AgentName         string `json:"agent_name"`
	ProjectContext    string `json:"project_context"`
	MemoryID          string `json:"memory_id"`
	ExpectedVersion   int64  `json:"expected_version"`
	TargetScope       string `json:"target_scope"`
	TargetProjectID   string `json:"target_project_id"`
	TargetProjectName string `json:"target_project_name"`
	IsPinned          *bool  `json:"is_pinned,omitempty"`
	IdempotencyKey    string `json:"idempotency_key"`
}

// MoveMemoryResponse returns the moved memory along with previous ownership metadata.
type MoveMemoryResponse struct {
	Memory              MemoryDetail `json:"memory"`
	PreviousScope       string       `json:"previous_scope"`
	PreviousProjectID   *uuid.UUID   `json:"previous_project_id,omitempty"`
	DuplicateCandidates []uuid.UUID  `json:"duplicate_candidates,omitempty"`
	LatestCursor        string       `json:"latest_cursor"`
}

// Move relocates a memory in-place (preserving ID and revision history) after verifying write access on both source and destination.
func (s *Service) Move(ctx context.Context, req MoveMemoryRequest, reqID string) (*MoveMemoryResponse, error) {
	access, err := s.verifyAccess(ctx, req.ProjectContext)
	if err != nil {
		return nil, err
	}
	if err := s.rateLimiter.Allow(access.principal.PrincipalID); err != nil {
		return nil, err
	}
	agentName, err := normalizeAgentName(req.AgentName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" || len(req.IdempotencyKey) > 128 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "idempotency_key is required and must be <= 128 chars")
	}
	memID, err := uuid.Parse(strings.TrimSpace(req.MemoryID))
	if err != nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "invalid memory_id uuid")
	}
	if req.ExpectedVersion <= 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "expected_version must be > 0")
	}
	targetScope := strings.ToLower(strings.TrimSpace(req.TargetScope))
	if err := security.ValidateScope(targetScope); err != nil {
		return nil, err
	}
	targetIDStr := strings.TrimSpace(req.TargetProjectID)
	targetNameStr := strings.TrimSpace(req.TargetProjectName)
	if targetScope == "global" {
		if targetIDStr != "" || targetNameStr != "" {
			return nil, apperror.New(apperror.CodeInvalidArgument, "target_project_id and target_project_name must be omitted when target_scope is 'global'")
		}
	} else {
		if targetIDStr == "" && targetNameStr == "" {
			return nil, apperror.New(apperror.CodeInvalidArgument, "target_project_id or target_project_name is required when target_scope is 'project'")
		}
		if targetIDStr != "" && targetNameStr != "" {
			return nil, apperror.New(apperror.CodeInvalidArgument, "provide either target_project_id or target_project_name, not both")
		}
	}

	reqHash := computeAgentRequestHash("memory_move", agentName, map[string]any{
		"memory_id":           memID,
		"expected_version":    req.ExpectedVersion,
		"target_scope":        targetScope,
		"target_project_id":   targetIDStr,
		"target_project_name": targetNameStr,
		"is_pinned":           req.IsPinned,
	})

	var resp MoveMemoryResponse
	err = s.runIdempotentWriteTx(ctx, access, "memory_move", req.IdempotencyKey, reqHash, &resp, func(tx pgx.Tx) error {
		srcMem, err := s.loadMemoryByIDForUpdate(ctx, tx, access.principal.TenantID, memID)
		if err != nil {
			return err
		}
		if srcMem.DeletedAt != nil {
			return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
		}

		// Verify live write permission on source container (anti-probing if unreadable).
		if srcMem.Scope == "global" {
			if !access.perms.CanReadGlobal {
				return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
			}
			if !access.perms.CanWriteGlobal {
				return apperror.New(apperror.CodeUnauthorized, "global write permission required to move global memory")
			}
		} else {
			if srcMem.ProjectID == nil {
				return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
			}
			srcRole, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, *srcMem.ProjectID, access.principal.PrincipalID)
			if err != nil {
				return err
			}
			if !auth.CanReadProject(srcRole) {
				return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
			}
			if !auth.CanWriteProject(srcRole) {
				return apperror.New(apperror.CodeUnauthorized, "writer permission on source project or space required to move memory")
			}
		}

		// Resolve and verify live write permission on destination container.
		var targetProjectID *uuid.UUID
		var targetProjectName, targetProjectKind string
		if targetScope == "global" {
			if !access.perms.CanWriteGlobal {
				return apperror.New(apperror.CodeUnauthorized, "global write permission required to move memory to global scope")
			}
		} else {
			targetProj, err := resolveActiveProjectInTx(ctx, tx, access.principal.TenantID, targetIDStr, targetNameStr)
			if err != nil {
				return err
			}
			targetRole, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, targetProj.ID, access.principal.PrincipalID)
			if err != nil {
				return err
			}
			if !auth.CanReadProject(targetRole) {
				return apperror.New(apperror.CodeProjectNotRegistered, "target project or space not found")
			}
			if !auth.CanWriteProject(targetRole) {
				return apperror.New(apperror.CodeUnauthorized, "writer permission on target project or space required to move memory")
			}
			pid := targetProj.ID
			targetProjectID = &pid
			targetProjectName = targetProj.Name
			targetProjectKind = targetProj.Kind
		}

		// Reject no-op move.
		sameLocation := srcMem.Scope == targetScope &&
			((srcMem.ProjectID == nil && targetProjectID == nil) ||
				(srcMem.ProjectID != nil && targetProjectID != nil && *srcMem.ProjectID == *targetProjectID))
		if sameLocation {
			return apperror.New(apperror.CodeInvalidArgument, "memory is already in the target scope/project")
		}

		if srcMem.Version != req.ExpectedVersion {
			if s.metrics != nil {
				s.metrics.IncVersionConflict()
			}
			return apperror.New(apperror.CodeVersionConflict, "memory version conflict").WithDetails(map[string]any{
				"memory_id":       srcMem.ID,
				"current_version": srcMem.Version,
			})
		}

		newIsPinned := srcMem.IsPinned
		if req.IsPinned != nil {
			newIsPinned = *req.IsPinned
		} else if targetScope == "global" && srcMem.Scope != "global" {
			// Avoid accidentally turning a project-pinned memory into a tenant-wide pinned rule.
			newIsPinned = false
		}

		now := time.Now().UTC()
		newVersion := srcMem.Version + 1

		if _, err := tx.Exec(ctx, `
			UPDATE memories
			SET scope = $1,
			    project_id = $2,
			    is_pinned = $3,
			    version = $4,
			    updated_by = $5,
			    updated_at = $6,
			    updated_agent = $7
			WHERE id = $8 AND tenant_id = $9
		`, targetScope, targetProjectID, newIsPinned, newVersion, access.principal.PrincipalID, now, agentName, memID, access.principal.TenantID); err != nil {
			return apperror.Wrap(apperror.CodeInternalError, "move memory", err)
		}

		prevScope := srcMem.Scope
		prevProjectID := srcMem.ProjectID

		moved := *srcMem
		moved.Scope = targetScope
		moved.ProjectID = targetProjectID
		moved.ProjectName = targetProjectName
		moved.ProjectKind = targetProjectKind
		moved.IsPinned = newIsPinned
		moved.Version = newVersion
		moved.UpdatedBy = access.principal.PrincipalID
		moved.UpdatedAt = now
		moved.UpdatedAgent = agentName

		if err := insertRevision(ctx, tx, moved, "move", access.principal.PrincipalID, reqID); err != nil {
			return err
		}

		// Emit events for both old and new scopes so subscribers on either side stay consistent.
		if _, err := s.appendEventLocked(ctx, tx, access.principal.TenantID, prevProjectID, memID, "move_out", newVersion, access.principal.PrincipalID); err != nil {
			return err
		}
		rev, err := s.appendEventLocked(ctx, tx, access.principal.TenantID, targetProjectID, memID, "move", newVersion, access.principal.PrincipalID)
		if err != nil {
			return err
		}

		dups, err := findDuplicateCandidates(ctx, tx, moved.TenantID, moved.Scope, moved.ProjectID, moved.ContentHash, moved.ID)
		if err != nil {
			return err
		}

		latestCur, err := s.signer.SignCursor(access.principal.TenantID, access.claims.ProjectID, rev)
		if err != nil {
			return err
		}

		resp = MoveMemoryResponse{
			Memory:              moved,
			PreviousScope:       prevScope,
			PreviousProjectID:   prevProjectID,
			DuplicateCandidates: dups,
			LatestCursor:        latestCur,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (s *Service) authorizeCachedMove(ctx context.Context, tx pgx.Tx, access *verifiedAccess, raw []byte) error {
	var cached MoveMemoryResponse
	if err := json.Unmarshal(raw, &cached); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "decode cached memory_move", err)
	}
	// Check live write permission on both previous and current containers.
	if cached.PreviousScope == "global" {
		if !access.perms.CanWriteGlobal {
			return apperror.New(apperror.CodeUnauthorized, "global write permission required")
		}
	} else if cached.PreviousProjectID != nil {
		role, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, *cached.PreviousProjectID, access.principal.PrincipalID)
		if err != nil {
			return err
		}
		if !auth.CanWriteProject(role) {
			return apperror.New(apperror.CodeUnauthorized, "source project write permission required")
		}
	}
	mem, err := s.loadMemoryByID(ctx, tx, access.principal.TenantID, cached.Memory.ID)
	if err != nil {
		return err
	}
	if mem.Scope == "global" {
		if !access.perms.CanWriteGlobal {
			return apperror.New(apperror.CodeUnauthorized, "global write permission required")
		}
	} else if mem.ProjectID != nil {
		role, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, *mem.ProjectID, access.principal.PrincipalID)
		if err != nil {
			return err
		}
		if !auth.CanWriteProject(role) {
			return apperror.New(apperror.CodeUnauthorized, "target project write permission required")
		}
	}
	return nil
}
