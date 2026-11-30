package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	crossSpaceRelationPending = "pending"
	crossSpaceRelationActive  = "active"
	crossSpaceRelationRevoked = "revoked"
)

// CrossSpaceRelationEndpoint is one project's work item type, which defines that type itself.
type CrossSpaceRelationEndpoint struct {
	SpaceID     string   `json:"spaceId"`
	ProjectID   string   `json:"projectId"`
	TypeID      string   `json:"typeId"`
	WorkflowIDs []string `json:"workflowIds,omitempty"`
}

type CrossSpaceRelation struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	ReverseName string                     `json:"reverseName"`
	Source      CrossSpaceRelationEndpoint `json:"source"`
	Target      CrossSpaceRelationEndpoint `json:"target"`
	SourceMax   *int                       `json:"sourceMax,omitempty"`
	TargetMax   *int                       `json:"targetMax,omitempty"`
	State       string                     `json:"state"`
	Revision    int64                      `json:"revision"`
}

type CreateCrossSpaceRelationInput struct {
	Name        string                     `json:"name"`
	ReverseName string                     `json:"reverseName"`
	Source      CrossSpaceRelationEndpoint `json:"source"`
	Target      CrossSpaceRelationEndpoint `json:"target"`
	SourceMax   *int                       `json:"sourceMax,omitempty"`
	TargetMax   *int                       `json:"targetMax,omitempty"`
}

const crossSpaceRelationColumns = `id, name, reverse_name,
	source_space_id, source_project_id, source_type_id, to_jsonb(source_workflow_ids),
	target_space_id, target_project_id, target_type_id, to_jsonb(target_workflow_ids),
	source_max, target_max, state, revision`

func scanCrossSpaceRelation(row scanner) (CrossSpaceRelation, error) {
	var relation CrossSpaceRelation
	var sourceWorkflowIDs, targetWorkflowIDs []byte
	if err := row.Scan(&relation.ID, &relation.Name, &relation.ReverseName,
		&relation.Source.SpaceID, &relation.Source.ProjectID, &relation.Source.TypeID, &sourceWorkflowIDs,
		&relation.Target.SpaceID, &relation.Target.ProjectID, &relation.Target.TypeID, &targetWorkflowIDs,
		&relation.SourceMax, &relation.TargetMax, &relation.State, &relation.Revision); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := json.Unmarshal(sourceWorkflowIDs, &relation.Source.WorkflowIDs); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := json.Unmarshal(targetWorkflowIDs, &relation.Target.WorkflowIDs); err != nil {
		return CrossSpaceRelation{}, err
	}
	return relation, nil
}

