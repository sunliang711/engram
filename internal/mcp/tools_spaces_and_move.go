package mcp

// serverInstructions is published in the MCP initialize response so every connected
// client/agent automatically learns Engram's containers and workflow without manual prompt syncing.
const serverInstructions = `Engram stores durable shared memories across three container types:
1. global: cross-session preferences, workflow rules, and tenant-wide conventions (keep global clean—do NOT dump host lists, network topologies, or one-off troubleshooting logs into global).
2. repository project (kind='repository'): memories tied to a Git repository or monorepo path.
3. theme space (kind='space'): non-repository containers for infrastructure/network topology, ops/troubleshooting, cross-repo system architecture, shared tooling, or research topics.

Workflow:
- Keep the start cheap: pass include_pinned_content=true to the first memory_discover of a session to get every listed pinned memory's full body in one call; pass skip_global_index=true when later switching project or space in the same session; read several memories in one memory_read call via memory_ids; pass omit_summary=true to memory_query for wide title-only listings.
- Inside a Git repo: call memory_discover with remotes/project_marker (register via project_register if unregistered).
- Outside a Git repo or for ad-hoc ops/network/troubleshooting tasks: call memory_discover(allow_global_only=true) to read global rules and see your available spaces, or call project_list to browse all readable projects/spaces; then call memory_discover(project_name=...) to enter a space (or create one via project_register(kind='space'); if it reports SIMILAR_SPACES_EXIST, reuse a listed space unless the topic is genuinely separate).
- Macro/cross-project visibility (read-only): use memory_query(project_scope='related') to search linked projects/spaces, or memory_query(project_scope='all_readable') / project_ids for tenant-wide search; memory_read can read any memory you have read access to across projects.
- Writes: memory_create writes to global, the discovered project_context, or another writable project/space via target_project_id/target_project_name (e.g. record a network finding in an infra space while working inside a repository). memory_update/delete/promote act on memories in global or the current project_context.
- Writes are rate limited per member; on RATE_LIMITED wait details.retry_after_seconds and retry with the same idempotency_key.
- Maintenance: use project_update to rename or describe a project/space, project_link to link related projects/spaces (so memory_discover surfaces related_projects), and memory_move to relocate misplaced memories between global, projects, and spaces without losing ID or revision history.`

func projectListDefinition() map[string]any {
	return map[string]any{
		"name":        "project_list",
		"description": "List all active projects and non-repository spaces readable by the authenticated member (bird's-eye directory with descriptions, former names (aliases), memory counts, roles, and readable links). Call this when outside a Git repo, starting ad-hoc ops/network/troubleshooting work, or needing a macroscopic view of what projects and spaces exist.",
		"inputSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"kind":   map[string]any{"type": "string", "enum": []string{"repository", "space"}, "description": "Optional filter: 'repository' for code repos, 'space' for non-repository theme spaces. Omit to list both."},
				"query":  map[string]any{"type": "string", "description": "Optional keyword filter matching project/space name or description."},
				"limit":  map[string]any{"type": "integer", "description": "Maximum items to return (default 50, max 200)."},
				"offset": map[string]any{"type": "integer", "description": "Pagination offset (default 0)."},
			},
		},
	}
}

func projectUpdateDefinition() map[string]any {
	return map[string]any{
		"name":        "project_update",
		"description": "Update the name and/or description of the currently discovered project or space. Requires writer access on the project_context. Provide a concise description so agents can recognize the purpose of this project/space in project_list and discovery summaries.",
		"inputSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"agent_name":      map[string]any{"type": "string", "maxLength": 128, "description": "Optional self-reported agent name. Keep the same name on idempotent retries."},
				"project_context": map[string]any{"type": "string", "description": "Token returned by memory_discover for the target project/space."},
				"name":            map[string]any{"type": "string", "description": "Optional new project/space name (unique within tenant, <= 200 chars). The previous name is kept as an alias: it still resolves to this project/space and cannot be taken by another one."},
				"description":     map[string]any{"type": "string", "description": "Optional concise description of what belongs in this project/space (<= 500 chars)."},
				"idempotency_key": map[string]any{"type": "string", "description": "Unique request key, at most 128 bytes."},
			},
			"required": []string{"project_context", "idempotency_key"},
		},
	}
}

func projectLinkDefinition() map[string]any {
	return map[string]any{
		"name":        "project_link",
		"description": "Create, update, or remove a link from the currently discovered project/space to another readable project/space (e.g. linking a service repo to an 'infra-network' space or an upstream service). Linked projects appear as related_projects in memory_discover and are searched by memory_query(project_scope='related').",
		"inputSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"agent_name":          map[string]any{"type": "string", "maxLength": 128, "description": "Optional self-reported agent name. Keep the same name on idempotent retries."},
				"project_context":     map[string]any{"type": "string", "description": "Token returned by memory_discover for the source project/space (requires writer access)."},
				"action":              map[string]any{"type": "string", "enum": []string{"upsert", "delete"}, "description": "'upsert' (default) to add or update a link, or 'delete' to remove it."},
				"target_project_id":   map[string]any{"type": "string", "description": "UUID of the target project/space (mutually exclusive with target_project_name)."},
				"target_project_name": map[string]any{"type": "string", "description": "Name of the target project/space (mutually exclusive with target_project_id)."},
				"relation_note":       map[string]any{"type": "string", "description": "Short explanation of how the source relates to the target (<= 300 chars)."},
				"bidirectional":       map[string]any{"type": "boolean", "description": "If true, also upsert/delete the reverse link (requires writer access on both ends)."},
				"idempotency_key":     map[string]any{"type": "string", "description": "Unique request key, at most 128 bytes."},
			},
			"required": []string{"project_context", "idempotency_key"},
		},
	}
}

func memoryMoveDefinition() map[string]any {
	return map[string]any{
		"name":        "memory_move",
		"description": "Relocate an existing memory in-place between global scope, repository projects, and theme spaces (preserving its memory_id and full revision history, bumping version by 1). Unlike memory_promote (which copies a project memory to global), memory_move transfers ownership. Requires live write permission on both source and destination containers. Useful for moving misplaced infra/ops notes out of global into a dedicated space or reorganizing spaces.",
		"inputSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"agent_name":          map[string]any{"type": "string", "maxLength": 128, "description": "Optional self-reported agent name. Keep the same name on idempotent retries."},
				"project_context":     map[string]any{"type": "string", "description": "Token returned by memory_discover (project or global_only mode)."},
				"memory_id":           map[string]any{"type": "string", "description": "UUID of the memory to relocate."},
				"expected_version":    map[string]any{"type": "integer", "description": "Current version of the memory for optimistic locking."},
				"target_scope":        map[string]any{"type": "string", "enum": []string{"global", "project"}, "description": "Destination scope: 'global' or 'project' (for a repository project or theme space)."},
				"target_project_id":   map[string]any{"type": "string", "description": "Destination project/space UUID (required with target_scope='project' unless target_project_name is provided)."},
				"target_project_name": map[string]any{"type": "string", "description": "Destination project/space name (required with target_scope='project' unless target_project_id is provided)."},
				"is_pinned":           map[string]any{"type": "boolean", "description": "Optional pinned override. When moving from project/space into global without specifying is_pinned, defaults to false to avoid accidentally pinning global rules."},
				"idempotency_key":     map[string]any{"type": "string", "description": "Unique request key, at most 128 bytes."},
			},
			"required": []string{"project_context", "memory_id", "expected_version", "target_scope", "idempotency_key"},
		},
	}
}
