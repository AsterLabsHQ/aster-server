package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type CreateRecordCrossSpaceRelatedView struct {
	AnchorProjectID string `json:"anchorProjectId"`
	AnchorRecordID  string `json:"anchorRecordId"`
	CrossSpaceRelatedViewGuard
}

func (input CreateRecordCrossSpaceRelatedView) ValidateForProject(projectID string) error {
	if !configIdentifier.MatchString(input.AnchorProjectID) || !ValidWorkItemID(input.AnchorRecordID) || input.AnchorProjectID == projectID {
		return invalid("invalid_cross_space_view_guard", "请选择其他项目的有效关联视图工作项")
	}
	return input.Validate()
}

type resolvedCrossSpaceViewAttachment struct {
	link             CreateCrossSpaceRecordLinkInput
	viewID           string
	relationRevision int64
	filter           *CrossSpaceRelatedViewFilter
	workflowIDs      []string
}

func resolveCrossSpaceViewAttachment(ctx context.Context, access recordAccess, configRevision int64, typeID string,
	input CreateRecordCrossSpaceRelatedView) (*resolvedCrossSpaceViewAttachment, error) {
	tx, actor := access.tx, access.actor
	if _, _, err := authorizeRecordForm(ctx, tx, actor, input.AnchorProjectID, true); err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, input.AnchorProjectID, input.AnchorRecordID)
	if err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	anchor.access.writing = true
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return nil, err
	}
	if err := view.checkGuard(anchor, input.CrossSpaceRelatedViewGuard); err != nil {
		return nil, err
	}
	if anchor.typeDisabled {
		return nil, crossSpaceLinkUnavailable()
	}
	if _, err := writableCrossSpaceLinkRecord(ctx, tx, actor, anchor.ProjectID, anchor.ID, false); err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	peer := view.peer
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, access.projectID, configRevision)
	if err != nil {
		return nil, err
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM active_projects WHERE tenant_id = $1 AND id = $2`,
		actor.TenantID, access.projectID).Scan(&spaceID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, crossSpaceLinkUnavailable()
		}
		return nil, err
	}
	if spaceID != peer.SpaceID || typeID != peer.TypeID || !crossSpaceDefinitionMatchesEndpoint(release, peer) {
		return nil, crossSpaceLinkUnavailable()
	}
	return &resolvedCrossSpaceViewAttachment{
		link:             CreateCrossSpaceRecordLinkInput{RelationID: view.relation.ID, TargetProjectID: anchor.ProjectID, TargetRecordID: anchor.ID},
		viewID:           input.ViewID,
		relationRevision: input.ExpectedRelationRevision,
		filter:           view.source.CrossSpaceFilter,
		workflowIDs:      peer.WorkflowIDs,
	}, nil
}

type CrossSpaceRelatedViewCreateOption struct {
	ProjectID                       string   `json:"projectId"`
	ProjectName                     string   `json:"projectName"`
	TypeID                          string   `json:"typeId"`
	TypeName                        string   `json:"typeName"`
	ConfigRevision                  int64    `json:"configRevision"`
	CrossSpaceFieldBindingsRevision int64    `json:"crossSpaceFieldBindingsRevision"`
	WorkflowIDs                     []string `json:"workflowIds,omitempty"`
	LinkedFieldIDs                  []string `json:"linkedFieldIds,omitempty"`
	ImplicitFieldIDs                []string `json:"implicitFieldIds,omitempty"`
	admin                           bool
}

type CrossSpaceRelatedViewCreateOptions struct {
	Items      []CrossSpaceRelatedViewCreateOption `json:"items"`
	Guard      *CrossSpaceRelatedViewGuard         `json:"guard,omitempty"`
	NextCursor string                              `json:"nextCursor,omitempty"`
}

func (s *Store) ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, actor Principal, projectID, recordID string,
	input CrossSpaceLinkQueryInput) (CrossSpaceRelatedViewCreateOptions, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return CrossSpaceRelatedViewCreateOptions{}, err
	}
	if input.ViewID == "" || !validRelatedViewSource(input.ViewID, input.SourceID) {
		return CrossSpaceRelatedViewCreateOptions{}, invalid("invalid_view_id", "请选择有效的跨空间关联视图和来源")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossSpaceRelatedViewCreateOptions{}, err
	}
	defer tx.Rollback()
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return CrossSpaceRelatedViewCreateOptions{}, err
	}
	if err := requireCrossSpaceViewCreationAccess(ctx, anchor); err != nil {
		return CrossSpaceRelatedViewCreateOptions{}, err
	}
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return CrossSpaceRelatedViewCreateOptions{}, err
	}
	scope := view.scope(anchor, "detail_view_create_options", "")
	position, err := decodeCrossSpaceCursor(input.Cursor, scope, false)
	if err != nil {
		return CrossSpaceRelatedViewCreateOptions{}, err
	}
	result := CrossSpaceRelatedViewCreateOptions{Items: []CrossSpaceRelatedViewCreateOption{}}
	if view.selection.relationID == "" || anchor.typeDisabled {
		return result, tx.Commit()
	}
	guard := view.guard(anchor)
	result.Guard = &guard
	if err := collectCrossSpaceViewCreateOptions(ctx, anchor, view, position.ID, limit+1, &result.Items); err != nil {
		return CrossSpaceRelatedViewCreateOptions{}, err
	}
	if len(result.Items) > limit {
		result.Items = result.Items[:limit]
		result.NextCursor = encodeCrossSpaceCursor(scope, "", result.Items[limit-1].ProjectID)
	}
	return result, tx.Commit()
}

func requireCrossSpaceViewCreationAccess(ctx context.Context, anchor crossSpaceLinkReadAnchor) error {
	tx, actor := anchor.access.tx, anchor.access.actor
	if _, _, err := authorizeRecordForm(ctx, tx, actor, anchor.ProjectID, true); err != nil {
		return err
	}
	access, err := loadRecordAccess(ctx, tx, actor, anchor.ProjectID)
	if err != nil {
		return err
	}
	policy, err := access.loadRecordActionAccess(ctx, anchor.ID)
	if err != nil || policy.policy.Update == nil {
		return err
	}
	record, err := findRecord(ctx, tx, actor.TenantID, anchor.ProjectID, anchor.ID)
	if err != nil {
		return err
	}
	return policy.require(ctx, access, record, policy.policy.Update, false)
}

func collectCrossSpaceViewCreateOptions(ctx context.Context, anchor crossSpaceLinkReadAnchor, view crossSpaceResolvedRelatedView,
	after string, count int, options *[]CrossSpaceRelatedViewCreateOption) error {
	tx, actor := anchor.access.tx, anchor.access.actor
	projects, identity, _ := crossSpaceAccessibleProjects(actor)
	target := view.peer
	for len(*options) < count {
		// Bound each candidate scan and accumulate authorized options before paging.
		const batch = 100
		rows, err := queryRows(ctx, tx, scanCrossSpaceViewCreateOption, `WITH `+projects+`
			SELECT project.id,project.name,kind.id,kind.name,project.current_config_revision,project.admin
			FROM accessible_projects project
			JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = ($1,project.id,$4)
			JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision) = ($1,project.id,project.current_config_revision)
			WHERE project.editor AND project.space_id = $3 AND project.id COLLATE "C" > $7::text COLLATE "C" AND NOT kind.disabled
			AND cross_space_definition_matches_pin(NULLIF($5,''),NULLIF($6,''),config.project_id,config.definition_project_revision,config.definition_template_id,config.space_release_revision)
			AND (NULLIF($5,'') IS NULL OR cross_space_project_definition_revision($1,$3,$5) IS NOT NULL)
			ORDER BY project.id COLLATE "C" LIMIT $8`, actor.TenantID, identity, target.SpaceID, target.TypeID,
			target.ProjectID, target.TemplateID, after, batch)
		if err != nil {
			return err
		}
		for _, option := range rows {
			after = option.ProjectID
			allowed, err := populateCrossSpaceViewCreateOption(ctx, tx, actor, target, view.relation.ID, &option)
			if err != nil {
				return err
			}
			if allowed {
				*options = append(*options, option)
				if len(*options) == count {
					return nil
				}
			}
		}
		if len(rows) < batch {
			break
		}
	}
	return nil
}

func scanCrossSpaceViewCreateOption(row scanner) (CrossSpaceRelatedViewCreateOption, error) {
	var option CrossSpaceRelatedViewCreateOption
	err := row.Scan(&option.ProjectID, &option.ProjectName, &option.TypeID, &option.TypeName, &option.ConfigRevision, &option.admin)
	return option, err
}

func populateCrossSpaceViewCreateOption(ctx context.Context, tx *sql.Tx, actor Principal, target CrossSpaceRelationEndpoint,
	relationID string, option *CrossSpaceRelatedViewCreateOption) (bool, error) {
	access := recordAccess{tx: tx, actor: actor, projectID: option.ProjectID, admin: option.admin,
		projectEditor: !actor.IsApplication(), groupAccess: &recordGroupAccess{}}
	if _, _, err := access.loadCreatableRecordType(ctx, option.TypeID, false); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Status == 403 {
			return false, nil
		}
		return false, err
	}
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, option.ProjectID, option.ConfigRevision)
	if err != nil || release == nil {
		return false, err
	}
	kind, err := configuredSpaceType(release.Configuration, option.TypeID)
	if err != nil {
		return false, err
	}
	if len(target.WorkflowIDs) != 0 {
		for _, id := range kind.WorkflowIDs {
			if slices.Contains(target.WorkflowIDs, id) {
				option.WorkflowIDs = append(option.WorkflowIDs, id)
			}
		}
		if len(option.WorkflowIDs) == 0 {
			return false, nil
		}
	}
	bindings, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, option.ProjectID)
	if err != nil {
		return false, err
	}
	option.CrossSpaceFieldBindingsRevision = bindings.Revision
	relations := crossSpaceFieldRelationIDs(bindings.Bindings, kind.ID)
	for _, field := range kind.CrossSpaceFields {
		if slices.Contains(field.Contexts, "create") && relations[field.ID] == relationID &&
			(len(option.WorkflowIDs) == 0 || len(field.WorkflowIDs) == 0 || slices.ContainsFunc(field.WorkflowIDs, func(id string) bool {
				return slices.Contains(option.WorkflowIDs, id)
			})) {
			option.ImplicitFieldIDs = append(option.ImplicitFieldIDs, field.ID)
			if field.RequiredOnCreate {
				option.LinkedFieldIDs = append(option.LinkedFieldIDs, field.ID)
			}
		}
	}
	return true, nil
}
