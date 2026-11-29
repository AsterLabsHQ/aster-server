package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

const (
	maxProjectRoleDefaultBindings = 200
	maxProjectRoleDefaultMembers  = 50
)

type ProjectRoleDefaultBinding struct {
	Key       string   `json:"key"`
	MemberIDs []string `json:"memberIds"`
}

type ProjectRoleDefaultBindings struct {
	Revision       int64                       `json:"revision"`
	ConfigRevision int64                       `json:"configRevision"`
	Keys           []string                    `json:"keys"`
	Bindings       []ProjectRoleDefaultBinding `json:"bindings"`
	Candidates     []Member                    `json:"candidates"`
}

type ReplaceProjectRoleDefaultBindingsInput struct {
	ExpectedRevision       int64                       `json:"expectedRevision"`
	ExpectedConfigRevision *int64                      `json:"expectedConfigRevision,omitempty"`
	Bindings               []ProjectRoleDefaultBinding `json:"bindings"`
}

func (s *Store) ProjectRoleDefaultBindings(ctx context.Context, actor Principal, projectID string) (ProjectRoleDefaultBindings, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	defer tx.Rollback()
	configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, configRevision)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	result, err := loadProjectRoleDefaultBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	result.ConfigRevision = configRevision
	addCurrentRoleDefaultKeys(&result, projectRoleDefaultKeyLimits(release))
	result.Candidates, err = activeRoleDefaultCandidates(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	return result, tx.Commit()
}

func (s *Store) ReplaceProjectRoleDefaultBindings(ctx context.Context, actor Principal, projectID string, input ReplaceProjectRoleDefaultBindingsInput) (ProjectRoleDefaultBindings, error) {
	if input.ExpectedRevision < 0 || input.Bindings == nil || len(input.Bindings) > maxProjectRoleDefaultBindings {
		return ProjectRoleDefaultBindings{}, invalid("invalid_role_default_bindings", "请提供有效的人员映射修订和最多 200 个映射键")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return ProjectRoleDefaultBindings{}, invalid("invalid_revision", "请提供有效的项目配置修订")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, true)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != configRevision {
		return ProjectRoleDefaultBindings{}, conflict("stale_config_revision", "项目配置已更新，请刷新工作区后再保存人员映射")
	}
	current, err := loadProjectRoleDefaultBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	if current.Revision != input.ExpectedRevision {
		return ProjectRoleDefaultBindings{}, conflict("stale_role_defaults_revision", "角色默认人员映射已更新，请刷新后再保存")
	}
	current.ConfigRevision = configRevision
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, configRevision)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	limits := projectRoleDefaultKeyLimits(release)
	bindings, members, err := normalizeProjectRoleDefaultBindings(input.Bindings, limits)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	if err := checkActiveRoleDefaultMembers(ctx, tx, actor.TenantID, projectID, members); err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	addCurrentRoleDefaultKeys(&current, limits)
	current.Candidates, err = activeRoleDefaultCandidates(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	if slices.EqualFunc(current.Bindings, bindings, func(a, b ProjectRoleDefaultBinding) bool {
		return a.Key == b.Key && slices.Equal(a.MemberIDs, b.MemberIDs)
	}) {
		return current, tx.Commit()
	}
	current.Bindings = bindings
	current.Revision++
	if err := persistRoleDefaultBindings(ctx, tx, actor, projectID, current); err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	return current, tx.Commit()
}

func loadProjectRoleDefaultBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (ProjectRoleDefaultBindings, error) {
	result := ProjectRoleDefaultBindings{Keys: []string{}, Bindings: []ProjectRoleDefaultBinding{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_role_default_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, projectID).Scan(&result.Revision); err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (ProjectRoleDefaultBinding, error) {
		var binding ProjectRoleDefaultBinding
		var members []byte
		if err := row.Scan(&binding.Key, &members); err != nil {
			return ProjectRoleDefaultBinding{}, err
		}
		err := json.Unmarshal(members, &binding.MemberIDs)
		return binding, err
	}, `SELECT b.binding_key, jsonb_agg(b.member_id ORDER BY b.member_id COLLATE "C")
		FROM project_role_default_binding_members b
		JOIN tenant_members m ON (m.tenant_id, m.id) = (b.tenant_id, b.member_id)
		WHERE b.tenant_id = $1 AND b.project_id = $2 AND m.disabled_at IS NULL
		GROUP BY b.binding_key ORDER BY b.binding_key COLLATE "C"`, tenantID, projectID)
	if err != nil {
		return ProjectRoleDefaultBindings{}, err
	}
	result.Bindings = items
	return result, nil
}

func projectRoleDefaultKeyLimits(release *SpaceRelease) map[string]int {
	limits := make(map[string]int)
	if release == nil {
		return limits
	}
	roles := indexBy(release.Configuration.Roles, func(role SpaceRole) string { return role.ID })
	for _, kind := range release.Configuration.Types {
		for _, rule := range kind.RoleDefaultRules {
			if !roles[rule.RoleID].Multiple {
				limits[rule.BindingKey] = 1
			} else if _, exists := limits[rule.BindingKey]; !exists {
				limits[rule.BindingKey] = maxProjectRoleDefaultMembers
			}
		}
	}
	for _, workflow := range release.Configuration.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.AssigneeDefaults == nil || effectiveNodeAssigneeMode(node) != NodeAssigneeModeDirect {
				continue
			}
			for _, rule := range node.AssigneeDefaults.Rules {
				if _, exists := limits[rule.BindingKey]; rule.BindingKey != "" && !exists {
					limits[rule.BindingKey] = maxProjectRoleDefaultMembers
				}
			}
			if fallback := node.AssigneeDefaults.Fallback; fallback != nil && fallback.BindingKey != "" {
				if _, exists := limits[fallback.BindingKey]; !exists {
					limits[fallback.BindingKey] = maxProjectRoleDefaultMembers
				}
			}
		}
	}
	return limits
}

func addCurrentRoleDefaultKeys(result *ProjectRoleDefaultBindings, limits map[string]int) {
	result.Keys = slices.AppendSeq(result.Keys, maps.Keys(limits))
	slices.Sort(result.Keys)
	result.Bindings = slices.DeleteFunc(result.Bindings, func(binding ProjectRoleDefaultBinding) bool {
		return limits[binding.Key] == 0
	})
}

func normalizeProjectRoleDefaultBindings(input []ProjectRoleDefaultBinding, limits map[string]int) ([]ProjectRoleDefaultBinding, []string, error) {
	keys := make(map[string]bool, len(input))
	memberSet := make(map[string]bool)
	bindings := make([]ProjectRoleDefaultBinding, 0, len(input))
	for _, binding := range input {
		limit := limits[binding.Key]
		if limit == 0 || keys[binding.Key] || binding.MemberIDs == nil {
			return nil, nil, invalid("invalid_role_default_bindings", "人员映射须使用当前项目配置中有效且不重复的映射键及人员列表")
		}
		if len(binding.MemberIDs) > limit {
			return nil, nil, invalid("invalid_role_default_bindings", "映射键「"+binding.Key+"」超出了对应角色允许的人数")
		}
		keys[binding.Key] = true
		binding.MemberIDs = slices.Clone(binding.MemberIDs)
		slices.Sort(binding.MemberIDs)
		for i, memberID := range binding.MemberIDs {
			if !configIdentifier.MatchString(memberID) || (i > 0 && binding.MemberIDs[i-1] == memberID) {
				return nil, nil, invalid("invalid_role_default_bindings", "同一映射键须使用有效且不重复的人员标识")
			}
			memberSet[memberID] = true
		}
		if len(binding.MemberIDs) > 0 {
			bindings = append(bindings, binding)
		}
	}
	slices.SortFunc(bindings, func(a, b ProjectRoleDefaultBinding) int {
		return cmp.Compare(a.Key, b.Key)
	})
	return bindings, slices.Collect(maps.Keys(memberSet)), nil
}

