package mcp

// projectRegisterDefinition describes explicit repository or theme space registration independently of memory writes.
func projectRegisterDefinition() map[string]any {
	return map[string]any{
		"name":        "project_register",
		"description": "Register an unregistered Git repository (kind='repository', default) or create a non-repository theme space (kind='space', e.g. for infra/network topology, ops/troubleshooting, cross-repo domain architecture, or shared tooling) in the authenticated tenant. Requires the member's independent can_create_project permission; grants the creator writer access only to the new project/space. Call memory_discover afterward before writing memories. Never use it to obtain access to an existing project.",
		"inputSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"name":        map[string]any{"type": "string", "description": "Unique project or space name within the tenant; at most 200 characters."},
				"kind":        map[string]any{"type": "string", "enum": []string{"repository", "space"}, "description": "Container kind: 'repository' (default, bound to Git remotes or marker) or 'space' (non-repository theme space)."},
				"description": map[string]any{"type": "string", "description": "Optional concise description of what belongs in this project/space (<= 500 characters). Strongly recommended for spaces."},
				"remotes": map[string]any{
					"type": "array", "maxItems": 32,
					"description": "Current repository Git remotes. Required for kind='repository' unless project_marker is provided; must be omitted for kind='space'.",
					"items": map[string]any{
						"type": "object", "additionalProperties": false,
						"properties": map[string]any{
							"name": map[string]any{"type": "string"},
							"url":  map[string]any{"type": "string"},
						},
						"required": []string{"name", "url"},
					},
				},
				"workspace_path":    map[string]any{"type": "string", "description": "Optional persistent monorepo directory for Git remote mappings, relative to the Git root. Requires remotes when nonempty; omit for marker-only registration or spaces. Never an absolute local path."},
				"project_marker":    map[string]any{"type": "string", "description": "Existing .engram-project UUID, if any; otherwise a marker is generated for repositories (optional/omitted for spaces)."},
				"confirm_new_space": map[string]any{"type": "boolean", "description": "For kind='space' only. Registration fails with SIMILAR_SPACES_EXIST (details.similar_spaces) when readable spaces with similar names or descriptions exist; prefer reusing one of them, and set true only to create a genuinely separate space. Retrying with the same idempotency_key is allowed."},
				"idempotency_key":   map[string]any{"type": "string", "description": "Unique request key, at most 128 bytes. Reuse with the same arguments when retrying."},
			},
			"required": []string{"name", "idempotency_key"},
		},
	}
}