func loadCrossSpaceRelation(ctx context.Context, tx *sql.Tx, tenantID, relationID string, lock bool) (CrossSpaceRelation, error) {
	query := `SELECT ` + crossSpaceRelationColumns + ` FROM cross_space_relations WHERE tenant_id = $1 AND id = $2`
	if lock {
		query += ` FOR UPDATE`
	}
	relation, err := scanCrossSpaceRelation(tx.QueryRowContext(ctx, query, tenantID, relationID))
	if errors.Is(err, sql.ErrNoRows) {
		return CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	return relation, err
}

func crossSpaceRelationNotFound() error {
	return missing("cross_space_relation_not_found", "跨空间关系不存在或无法访问")
}

func (s *Store) CrossSpaceRelations(ctx context.Context, actor Principal, spaceID string) ([]CrossSpaceRelation, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	relations, err := queryRows(ctx, tx, scanCrossSpaceRelation, `SELECT `+crossSpaceRelationColumns+`
		FROM cross_space_relations WHERE tenant_id = $1 AND (source_space_id = $2 OR target_space_id = $2)
		ORDER BY name, id`, actor.TenantID, spaceID)
	if err != nil {
		return nil, err
	}
	return relations, tx.Commit()
}

func (s *Store) CreateCrossSpaceRelation(ctx context.Context, actor Principal, spaceID string, input CreateCrossSpaceRelationInput) (CrossSpaceRelation, error) {
	if err := normalizeCrossSpaceRelationInput(spaceID, &input); err != nil {
		return CrossSpaceRelation{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossSpaceRelation{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := requireCrossSpaceEndpointProjectAdmin(ctx, tx, actor, input.Source); err != nil {
		return CrossSpaceRelation{}, err
	}
	if _, err := spaceAccess(ctx, tx, actor, input.Target.SpaceID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := requireCrossSpaceProposalTargetRead(ctx, tx, actor, input.Target); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := lockCrossSpaceDefinitionProjects(ctx, tx, actor.TenantID, input.Source, input.Target); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := lockSpacePair(ctx, tx, actor.TenantID, spaceID, input.Target.SpaceID, true); err != nil {
		return CrossSpaceRelation{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := requireCrossSpaceEndpointProjectAdmin(ctx, tx, actor, input.Source); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := requireCrossSpaceProposalTargetRead(ctx, tx, actor, input.Target); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, input.Source); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, input.Target); err != nil {
		return CrossSpaceRelation{}, err
	}
	relation := CrossSpaceRelation{ID: uuid.NewString(), Name: input.Name, ReverseName: input.ReverseName,
		Source: input.Source, Target: input.Target, SourceMax: input.SourceMax, TargetMax: input.TargetMax,
		State: crossSpaceRelationPending, Revision: 1}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_space_relations
		(tenant_id, id, name, reverse_name, source_space_id, source_project_id, source_type_id, source_workflow_ids,
		 target_space_id, target_project_id, target_type_id, target_workflow_ids, source_max, target_max, state, revision)
		VALUES ($1,$2,$3,$4,$5,$6,$7,COALESCE($8::text[],'{}'),$9,$10,$11,COALESCE($12::text[],'{}'),$13,$14,$15,$16)`,
		actor.TenantID, relation.ID, relation.Name, relation.ReverseName,
		relation.Source.SpaceID, relation.Source.ProjectID, relation.Source.TypeID, relation.Source.WorkflowIDs,
		relation.Target.SpaceID, relation.Target.ProjectID, relation.Target.TypeID, relation.Target.WorkflowIDs,
		relation.SourceMax, relation.TargetMax, relation.State, relation.Revision)
	if err != nil {
		var duplicate *pgconn.PgError
		if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "cross_space_relations_live_name" {
			return CrossSpaceRelation{}, conflict("duplicate_cross_space_relation", "两端工作项之间已有同名有效关系")
		}
		return CrossSpaceRelation{}, err
	}
	if err := appendCrossSpaceRelationEvent(ctx, tx, actor, spaceID, relation, "project.cross_space_relation_proposed"); err != nil {
		return CrossSpaceRelation{}, err
	}
	return relation, tx.Commit()
}

func normalizeCrossSpaceRelationInput(spaceID string, input *CreateCrossSpaceRelationInput) error {
	input.Name = strings.TrimSpace(input.Name)
	input.ReverseName = strings.TrimSpace(input.ReverseName)
	if !configText(input.Name, 120) || !configText(input.ReverseName, 120) || input.Source.SpaceID != spaceID ||
		input.Source.SpaceID == input.Target.SpaceID ||
		(input.SourceMax != nil && (*input.SourceMax < 1 || *input.SourceMax > 10000)) ||
		(input.TargetMax != nil && (*input.TargetMax < 1 || *input.TargetMax > 10000)) {
		return invalid("invalid_cross_space_relation", "请填写关系名称、两个不同的空间及有效的关联上限")
	}
	for _, endpoint := range []*CrossSpaceRelationEndpoint{&input.Source, &input.Target} {
		if !configIdentifier.MatchString(endpoint.SpaceID) || !configIdentifier.MatchString(endpoint.ProjectID) ||
			!configIdentifier.MatchString(endpoint.TypeID) || !validDefinitionIDs(endpoint.WorkflowIDs, 80) {
			return invalid("invalid_cross_space_relation_endpoint", "请选择有效的空间、项目、工作项类型及流程范围")
		}
		endpoint.WorkflowIDs = slices.Clone(endpoint.WorkflowIDs)
		slices.Sort(endpoint.WorkflowIDs)
	}
	return nil
}

func validateCrossSpaceRelationEndpoint(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) error {
	_, _, _, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, true)
	return err
}

func readCrossSpaceRelationEndpoint(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint, lockGroups bool) (int64, ProjectDefinition, ProjectWorkItemType, error) {
	space, err := spaceAccess(ctx, tx, actor, endpoint.SpaceID, false)
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, actor.TenantID, endpoint)
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	if space.Role != "admin" && len(kind.ReadGroupIDs) != 0 {
		allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{spaceID: endpoint.SpaceID}, kind.ReadGroupIDs, lockGroups)
		if err != nil {
			return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
		}
		if !allowed {
			return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
		}
	}
	if slices.ContainsFunc(endpoint.WorkflowIDs, func(id string) bool { return !slices.Contains(kind.WorkflowIDs, id) }) {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	if kind.Disabled {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, conflict(workItemTypeDisabledCode, "跨空间关系的一端工作项类型已停用，请启用并发布后重试")
	}
	return revision, definition, kind, nil
}

// Callers must authorize access separately. Synchronization only uses a remote
// snapshot to recheck data the endpoint administrator explicitly granted.
func readCrossSpaceEndpointDefinition(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (int64, ProjectDefinition, ProjectWorkItemType, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT `+projectDefinitionRevisionSQL("project.tenant_id", "project.id", "project.current_config_revision")+`
		FROM active_projects project
		WHERE (project.tenant_id, project.space_id, project.id) = ($1, $2, $3)`,
		tenantID, endpoint.SpaceID, endpoint.ProjectID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, tenantID, endpoint.ProjectID, revision)
	if err != nil {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, err
	}
	index := slices.IndexFunc(definition.Types, func(kind ProjectWorkItemType) bool { return kind.ID == endpoint.TypeID })
	if index < 0 {
		return 0, ProjectDefinition{}, ProjectWorkItemType{}, crossSpaceRelationDefinitionNotFound()
	}
	return revision, definition, definition.Types[index], nil
}

func crossSpaceRelationDefinitionNotFound() error {
	return missing("cross_space_relation_definition_not_found", "已发布的工作项类型或流程不存在或无法访问")
}

func (s *Store) AcceptCrossSpaceRelation(ctx context.Context, actor Principal, spaceID, id string, expectedRevision int64) (CrossSpaceRelation, error) {
	return s.transitionCrossSpaceRelation(ctx, actor, spaceID, id, expectedRevision, crossSpaceRelationActive)
}

func (s *Store) RevokeCrossSpaceRelation(ctx context.Context, actor Principal, spaceID, id string, expectedRevision int64) (CrossSpaceRelation, error) {
	return s.transitionCrossSpaceRelation(ctx, actor, spaceID, id, expectedRevision, crossSpaceRelationRevoked)
}

func (s *Store) transitionCrossSpaceRelation(ctx context.Context, actor Principal, spaceID, id string, expectedRevision int64, next string) (CrossSpaceRelation, error) {
	if expectedRevision < 1 {
		return CrossSpaceRelation{}, invalid("invalid_revision", "请提供有效的跨空间关系修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CrossSpaceRelation{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	relation, err := loadCrossSpaceRelation(ctx, tx, actor.TenantID, id, false)
	if err != nil {
		return CrossSpaceRelation{}, err
	}
	if relation.Source.SpaceID != spaceID && relation.Target.SpaceID != spaceID {
		return CrossSpaceRelation{}, crossSpaceRelationNotFound()
	}
	if next == crossSpaceRelationActive && relation.Target.SpaceID != spaceID {
		return CrossSpaceRelation{}, &Error{Code: "cross_space_relation_target_required", Message: "需要由目标空间管理员接受授权", Status: 403}
	}
	if err := lockCrossSpaceDefinitionProjects(ctx, tx, actor.TenantID, relation.Source, relation.Target); err != nil {
		return CrossSpaceRelation{}, err
	}
	// The surviving side may revoke retained relationships, while acceptance requires both spaces.
	if err := lockSpacePair(ctx, tx, actor.TenantID, relation.Source.SpaceID, relation.Target.SpaceID, next == crossSpaceRelationActive); err != nil {
		return CrossSpaceRelation{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return CrossSpaceRelation{}, err
	}
	if next == crossSpaceRelationActive {
		if err := requireCrossSpaceEndpointProjectAdmin(ctx, tx, actor, relation.Target); err != nil {
			return CrossSpaceRelation{}, err
		}
	}
	// The space pair serializes relation transitions. Check permission-group locks
	// before the relation UPDATE to match the lock order used by record writes.
	relation, err = loadCrossSpaceRelation(ctx, tx, actor.TenantID, id, false)
	if err != nil {
		return CrossSpaceRelation{}, err
	}
	if relation.Revision != expectedRevision {
		return CrossSpaceRelation{}, conflict("stale_cross_space_relation_revision", "跨空间关系已更新，请刷新后重试")
	}
	if relation.State == next {
		return relation, tx.Commit()
	}
	if relation.State == crossSpaceRelationRevoked || (next == crossSpaceRelationActive && relation.State != crossSpaceRelationPending) {
		return CrossSpaceRelation{}, conflict("invalid_cross_space_relation_state", "当前跨空间关系状态无法执行此操作")
	}
	eventType := "project.cross_space_relation_revoked"
	if next == crossSpaceRelationActive {
		if err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, relation.Source); err != nil {
			return CrossSpaceRelation{}, err
		}
		if err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, relation.Target); err != nil {
			return CrossSpaceRelation{}, err
		}
		eventType = "project.cross_space_relation_accepted"
	}
	relation.State, relation.Revision = next, relation.Revision+1
	if _, err := tx.ExecContext(ctx, `UPDATE cross_space_relations SET state = $3, revision = $4
		WHERE tenant_id = $1 AND id = $2`, actor.TenantID, id, relation.State, relation.Revision); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := appendCrossSpaceRelationEvent(ctx, tx, actor, spaceID, relation, eventType); err != nil {
		return CrossSpaceRelation{}, err
	}
	return relation, tx.Commit()
}

func lockCrossSpaceDefinitionProjects(ctx context.Context, tx *sql.Tx, tenantID string, endpoints ...CrossSpaceRelationEndpoint) error {
	ids, spaces := make([]string, 0, len(endpoints)), make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		ids, spaces = append(ids, endpoint.ProjectID), append(spaces, endpoint.SpaceID)
	}
	locked, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT project.id FROM projects project JOIN unnest($2::text[], $3::text[]) endpoint(id, space_id)
		ON (project.id, project.space_id) = (endpoint.id, endpoint.space_id)
		WHERE project.tenant_id = $1 ORDER BY project.id COLLATE "C" FOR UPDATE OF project`, tenantID, ids, spaces)
	if err == nil && len(locked) != len(ids) {
		return crossSpaceRelationDefinitionNotFound()
	}
	return err
}

func requireCrossSpaceEndpointProjectAdmin(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) error {
	_, err := requireConfigAdmin(ctx, tx, actor, endpoint.ProjectID, false)
	return err
}

func requireCrossSpaceProposalTargetRead(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) error {
	project, _, err := projectAccess(ctx, tx, actor, endpoint.ProjectID, false)
	var domain *Error
	if (errors.As(err, &domain) && domain.Code == "project_not_found") || (err == nil && project.SpaceID != endpoint.SpaceID) {
		return crossSpaceRelationDefinitionNotFound()
	}
	return err
}

func appendCrossSpaceRelationEvent(ctx context.Context, tx *sql.Tx, actor Principal, initiator string, relation CrossSpaceRelation, eventType string) error {
	resource := eventResource{Type: "cross_space_relation", ID: relation.ID, Revision: relation.Revision}
	for _, endpoint := range []CrossSpaceRelationEndpoint{relation.Source, relation.Target} {
		data := map[string]any{
			"relationId": relation.ID, "state": relation.State, "revision": relation.Revision,
			"initiatedHere": initiator == endpoint.SpaceID,
		}
		if err := appendEvent(ctx, tx, actor, endpoint.ProjectID, eventType, resource, data); err != nil {
			return err
		}
	}
	return nil
}