func checkActiveRoleDefaultMembers(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	data, err := json.Marshal(memberIDs)
	if err != nil {
		return err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jsonb_array_elements_text($3::jsonb) AS wanted(member_id)
		JOIN project_members p ON p.tenant_id = $1 AND p.project_id = $2 AND p.member_id = wanted.member_id
		JOIN tenant_members m ON (m.tenant_id, m.id) = (p.tenant_id, p.member_id)
		WHERE m.disabled_at IS NULL`, tenantID, projectID, string(data)).Scan(&count); err != nil {
		return err
	}
	if count != len(memberIDs) {
		return invalid("invalid_role_default_bindings", "默认人员必须是当前项目中启用的成员")
	}
	return nil
}

func activeRoleDefaultCandidates(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]Member, error) {
	return queryRows(ctx, tx, scanMember, `SELECT p.member_id, COALESCE(m.display_name, u.display_name) FROM project_members p
		JOIN tenant_members m ON (m.tenant_id, m.id) = (p.tenant_id, p.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE p.tenant_id = $1 AND p.project_id = $2 AND m.disabled_at IS NULL ORDER BY COALESCE(m.display_name, u.display_name), p.member_id`, tenantID, projectID)
}

func checkProjectRoleDefaultAdoption(bindings ProjectRoleDefaultBindings, limits map[string]int) error {
	for _, binding := range bindings.Bindings {
		if limit := limits[binding.Key]; limit > 0 && len(binding.MemberIDs) > limit {
			return conflict("role_default_bindings_incompatible", "目标版本中的映射键「"+binding.Key+"」用于单人角色，请先调整项目默认人员")
		}
	}
	return nil
}

func pruneProjectRoleDefaultBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error {
	retained := slices.AppendSeq(make([]string, 0, len(limits)), maps.Keys(limits))
	keys, err := json.Marshal(retained)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM project_role_default_binding_members b WHERE b.tenant_id = $1 AND b.project_id = $2
		AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements_text($3::jsonb) AS retained(key)
			WHERE retained.key = b.binding_key) RETURNING 1
	) UPDATE project_role_default_binding_revisions SET revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND EXISTS (SELECT 1 FROM removed)`, tenantID, projectID, string(keys))
	return err
}

func persistRoleDefaultBindings(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, result ProjectRoleDefaultBindings) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_role_default_binding_revisions (tenant_id, project_id, revision)
		VALUES ($1, $2, $3) ON CONFLICT (tenant_id, project_id) DO UPDATE SET revision = excluded.revision`,
		actor.TenantID, projectID, result.Revision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_role_default_binding_members WHERE tenant_id = $1 AND project_id = $2`, actor.TenantID, projectID); err != nil {
		return err
	}
	members := make(map[string][]string, len(result.Bindings))
	keys := make([]string, 0, len(result.Bindings))
	for _, binding := range result.Bindings {
		members[binding.Key] = binding.MemberIDs
		keys = append(keys, binding.Key)
	}
	payload, err := json.Marshal(members)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_role_default_binding_members (tenant_id, project_id, binding_key, member_id)
		SELECT $1, $2, binding.key, member.id FROM jsonb_each($3::jsonb) AS binding(key, member_ids)
		CROSS JOIN LATERAL jsonb_array_elements_text(binding.member_ids) AS member(id)`, actor.TenantID, projectID, string(payload)); err != nil {
		return err
	}
	return appendEvent(ctx, tx, actor, projectID, "project.role_default_bindings_updated",
		eventResource{Type: "project_role_default_bindings", ID: projectID, Revision: result.Revision}, map[string]any{
			"revision": result.Revision, "bindingKeys": keys,
		})
}

func clearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	_, err := tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM project_role_default_binding_members WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3 RETURNING 1
	) UPDATE project_role_default_binding_revisions SET revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND EXISTS (SELECT 1 FROM removed)`, tenantID, projectID, memberID)
	return err
}
