package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"engram/internal/apperror"

	"github.com/google/uuid"
)

// loadReadableMemory loads a memory, including a soft-deleted one, when the caller has live
// read permission on it. A memory the caller cannot read reports MEMORY_NOT_FOUND, the same
// as a missing one, so reads cannot probe for memories outside the caller's grants.
func (s *Service) loadReadableMemory(ctx context.Context, access *verifiedAccess, memID uuid.UUID) (*MemoryDetail, error) {
	detail, err := s.loadMemoryByID(ctx, s.pool, access.principal.TenantID, memID)
	if err != nil {
		return nil, err
	}
	canRead, err := s.canReadMemoryAuthorized(ctx, s.pool, access, detail)
	if err != nil {
		return nil, err
	}
	if !canRead {
		return nil, apperror.New(apperror.CodeMemoryNotFound, "memory not found")
	}
	return detail, nil
}

// ReadMany implements the batch form of memory_read: the latest version of up to
// MaxReadManyIDs memories in request order. Duplicate IDs are read once. Missing, deleted,
// and unreadable memories are listed together in NotFound instead of failing the call.
func (s *Service) ReadMany(ctx context.Context, req ReadRequest) (*ReadManyResponse, error) {
	access, err := s.verifyAccess(ctx, req.ProjectContext)
	if err != nil {
		return nil, err
	}
	ids, err := parseReadManyIDs(req)
	if err != nil {
		return nil, err
	}

	resp := &ReadManyResponse{Memories: make([]MemoryDetail, 0, len(ids))}
	for _, id := range ids {
		detail, err := s.loadReadableMemory(ctx, access, id)
		if err != nil {
			var appErr *apperror.Error
			if errors.As(err, &appErr) && appErr.Code == apperror.CodeMemoryNotFound {
				resp.NotFound = append(resp.NotFound, id.String())
				continue
			}
			return nil, err
		}
		if detail.DeletedAt != nil {
			resp.NotFound = append(resp.NotFound, id.String())
			continue
		}
		resp.Memories = append(resp.Memories, *detail)
	}

	resp.LatestCursor, err = s.getLatestCursor(ctx, access.principal.TenantID, access.claims.ProjectID)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// parseReadManyIDs validates a batch read request and returns its distinct IDs in request order.
func parseReadManyIDs(req ReadRequest) ([]uuid.UUID, error) {
	if strings.TrimSpace(req.MemoryID) != "" {
		return nil, apperror.New(apperror.CodeInvalidArgument, "memory_id and memory_ids are mutually exclusive")
	}
	if req.Version != nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "version cannot be combined with memory_ids; read historical versions one memory at a time")
	}
	if len(req.MemoryIDs) == 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "memory_ids must not be empty")
	}
	seen := make(map[uuid.UUID]struct{}, len(req.MemoryIDs))
	ids := make([]uuid.UUID, 0, len(req.MemoryIDs))
	for _, raw := range req.MemoryIDs {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid memory_ids entry: "+raw)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) > MaxReadManyIDs {
		return nil, apperror.New(apperror.CodeInvalidArgument, fmt.Sprintf("memory_ids accepts at most %d distinct ids per call", MaxReadManyIDs))
	}
	return ids, nil
}
