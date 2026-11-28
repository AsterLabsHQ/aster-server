package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	crossSpaceRelationPending = "pending"
	crossSpaceRelationActive  = "active"
	crossSpaceRelationRevoked = "revoked"
)

type CrossSpaceRelationEndpoint struct {
	SpaceID     string   `json:"spaceId"`
	TemplateID  string   `json:"templateId,omitempty"`
	ProjectID   string   `json:"projectId,omitempty"`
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
	source_space_id, COALESCE(source_template_id, ''), COALESCE(source_project_id, ''), source_type_id, to_jsonb(source_workflow_ids),
	target_space_id, COALESCE(target_template_id, ''), COALESCE(target_project_id, ''), target_type_id, to_jsonb(target_workflow_ids),
	source_max, target_max, state, revision`

func scanCrossSpaceRelation(row scanner) (CrossSpaceRelation, error) {
	var relation CrossSpaceRelation
	var sourceWorkflowIDs, targetWorkflowIDs []byte
	if err := row.Scan(&relation.ID, &relation.Name, &relation.ReverseName,
		&relation.Source.SpaceID, &relation.Source.TemplateID, &relation.Source.ProjectID, &relation.Source.TypeID, &sourceWorkflowIDs,
		&relation.Target.SpaceID, &relation.Target.TemplateID, &relation.Target.ProjectID, &relation.Target.TypeID, &targetWorkflowIDs,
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
	sourcePublication, err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, input.Source)
	if err != nil {
		return CrossSpaceRelation{}, err
	}
	targetPublication, err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, input.Target)
	if err != nil {
		return CrossSpaceRelation{}, err
	}
	relation := CrossSpaceRelation{ID: uuid.NewString(), Name: input.Name, ReverseName: input.ReverseName,
		Source: input.Source, Target: input.Target, SourceMax: input.SourceMax, TargetMax: input.TargetMax,
		State: crossSpaceRelationPending, Revision: 1}
	_, err = tx.ExecContext(ctx, `INSERT INTO cross_space_relations
		(tenant_id, id, name, reverse_name, source_space_id, source_template_id, source_template_revision, source_type_id, source_workflow_ids,
		 target_space_id, target_template_id, target_template_revision, target_type_id, target_workflow_ids, source_max, target_max, state, revision,
		 source_project_id, source_project_definition_revision, target_project_id, target_project_definition_revision)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),CASE WHEN $6 <> '' THEN $7::bigint END,$8,COALESCE($9::text[],'{}'),
		 $10,NULLIF($11,''),CASE WHEN $11 <> '' THEN $12::bigint END,$13,COALESCE($14::text[],'{}'),$15,$16,$17,$18,
		 NULLIF($19,''),CASE WHEN $19 <> '' THEN $7::bigint END,NULLIF($20,''),CASE WHEN $20 <> '' THEN $12::bigint END)`,
		actor.TenantID, relation.ID, relation.Name, relation.ReverseName,
		relation.Source.SpaceID, relation.Source.TemplateID, sourcePublication, relation.Source.TypeID, relation.Source.WorkflowIDs,
		relation.Target.SpaceID, relation.Target.TemplateID, targetPublication, relation.Target.TypeID, relation.Target.WorkflowIDs,
		relation.SourceMax, relation.TargetMax, relation.State, relation.Revision, relation.Source.ProjectID, relation.Target.ProjectID)
	if err != nil {
		var duplicate *pgconn.PgError
		if errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "cross_space_relations_live_name" {
			return CrossSpaceRelation{}, conflict("duplicate_cross_space_relation", "两端工作项之间已有同名有效关系")
		}
		return CrossSpaceRelation{}, err
	}
	if err := appendCrossSpaceRelationEvent(ctx, tx, actor, spaceID, relation, "space.cross_space_relation_proposed"); err != nil {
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
		if !configIdentifier.MatchString(endpoint.SpaceID) || !configIdentifier.MatchString(endpoint.TypeID) ||
			(endpoint.TemplateID != "" && !configIdentifier.MatchString(endpoint.TemplateID)) ||
			(endpoint.ProjectID != "" && (!configIdentifier.MatchString(endpoint.ProjectID) || endpoint.TemplateID != "")) ||
			!validSpaceIDs(endpoint.WorkflowIDs, 80) {
			return invalid("invalid_cross_space_relation_endpoint", "请选择有效的空间、工作项类型及流程范围")
		}
		endpoint.WorkflowIDs = slices.Clone(endpoint.WorkflowIDs)
		slices.Sort(endpoint.WorkflowIDs)
	}
	return nil
}

func validateCrossSpaceRelationEndpoint(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) (*int64, error) {
	revision, _, _, err := readCrossSpaceRelationEndpoint(ctx, tx, actor, endpoint, true)
	if err != nil || (endpoint.TemplateID == "" && endpoint.ProjectID == "") {
		return nil, err
	}
	return &revision, nil
}

func readCrossSpaceRelationEndpoint(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint, lockGroups bool) (int64, SpaceConfiguration, SpaceType, error) {
	space, err := spaceAccess(ctx, tx, actor, endpoint.SpaceID, false)
	if err != nil {
		return 0, SpaceConfiguration{}, SpaceType{}, err
	}
	revision, definition, kind, err := readCrossSpaceEndpointDefinition(ctx, tx, actor.TenantID, endpoint)
	if err != nil {
		return 0, SpaceConfiguration{}, SpaceType{}, err
	}
	if space.Role != "admin" && len(kind.ReadGroupIDs) != 0 {
		allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{spaceID: endpoint.SpaceID}, kind.ReadGroupIDs, lockGroups)
		if err != nil {
			return 0, SpaceConfiguration{}, SpaceType{}, err
		}
		if !allowed {
			return 0, SpaceConfiguration{}, SpaceType{}, crossSpaceRelationDefinitionNotFound()
		}
	}
	if slices.ContainsFunc(endpoint.WorkflowIDs, func(id string) bool { return !slices.Contains(kind.WorkflowIDs, id) }) {
		return 0, SpaceConfiguration{}, SpaceType{}, crossSpaceRelationDefinitionNotFound()
	}
	if kind.Disabled {
		return 0, SpaceConfiguration{}, SpaceType{}, conflict(workItemTypeDisabledCode, "跨空间关系的一端工作项类型已停用，请启用并发布后重试")
	}
	return revision, definition, kind, nil
}

// Callers must authorize access separately. Synchronization only uses a remote
// snapshot to recheck data the endpoint administrator explicitly granted.
func readCrossSpaceEndpointDefinition(ctx context.Context, tx *sql.Tx, tenantID string, endpoint CrossSpaceRelationEndpoint) (int64, SpaceConfiguration, SpaceType, error) {
	var revision int64
	var snapshot []byte
	var err error
	switch {
	case endpoint.ProjectID != "":
		err = tx.QueryRowContext(ctx, `SELECT release.revision, release.snapshot FROM project_definition_releases release
			JOIN active_projects project ON (project.tenant_id, project.id) = (release.tenant_id, release.project_id)
			WHERE (release.tenant_id, release.project_id, release.revision) = ($1, $3, cross_space_project_definition_revision($1, $2, $3))`,
			tenantID, endpoint.SpaceID, endpoint.ProjectID).Scan(&revision, &snapshot)
	case endpoint.TemplateID == "":
		err = tx.QueryRowContext(ctx, `SELECT release.revision, release.snapshot FROM space_config_releases release
			JOIN active_spaces space ON (space.tenant_id, space.id) = (release.tenant_id, release.space_id)
			WHERE release.tenant_id = $1 AND release.space_id = $2 ORDER BY release.revision DESC LIMIT 1`,
			tenantID, endpoint.SpaceID).Scan(&revision, &snapshot)
	default:
		err = tx.QueryRowContext(ctx, `SELECT r.revision, r.snapshot->'definition' FROM project_templates t
			JOIN project_template_revisions r ON (r.tenant_id, r.space_id, r.template_id, r.revision) =
				(t.tenant_id, t.space_id, t.id, t.current_revision)
			WHERE t.tenant_id = $1 AND t.space_id = $2 AND t.id = $3 AND t.deleted_at IS NULL AND r.owns_definition
			AND `+templateHomeActiveSQL,
			tenantID, endpoint.SpaceID, endpoint.TemplateID).Scan(&revision, &snapshot)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, SpaceConfiguration{}, SpaceType{}, crossSpaceRelationDefinitionNotFound()
	}
	if err != nil {
		return 0, SpaceConfiguration{}, SpaceType{}, err
	}
	var definition SpaceConfiguration
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return 0, SpaceConfiguration{}, SpaceType{}, err
	}
	index := slices.IndexFunc(definition.Types, func(kind SpaceType) bool { return kind.ID == endpoint.TypeID })
	if index < 0 {
		return 0, SpaceConfiguration{}, SpaceType{}, crossSpaceRelationDefinitionNotFound()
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
	eventType := "space.cross_space_relation_revoked"
	if next == crossSpaceRelationActive {
		if _, err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, relation.Source); err != nil {
			return CrossSpaceRelation{}, err
		}
		if _, err := validateCrossSpaceRelationEndpoint(ctx, tx, actor, relation.Target); err != nil {
			return CrossSpaceRelation{}, err
		}
		eventType = "space.cross_space_relation_accepted"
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
	var ids, spaces []string
	for _, endpoint := range endpoints {
		if endpoint.ProjectID != "" {
			ids, spaces = append(ids, endpoint.ProjectID), append(spaces, endpoint.SpaceID)
		}
	}
	if len(ids) == 0 {
		return nil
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
	if endpoint.ProjectID == "" {
		return nil
	}
	_, err := requireConfigAdmin(ctx, tx, actor, endpoint.ProjectID, false)
	return err
}

func requireCrossSpaceProposalTargetRead(ctx context.Context, tx *sql.Tx, actor Principal, endpoint CrossSpaceRelationEndpoint) error {
	if endpoint.ProjectID == "" {
		return nil
	}
	project, _, err := projectAccess(ctx, tx, actor, endpoint.ProjectID, false)
	var domain *Error
	if (errors.As(err, &domain) && domain.Code == "project_not_found") || (err == nil && project.SpaceID != endpoint.SpaceID) {
		return crossSpaceRelationDefinitionNotFound()
	}
	return err
}

func crossSpaceDefinitionEndpoint(release *SpaceRelease) (projectID, templateID string, supported bool) {
	if release == nil {
		return "", "", false
	}
	if source := release.TemplateDefinitionSource; source != nil {
		switch source.Kind {
		case "project":
			return source.ProjectID, "", source.ProjectID != "" && source.ProjectRevision > 0
		case "project_template":
			return "", source.TemplateID, source.TemplateID != "" && source.TemplateRevision > 0
		}
		return "", "", false
	}
	return "", "", release.Revision > 0
}

func crossSpaceDefinitionMatchesEndpoint(release *SpaceRelease, endpoint CrossSpaceRelationEndpoint) bool {
	projectID, templateID, supported := crossSpaceDefinitionEndpoint(release)
	return supported && endpoint.ProjectID == projectID && endpoint.TemplateID == templateID
}

func appendCrossSpaceRelationEvent(ctx context.Context, tx *sql.Tx, actor Principal, initiator string, relation CrossSpaceRelation, eventType string) error {
	occurredAt := time.Now().UTC().Truncate(time.Microsecond)
	resource := eventResource{Type: "cross_space_relation", ID: relation.ID, Revision: relation.Revision}
	for _, spaceID := range []string{relation.Source.SpaceID, relation.Target.SpaceID} {
		data := map[string]any{
			"relationId": relation.ID, "state": relation.State, "revision": relation.Revision,
			"initiatedHere": initiator == spaceID,
		}
		if err := appendSpaceConfigEvent(ctx, tx, actor, spaceID, eventType, resource, nil, occurredAt, data, data); err != nil {
			return err
		}
	}
	return nil
}
