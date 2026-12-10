package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

// ImportExportProjectCollaborators binds import reads to the existing project
// authorization, definition, and work item preparation rules.
func ImportExportProjectCollaborators(pipelines ...workitemkit.RecordPipeline) importexportkit.Collaborators {
	var pipeline workitemkit.RecordPipeline
	if len(pipelines) > 0 {
		pipeline = pipelines[0]
	}
	return importexportkit.Collaborators{
		CellRules: importexportkit.CellRules{
			NormalizeTitle:     normalizeTitle,
			NormalizeAssignees: normalizeAssignees,
			NormalizeSchedule: func(schedule *importexportkit.Schedule) (*importexportkit.Schedule, error) {
				normalized, err := planningkit.NormalizeSchedule((*planningkit.Schedule)(schedule))
				return (*importexportkit.Schedule)(normalized), err
			},
		},
		RejectAutomationExecution: rejectImportExportAutomationExecution,
		AuthorizeRecordForm:       authorizeImportExportRecordForm,
		LoadAccess: func(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (importexportkit.ProjectAccess, error) {
			return loadImportExportProjectAccess(ctx, tx, actor, projectID, pipeline)
		},
		LoadMemberDirectory:    loadImportExportMemberDirectory,
		LoadCrossSpaceRelation: loadImportExportCrossSpaceRelation,
	}
}

func importExportPrincipal(actor importexportkit.Actor) (Principal, error) {
	switch actor.Kind() {
	case authz.Member:
		return Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}, nil
	case authz.Installation:
		if actor.Bearer.Subject() == (authz.Subject{}) {
			return Principal{
				TenantID: actor.TenantID(), AppID: actor.ApplicationID(),
				InstallationID: actor.InstallationID(), RequestID: actor.RequestID,
			}, nil
		}
		if actor.Bearer.Subject() != actor.Subject {
			return Principal{}, invalidApplicationToken()
		}
		principal, err := PrincipalFromInstallationBearer(actor.Bearer)
		principal.RequestID = actor.RequestID
		return principal, err
	default:
		return Principal{}, missing("project_not_found", "项目不存在或无法访问")
	}
}

func rejectImportExportAutomationExecution(ctx context.Context, actor importexportkit.Actor) error {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return err
	}
	if automationExecutionForActor(ctx, principal) != nil {
		return applicationOperationForbidden()
	}
	return nil
}

func authorizeImportExportRecordForm(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (int64, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return 0, err
	}
	revision, _, err := authorizeRecordForm(ctx, tx, principal, projectID, true)
	return revision, err
}

func loadImportExportProjectAccess(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, pipeline workitemkit.RecordPipeline) (importexportkit.ProjectAccess, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return importexportkit.ProjectAccess{}, err
	}
	access, err := loadRecordAccess(ctx, tx, principal, projectID)
	if err != nil {
		return importexportkit.ProjectAccess{}, err
	}
	return bindImportExportProjectAccess(access, pipeline), nil
}

