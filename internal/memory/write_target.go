package memory

import (
	"context"
	"encoding/json"
	"strings"

	"engram/internal/apperror"
	"engram/internal/auth"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// resolveCreateTarget picks the container a new memory is written to: global, the discovered
// project_context, or an explicitly named writable project/space. It returns the project ID for
// scope 'project' and nil for scope 'global'.
func (s *Service) resolveCreateTarget(ctx context.Context, access *verifiedAccess, req CreateRequest) (*uuid.UUID, error) {
	targetID := strings.TrimSpace(req.TargetProjectID)
	targetName := strings.TrimSpace(req.TargetProjectName)
	if targetID != "" && targetName != "" {
		return nil, apperror.New(apperror.CodeInvalidArgument, "provide either target_project_id or target_project_name, not both")
	}
	if req.Scope == "global" {
		if targetID != "" || targetName != "" {
			return nil, apperror.New(apperror.CodeInvalidArgument, "target_project_id and target_project_name must be omitted when scope is 'global'")
		}
		if !access.perms.CanWriteGlobal {
			return nil, apperror.New(apperror.CodeUnauthorized, "global write permission required to create global memory")
		}
		return nil, nil
	}

	if targetID == "" && targetName == "" {
		if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || !access.perms.CanWriteProject {
			return nil, apperror.New(apperror.CodeUnauthorized, "project write permission required to create project memory; pass target_project_id or target_project_name, or call memory_discover to enter the target project or space first")
		}
		pid := *access.claims.ProjectID
		return &pid, nil
	}

	target, err := resolveActiveProjectInTx(ctx, s.pool, access.principal.TenantID, targetID, targetName)
	if err != nil {
		return nil, err
	}
	if err := s.requireLiveWriteAccess(ctx, s.pool, access, "project", &target.ID); err != nil {
		return nil, err
	}
	return &target.ID, nil
}

// requireLiveWriteAccess checks the caller's current write permission on a container: global
// scope, the discovered project (permissions loaded for this call), or any other project/space
// by live membership. Unreadable projects report PROJECT_NOT_REGISTERED to avoid probing.
func (s *Service) requireLiveWriteAccess(ctx context.Context, q rowQuerier, access *verifiedAccess, scope string, projectID *uuid.UUID) error {
	if scope == "global" {
		if !access.perms.CanWriteGlobal {
			return apperror.New(apperror.CodeUnauthorized, "global write permission required")
		}
		return nil
	}
	if projectID == nil {
		return apperror.New(apperror.CodeInvalidArgument, "project scope requires a target project")
	}
	if access.claims.Mode == auth.ModeProject && access.claims.ProjectID != nil && *access.claims.ProjectID == *projectID {
		if !access.perms.CanWriteProject {
			return apperror.New(apperror.CodeUnauthorized, "project write permission required")
		}
		return nil
	}
	role, err := getProjectRoleInTx(ctx, q, access.principal.TenantID, *projectID, access.principal.PrincipalID)
	if err != nil {
		return err
	}
	if !auth.CanReadProject(role) {
		return apperror.New(apperror.CodeProjectNotRegistered, "target project or space not found")
	}
	if !auth.CanWriteProject(role) {
		return apperror.New(apperror.CodeUnauthorized, "writer permission on target project or space required")
	}
	return nil
}

// authorizeCachedCreate re-checks live write permission on the container that now holds a
// memory created by a replayed memory_create, which may be outside the current project_context.
func (s *Service) authorizeCachedCreate(ctx context.Context, tx pgx.Tx, access *verifiedAccess, raw []byte) error {
	var cached WriteMemoryResponse
	if err := json.Unmarshal(raw, &cached); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "decode cached memory_create", err)
	}
	mem, err := s.loadMemoryByID(ctx, tx, access.principal.TenantID, cached.Memory.ID)
	if err != nil {
		return err
	}
	readable, err := s.canReadMemoryAuthorized(ctx, tx, access, mem)
	if err != nil {
		return err
	}
	if !readable {
		return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
	}
	return s.requireLiveWriteAccess(ctx, tx, access, mem.Scope, mem.ProjectID)
}
