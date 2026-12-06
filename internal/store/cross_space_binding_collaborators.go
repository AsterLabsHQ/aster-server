package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

func crossSpaceBindingCollaborators() crossspacekit.BindingCollaborators {
	return crossspacekit.BindingCollaborators{
		LockTenantDirectory: func(ctx context.Context, tx *sql.Tx, tenantID string) error {
			return lockTenantDirectory(ctx, tx, tenantID, false)
		},
		RequireConfigAdmin: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID string, lock bool) (int64, error) {
			return requireConfigAdmin(ctx, tx, crossSpacePrincipal(actor), projectID, lock)
		},
		LoadFieldBindingTypes:   loadProjectFieldBindingTypes,
		ReadPublicCandidateType: readPublicFieldCandidateType,
		ReadCandidateSpaceName: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, spaceID string) (string, error) {
			space, err := spaceAccess(ctx, tx, crossSpacePrincipal(actor), spaceID, false)
			return space.Name, err
		},
		ValidateBusinessLines: validateCrossSpaceCandidateBusinessLines,
		AppendBindingEvent: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, projectID string, revision int64) error {
			return appendEvent(ctx, tx, crossSpacePrincipal(actor), projectID, "project.cross_space_field_bindings_updated",
				eventResource{Type: "project_cross_space_field_bindings", ID: projectID, Revision: revision},
				map[string]int64{"revision": revision})
		},
		NormalizeDraftValues: normalizeCrossSpaceCandidateDraftValues,
		PrepareDraftForm:     prepareCrossSpaceDraftCandidateForm,
		ListDraftRelations: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, source crossspacekit.DraftCandidateSource) ([]crossspacekit.CrossSpaceRelation, error) {
			return crossSpaceLinkOptionsForAccess(ctx, tx, crossSpacePrincipal(actor), crossSpaceDraftCandidateAnchor(source), true)
		},
		QueryDraftCandidates: func(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, query crossspacekit.DraftCandidateQuery) (crossspacekit.CrossSpaceCandidatePage, error) {
			return crossSpaceCandidateItems(ctx, tx, crossSpacePrincipal(actor), crossSpaceDraftCandidateAnchor(query.Source), query.RelationID,
				query.Target, query.Search, query.Position, query.Limit, query.Scope, true, "", nil)
		},
	}
}

func loadProjectFieldBindingTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]crossspacekit.FieldBindingType, error) {
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return nil, err
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	types := make([]crossspacekit.FieldBindingType, len(definition.Types))
	for i, kind := range definition.Types {
		types[i] = fieldBindingType(fields, kind)
	}
	return types, nil
}

func readPublicFieldCandidateType(ctx context.Context, tx *sql.Tx, actor crossspacekit.Actor, endpoint CrossSpaceRelationEndpoint) (crossspacekit.FieldBindingType, error) {
	definition, kind, err := readCrossSpaceCandidateDefinition(ctx, tx, crossSpacePrincipal(actor), endpoint)
	if err != nil {
		return crossspacekit.FieldBindingType{}, err
	}
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	return fieldBindingType(fields, kind), nil
}

func fieldBindingType(fields map[string]ProjectField, kind ProjectWorkItemType) crossspacekit.FieldBindingType {
	return crossspacekit.FieldBindingType{
		ID: kind.ID, Name: kind.Name, Disabled: kind.Disabled, WorkflowIDs: kind.WorkflowIDs,
		Fields: kind.CrossSpaceFields, PublicCandidateFields: publicCrossSpaceCandidateFields(fields, kind),
	}
}

func prepareCrossSpaceDraftCandidateForm(ctx context.Context, tx *sql.Tx, subject crossspacekit.Actor, projectID, typeID string) (crossspacekit.DraftCandidateForm, error) {
	actor := crossSpacePrincipal(subject)
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return crossspacekit.DraftCandidateForm{}, err
	}
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return crossspacekit.DraftCandidateForm{}, err
		}
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossspacekit.DraftCandidateForm{}, err
	}
	_, workflowJSON, err := access.loadCreatableRecordType(ctx, typeID, false)
	if err != nil {
		return crossspacekit.DraftCandidateForm{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return crossspacekit.DraftCandidateForm{}, err
	}
	kind, err := configuredProjectType(definition, typeID)
	if err != nil {
		return crossspacekit.DraftCandidateForm{}, err
	}

	return crossspacekit.DraftCandidateForm{
		Revision: revision, DefaultWorkflowID: kind.DefaultWorkflowID, WorkflowIDs: kind.WorkflowIDs, Fields: kind.CrossSpaceFields,
		PrepareSource: func(ctx context.Context, workflowID, businessLineID, title string, draftValues map[string]json.RawMessage) (crossspacekit.DraftCandidateSource, error) {
			anchor, err := newCrossSpaceFieldAnchor(ctx, access, typeID, workflowID)
			if err != nil {
				return crossspacekit.DraftCandidateSource{}, err
			}
			if businessLineID != "" {
				if _, _, err := readActiveBusinessLineRouting(ctx, tx, actor.TenantID, anchor.SpaceID, businessLineID); err != nil {
					var domain *Error
					if errors.As(err, &domain) && domain.Code == "invalid_business_line" {
						return crossspacekit.DraftCandidateSource{}, crossSpaceLinkUnavailable()
					}
					return crossspacekit.DraftCandidateSource{}, err
				}
			}
			anchor.businessLineID, anchor.Title = businessLineID, title
			anchor.draftValues, err = crossSpaceCandidateDraftValues(ctx, access, definition, kind, draftValues)
			if err != nil {
				return crossspacekit.DraftCandidateSource{}, err
			}
			if workflowID == "" {
				workflow, err := decodeWorkflow(workflowJSON)
				if err != nil {
					return crossspacekit.DraftCandidateSource{}, err
				}
				anchor.Status = workflow.InitialStatusID
			} else {
				index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == workflowID })
				if index < 0 {
					return crossspacekit.DraftCandidateSource{}, crossSpaceLinkUnavailable()
				}
				anchor.Status = definition.Workflows[index].InitialStatusID
			}

			return crossspacekit.DraftCandidateSource{
				SpaceID: anchor.SpaceID, ProjectID: anchor.ProjectID, TypeID: anchor.TypeID, WorkflowID: anchor.flowKey,
				Status: anchor.Status, Title: anchor.Title, BusinessLineID: anchor.businessLineID, DraftValues: anchor.draftValues,
			}, nil
		},
		LoadPathLinks: func(ctx context.Context, source crossspacekit.DraftCandidateSource, bindings map[string]string, relationID string, links map[string][]CrossSpaceFieldValue) ([]byte, error) {
			return crossSpaceDraftPathLinks(ctx, access, crossSpaceDraftCandidateAnchor(source), kind, bindings, relationID, links)
		},
	}, nil
}

func crossSpaceDraftCandidateAnchor(source crossspacekit.DraftCandidateSource) crossSpaceLinkRecord {
	return crossSpaceLinkRecord{
		CrossSpaceRecordEndpoint: CrossSpaceRecordEndpoint{
			RecordLinkEndpoint: RecordLinkEndpoint{TypeID: source.TypeID, Title: source.Title, Status: source.Status},
			ProjectID:          source.ProjectID, SpaceID: source.SpaceID,
		},
		flowKey: source.WorkflowID, businessLineID: source.BusinessLineID, draftValues: source.DraftValues, draftPathLinks: source.DraftPathLinks,
	}
}