func bindImportExportProjectAccess(access recordAccess, pipeline workitemkit.RecordPipeline) importexportkit.ProjectAccess {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	definitions := make(map[int64]ProjectDefinition)
	loadDefinition := func(ctx context.Context, revision int64) (ProjectDefinition, error) {
		if definition, ok := definitions[revision]; ok {
			return definition, nil
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
		if err == nil {
			definitions[revision] = definition
		}
		return definition, err
	}
	return importexportkit.ProjectAccess{
		Admin: access.admin,
		CheckCreatable: func(ctx context.Context, typeID string) error {
			_, _, err := access.loadCreatableRecordType(ctx, typeID, access.writing)
			return err
		},
		Definition: func(ctx context.Context, revision int64, typeID string) (importexportkit.Definition, error) {
			definition, err := loadDefinition(ctx, revision)
			if err != nil {
				return importexportkit.Definition{}, err
			}
			return projectImportExportDefinition(definition, typeID), nil
		},
		AllowsField: func(ctx context.Context, typeID string, field importexportkit.Field, write bool) (bool, error) {
			policy := fieldDefinitionAccess(Field{
				ReadRoleIDs: field.ReadRoleIDs, WriteRoleIDs: field.WriteRoleIDs,
				ReadGroupIDs: field.ReadGroupIDs, WriteGroupIDs: field.WriteGroupIDs,
			})
			grants := policy.read
			if write {
				grants = policy.write
			}
			return access.allowsField(ctx, Record{TypeID: typeID}, grants, access.writing)
		},
		CanReadPeerType: func(ctx context.Context, kind importexportkit.WorkItemType) (bool, error) {
			return canReadImportPeerType(ctx, access, ProjectWorkItemType{
				ID: kind.ID, Visibility: kind.Visibility, ReadGroupIDs: kind.ReadGroupIDs,
			})
		},
		CanReadFilterField: func(ctx context.Context, rel importexportkit.Relation) (bool, error) {
			return canReadRelationFilterField(ctx, access, Relation(rel))
		},
		CrossSpacePeers: func(ctx context.Context, typeID string) (map[string]importexportkit.CrossSpacePeer, error) {
			return importExportCrossSpacePeers(ctx, access, typeID)
		},
		VisibleRecord: func(ctx context.Context, recordID string) (importexportkit.Record, error) {
			if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
				return importexportkit.Record{}, err
			}
			record, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
			return projectImportExportRecord(record), err
		},
		CrossSpaceEndpoint: func(ctx context.Context, recordID string) (importexportkit.CrossSpaceEndpoint, error) {
			return loadImportExportEndpoint(ctx, access, recordID)
		},
		MissingRequiredFormFields: func(ctx context.Context, revision int64, typeID string, merged map[string]json.RawMessage) ([]string, error) {
			definition, err := loadDefinition(ctx, revision)
			if err != nil {
				return nil, err
			}
			kind, err := configuredProjectType(definition, typeID)
			if err != nil {
				return nil, err
			}
			form := definitionRecordForm(definition, kind.CreateFormID)
			if form == nil {
				return nil, nil
			}
			fields := projectTypeFields(definition, kind)
			var missingFields []string
			for _, item := range form.Fields {
				if (item.Required || workitemkit.ProjectFormConditionMatches(item.RequiredWhen, merged)) &&
					!recordFormHasRequiredValue(fields[item.FieldID], merged[item.FieldID]) {
					missingFields = append(missingFields, item.FieldID)
				}
			}
			return missingFields, nil
		},
		PrepareCreation: func(ctx context.Context, revision int64, input importexportkit.CreateRecordInput) (importexportkit.Record, error) {
			activePipeline := pipeline
			if activePipeline == nil {
				var err error
				activePipeline, err = recordPipelineFrom(ctx)
				if err != nil {
					return importexportkit.Record{}, err
				}
			}
			accessCtx, err := workItemAccessFromRecordAccess(access)
			if err != nil {
				return importexportkit.Record{}, err
			}
			normalized, err := activePipeline.NormalizeCreateInput(accessCtx.Actor, projectID, workItemCreateInputFrom(fromImportExportCreateInput(input)))
			if err != nil {
				return importexportkit.Record{}, err
			}
			creation, err := activePipeline.PrepareRecordCreationTx(ctx, tx, workitemkit.CreateRecordTxRequest{
				Access:         accessCtx,
				ConfigRevision: revision,
				Input:          normalized,
			}, false)
			return projectImportExportRecord(storeRecordFromWorkItem(creation.Record)), err
		},
		CheckProspectiveAudience: func(ctx context.Context, record importexportkit.Record) error {
			return checkProspectiveImportRecordAudience(ctx, access, Record{ID: record.ID, TypeID: record.TypeID, Values: record.Values})
		},
	}
}

func loadImportExportMemberDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]importexportkit.Member, error) {
	return queryRows(ctx, tx, func(row scanner) (importexportkit.Member, error) {
		var member importexportkit.Member
		err := row.Scan(&member.ID, &member.Login)
		return member, err
	}, `SELECT pm.member_id, COALESCE(l.login, '')
		FROM project_members pm
		JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (pm.tenant_id, pm.member_id)
		LEFT JOIN user_password_logins l ON l.user_id = tm.user_id
		WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND tm.disabled_at IS NULL`,
		tenantID, projectID)
}

func importExportCrossSpacePeers(ctx context.Context, access recordAccess, typeID string) (map[string]importexportkit.CrossSpacePeer, error) {
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID, access.projectID)
	if err != nil {
		return nil, err
	}
	bindings := crossSpaceFieldRelationIDs(snapshot.Bindings, typeID)
	relationIDs := make([]string, 0, len(bindings))
	for _, id := range bindings {
		if id != "" {
			relationIDs = append(relationIDs, id)
		}
	}
	activePeers, err := loadActiveCrossSpaceRelationPeers(ctx, access, relationIDs)
	if err != nil {
		return nil, err
	}
	result := make(map[string]importexportkit.CrossSpacePeer, len(bindings))
	for fieldID, id := range bindings {
		result[fieldID] = importexportkit.CrossSpacePeer{RelationID: id, ProjectID: activePeers[id]}
	}
	return result, nil
}

func loadImportExportCrossSpaceRelation(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (importexportkit.CrossSpaceRelation, error) {
	relation, err := loadCrossSpaceRelation(ctx, tx, tenantID, relationID, false)
	if err != nil {
		return importexportkit.CrossSpaceRelation{}, err
	}
	return importexportkit.CrossSpaceRelation{
		Active: relation.State == crossSpaceRelationActive,
		Source: importexportkit.CrossSpaceRelationEndpoint(relation.Source),
		Target: importexportkit.CrossSpaceRelationEndpoint(relation.Target),
	}, nil
}

func loadImportExportEndpoint(ctx context.Context, access recordAccess, recordID string) (importexportkit.CrossSpaceEndpoint, error) {
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return importexportkit.CrossSpaceEndpoint{}, err
	}
	if err := requireCrossSpaceLinkRecordUpdate(ctx, access, recordID); err != nil {
		if domain, ok := errs.As(err); ok && (domain.Status == 403 || domain.Status == 404) {
			err = invisibleRecord()
		}
		return importexportkit.CrossSpaceEndpoint{}, err
	}
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return importexportkit.CrossSpaceEndpoint{}, err
	}
	return importexportkit.CrossSpaceEndpoint{
		SpaceID: record.SpaceID, ProjectID: record.ProjectID, TypeID: record.TypeID,
		FlowKey: record.flowKey, Disabled: record.typeDisabled,
	}, nil
}

