package workitem

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

const (
	maxProjectRoleDefaultBindings = 200
	maxProjectRoleDefaultMembers  = 50
	nodeAssigneeModeRoleLinked    = "role_linked"
	nodeAssigneeModeDirect        = "direct"
)

type roleDefaultBindingsWriter struct{}

func (roleDefaultBindingsWriter) KeyLimits(definition *configmodel.ProjectDefinition) map[string]int {
	return ProjectRoleDefaultKeyLimits(definition)
}

func (roleDefaultBindingsWriter) CheckAdoption(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error {
	return CheckProjectRoleDefaultAdoptionTx(ctx, tx, tenantID, projectID, limits)
}

func (roleDefaultBindingsWriter) PruneBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error {
	return PruneProjectRoleDefaultBindingsTx(ctx, tx, tenantID, projectID, limits)
}

func (roleDefaultBindingsWriter) ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return ClearProjectRoleDefaultMemberTx(ctx, tx, tenantID, projectID, memberID)
}

// ProjectRoleDefaultBindings returns a project's current role default bindings,
// configured binding keys, and active project member candidates.
func (s *Service) ProjectRoleDefaultBindings(ctx context.Context, actor workitembiz.Actor, projectID string) (workitembiz.ProjectRoleDefaultBindings, error) {
	var result workitembiz.ProjectRoleDefaultBindings
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, configRevision)
		if err != nil {
			return err
		}
		loaded, err := loadProjectRoleDefaultBindings(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		loaded.ConfigRevision = configRevision
		addCurrentRoleDefaultKeys(&loaded, ProjectRoleDefaultKeyLimits(&definition))
		loaded.Candidates, err = activeRoleDefaultCandidates(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		result = loaded
		return nil
	})
	if err != nil {
		return workitembiz.ProjectRoleDefaultBindings{}, err
	}
	return result, nil
}

// ReplaceProjectRoleDefaultBindings replaces a project's role default bindings
// under optimistic revision concurrency and emits project.role_default_bindings_updated.
func (s *Service) ReplaceProjectRoleDefaultBindings(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.ReplaceProjectRoleDefaultBindingsInput) (workitembiz.ProjectRoleDefaultBindings, error) {
	if input.ExpectedRevision < 0 || input.Bindings == nil || len(input.Bindings) > maxProjectRoleDefaultBindings {
		return workitembiz.ProjectRoleDefaultBindings{}, invalid("invalid_role_default_bindings", "请提供有效的人员映射修订和最多 200 个映射键")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return workitembiz.ProjectRoleDefaultBindings{}, invalid("invalid_revision", "请提供有效的项目配置修订")
	}
	var result workitembiz.ProjectRoleDefaultBindings
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != configRevision {
			return conflict("stale_config_revision", "项目配置已更新，请刷新工作区后再保存人员映射")
		}
		current, err := loadProjectRoleDefaultBindings(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		if current.Revision != input.ExpectedRevision {
			return conflict("stale_role_defaults_revision", "角色默认人员映射已更新，请刷新后再保存")
		}
		current.ConfigRevision = configRevision
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, configRevision)
		if err != nil {
			return err
		}
		limits := ProjectRoleDefaultKeyLimits(&definition)
		bindings, members, err := normalizeProjectRoleDefaultBindings(input.Bindings, limits)
		if err != nil {
			return err
		}
		if err := checkActiveRoleDefaultMembers(ctx, tx, actor.TenantID(), projectID, members); err != nil {
			return err
		}
		addCurrentRoleDefaultKeys(&current, limits)
		current.Candidates, err = activeRoleDefaultCandidates(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		if slices.EqualFunc(current.Bindings, bindings, func(a, b workitembiz.ProjectRoleDefaultBinding) bool {
			return a.Key == b.Key && slices.Equal(a.MemberIDs, b.MemberIDs)
		}) {
			result = current
			return nil
		}
		current.Bindings = bindings
		current.Revision++
		if err := s.persistRoleDefaultBindings(ctx, tx, actor, projectID, current); err != nil {
			return err
		}
		result = current
		return nil
	})
	if err != nil {
		return workitembiz.ProjectRoleDefaultBindings{}, err
	}
	return result, nil
}