func projectImportExportRecord(record Record) importexportkit.Record {
	return importexportkit.Record{ID: record.ID, TypeID: record.TypeID, Values: record.Values}
}

func fromImportExportCreateInput(input importexportkit.CreateRecordInput) CreateRecordInput {
	result := CreateRecordInput{
		TypeID: input.TypeID, Title: input.Title, Values: input.Values, OwnerID: input.OwnerID,
		AssigneeIDs: input.AssigneeIDs, Schedule: (*Schedule)(input.Schedule),
	}
	if input.InitialLinks != nil {
		result.InitialLinks = make([]CreateRecordInitialLink, len(input.InitialLinks))
		for i, link := range input.InitialLinks {
			result.InitialLinks[i] = CreateRecordInitialLink{RelationID: link.RelationID, Direction: link.Direction, RecordID: link.RecordID}
		}
	}
	if input.CrossSpaceFieldValues != nil {
		result.CrossSpaceFieldValues = make(map[string][]CrossSpaceFieldValue, len(input.CrossSpaceFieldValues))
		for fieldID, values := range input.CrossSpaceFieldValues {
			projected := make([]CrossSpaceFieldValue, len(values))
			for i, value := range values {
				projected[i] = CrossSpaceFieldValue(value)
			}
			result.CrossSpaceFieldValues[fieldID] = projected
		}
	}
	return result
}

func projectImportExportDefinition(definition ProjectDefinition, typeID string) importexportkit.Definition {
	result := importexportkit.Definition{
		Types:     make([]importexportkit.WorkItemType, len(definition.Types)),
		Relations: make([]importexportkit.Relation, len(definition.Relations)),
	}
	for i, rel := range definition.Relations {
		result.Relations[i] = importexportkit.Relation(rel)
	}
	for i, kind := range definition.Types {
		if kind.ID == typeID {
			result.Types[i] = projectImportExportType(definition, kind)
		} else {
			result.Types[i] = importexportkit.WorkItemType{
				ID: kind.ID, Visibility: kind.Visibility, ReadGroupIDs: kind.ReadGroupIDs,
			}
		}
	}
	return result
}

func projectImportExportType(definition ProjectDefinition, kind ProjectWorkItemType) importexportkit.WorkItemType {
	result := importexportkit.WorkItemType{
		ID: kind.ID, IsTask: kind.IsTask, Visibility: kind.Visibility, ReadGroupIDs: kind.ReadGroupIDs,
		HasVisibilityRules: len(kind.VisibilityRules) > 0,
		Fields:             make(map[string]importexportkit.Field, len(kind.FieldBindings)),
		FieldBindings:      make([]importexportkit.FieldBinding, len(kind.FieldBindings)),
		CrossSpaceFields:   make([]importexportkit.CrossSpaceField, len(kind.CrossSpaceFields)),
	}
	for id, field := range projectTypeFields(definition, kind) {
		options := make([]importexportkit.Option, len(field.Options))
		for i, option := range field.Options {
			options[i] = importexportkit.Option(option)
		}
		result.Fields[id] = importexportkit.Field{
			ID: field.ID, Name: field.Name, Kind: field.Kind, Required: field.Required, Options: options,
			ReadRoleIDs: field.ReadRoleIDs, WriteRoleIDs: field.WriteRoleIDs,
			ReadGroupIDs: field.ReadGroupIDs, WriteGroupIDs: field.WriteGroupIDs,
			ValidateValue: func(value json.RawMessage) error { return validateSnapshotFieldValue(field, value) },
		}
	}
	for i, binding := range kind.FieldBindings {
		result.FieldBindings[i] = importexportkit.FieldBinding{
			FieldID: binding.FieldID, Required: binding.Required, DefaultValue: binding.DefaultValue,
		}
	}
	for i, field := range kind.CrossSpaceFields {
		result.CrossSpaceFields[i] = importexportkit.CrossSpaceField{
			ID: field.ID, Name: field.Name, Contexts: field.Contexts, RequiredOnCreate: field.RequiredOnCreate,
		}
	}
	if form := definitionRecordForm(definition, kind.CreateFormID); form != nil {
		result.FormFields = make([]importexportkit.FormField, len(form.Fields))
		for i, field := range form.Fields {
			result.FormFields[i] = importexportkit.FormField{FieldID: field.FieldID, Required: field.Required}
		}
	}
	return result
}