// ProjectRoleDefaultKeyLimits returns the maximum allowed default members for
// every binding key referenced by definition.
func ProjectRoleDefaultKeyLimits(definition *configmodel.ProjectDefinition) map[string]int {
	limits := make(map[string]int)
	if definition == nil {
		return limits
	}
	roles := make(map[string]configmodel.ProjectRoleDefinition, len(definition.Roles))
	for _, role := range definition.Roles {
		roles[role.ID] = role
	}
	for _, kind := range definition.Types {
		for _, rule := range kind.RoleDefaultRules {
			if !roles[rule.RoleID].Multiple {
				limits[rule.BindingKey] = 1
			} else if _, exists := limits[rule.BindingKey]; !exists {
				limits[rule.BindingKey] = maxProjectRoleDefaultMembers
			}
		}
	}
	for _, workflow := range definition.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.AssigneeDefaults == nil || effectiveNodeAssigneeMode(node) != nodeAssigneeModeDirect {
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

func effectiveNodeAssigneeMode(node configmodel.ProjectWorkflowNode) string {
	if node.AssigneeMode == "" {
		return nodeAssigneeModeRoleLinked
	}
	return node.AssigneeMode
}

// CheckProjectRoleDefaultAdoptionTx verifies that existing role default bindings
// do not violate any single-member limits in limits.
func CheckProjectRoleDefaultAdoptionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error {
	bindings, err := loadProjectRoleDefaultBindings(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	for _, binding := range bindings.Bindings {
		if limit := limits[binding.Key]; limit > 0 && len(binding.MemberIDs) > limit {
			return conflict("role_default_bindings_incompatible", "目标版本中的映射键「"+binding.Key+"」用于单人角色，请先调整项目默认人员")
		}
	}
	return nil
}

// PruneProjectRoleDefaultBindingsTx removes binding keys absent from limits and
// increments the revision when any binding member row was pruned.
func PruneProjectRoleDefaultBindingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error {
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

// ClearProjectRoleDefaultMemberTx removes memberID from project role default
// bindings and increments the revision inside the caller's write transaction.
func ClearProjectRoleDefaultMemberTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	_, err := tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM project_role_default_binding_members WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3 RETURNING 1
	) UPDATE project_role_default_binding_revisions SET revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND EXISTS (SELECT 1 FROM removed)`, tenantID, projectID, memberID)
	return err
}

func loadProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (configmodel.ProjectDefinition, error) {
	var definition configmodel.ProjectDefinition
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return definition, missing("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return definition, err
	}
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return definition, err
	}
	definition.Revision = revision
	return definition, nil
}

func loadProjectRoleDefaultBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (workitembiz.ProjectRoleDefaultBindings, error) {
	result := workitembiz.ProjectRoleDefaultBindings{Keys: []string{}, Bindings: []workitembiz.ProjectRoleDefaultBinding{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM project_role_default_binding_revisions
		WHERE tenant_id = $1 AND project_id = $2), 0)`, tenantID, projectID).Scan(&result.Revision); err != nil {
		return workitembiz.ProjectRoleDefaultBindings{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.binding_key, jsonb_agg(b.member_id ORDER BY b.member_id COLLATE "C")
		FROM project_role_default_binding_members b
		JOIN tenant_members m ON (m.tenant_id, m.id) = (b.tenant_id, b.member_id)
		WHERE b.tenant_id = $1 AND b.project_id = $2 AND m.disabled_at IS NULL
		GROUP BY b.binding_key ORDER BY b.binding_key COLLATE "C"`, tenantID, projectID)
	items, err := scanRows(rows, err, func(row scanner) (workitembiz.ProjectRoleDefaultBinding, error) {
		var binding workitembiz.ProjectRoleDefaultBinding
		var members []byte
		if err := row.Scan(&binding.Key, &members); err != nil {
			return workitembiz.ProjectRoleDefaultBinding{}, err
		}
		err := json.Unmarshal(members, &binding.MemberIDs)
		return binding, err
	})
	if err != nil {
		return workitembiz.ProjectRoleDefaultBindings{}, err
	}
	result.Bindings = items
	return result, nil
}

func addCurrentRoleDefaultKeys(result *workitembiz.ProjectRoleDefaultBindings, limits map[string]int) {
	result.Keys = slices.AppendSeq(result.Keys, maps.Keys(limits))
	slices.Sort(result.Keys)
	result.Bindings = slices.DeleteFunc(result.Bindings, func(binding workitembiz.ProjectRoleDefaultBinding) bool {
		return limits[binding.Key] == 0
	})
}

func normalizeProjectRoleDefaultBindings(input []workitembiz.ProjectRoleDefaultBinding, limits map[string]int) ([]workitembiz.ProjectRoleDefaultBinding, []string, error) {
	keys := make(map[string]bool, len(input))
	memberSet := make(map[string]bool)
	bindings := make([]workitembiz.ProjectRoleDefaultBinding, 0, len(input))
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
			if !workitembiz.ConfigIdentifier.MatchString(memberID) || (i > 0 && binding.MemberIDs[i-1] == memberID) {
				return nil, nil, invalid("invalid_role_default_bindings", "同一映射键须使用有效且不重复的人员标识")
			}
			memberSet[memberID] = true
		}
		if len(binding.MemberIDs) > 0 {
			bindings = append(bindings, binding)
		}
	}
	slices.SortFunc(bindings, func(a, b workitembiz.ProjectRoleDefaultBinding) int {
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
	rows, err := tx.QueryContext(ctx, `SELECT p.member_id, COALESCE(m.name, u.nickname, u.name) FROM project_members p
		JOIN tenant_members m ON (m.tenant_id, m.id) = (p.tenant_id, p.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE p.tenant_id = $1 AND p.project_id = $2 AND m.disabled_at IS NULL ORDER BY COALESCE(m.name, u.nickname, u.name), p.member_id`,
		tenantID, projectID)
	return scanRows(rows, err, func(row scanner) (Member, error) {
		var item Member
		err := row.Scan(&item.ID, &item.Name)
		return item, err
	})
}

func (s *Service) persistRoleDefaultBindings(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, result workitembiz.ProjectRoleDefaultBindings) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_role_default_binding_revisions (tenant_id, project_id, revision)
		VALUES ($1, $2, $3) ON CONFLICT (tenant_id, project_id) DO UPDATE SET revision = excluded.revision`,
		actor.TenantID(), projectID, result.Revision); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_role_default_binding_members WHERE tenant_id = $1 AND project_id = $2`,
		actor.TenantID(), projectID); err != nil {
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
		CROSS JOIN LATERAL jsonb_array_elements_text(binding.member_ids) AS member(id)`, actor.TenantID(), projectID, string(payload)); err != nil {
		return err
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, "project.role_default_bindings_updated",
		ProjectEventResource{Type: "project_role_default_bindings", ID: projectID, Revision: result.Revision}, map[string]any{
			"revision": result.Revision, "bindingKeys": keys,
		})
}
