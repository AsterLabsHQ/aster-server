package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// ImportExportProjectCollaborators connects import previews to the exact
// transaction-bound work-item authorization and creation pipeline.
func (s *Service) ImportExportProjectCollaborators() importexporttx.Collaborators {
	return importexporttx.Collaborators{
		CellRules: importexportmodel.CellRules{
			NormalizeTitle:     workitemmodel.NormalizeTitle,
			NormalizeAssignees: workitemmodel.NormalizeAssignees,
			NormalizeSchedule: func(schedule *importexportmodel.Schedule) (*importexportmodel.Schedule, error) {
				normalized, err := planningmodel.NormalizeSchedule((*planningmodel.Schedule)(schedule))
				return (*importexportmodel.Schedule)(normalized), err
			},
		},
		RejectAutomationExecution: rejectImportExportAutomationExecution,
		AuthorizeRecordForm:       authorizeImportExportRecordForm,
		LoadAccess:                s.loadImportExportProjectAccess,
		LoadMemberDirectory:       loadImportExportMemberDirectory,
		LoadCrossSpaceRelation:    loadImportExportCrossSpaceRelation,
	}
}

func importExportActor(actor importexportmodel.Actor) (workitembiz.Actor, error) {
	switch actor.Kind() {
	case authz.Member, authz.Installation:
	default:
		return workitembiz.Actor{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if actor.IsApplication() && actor.Bearer.Subject() != (authz.Subject{}) && actor.Bearer.Subject() != actor.Subject {
		return workitembiz.Actor{}, invalidApplicationToken()
	}
	return workitembiz.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, nil
}

func rejectImportExportAutomationExecution(ctx context.Context, actor importexportmodel.Actor) error {
	scoped, err := importExportActor(actor)
	if err != nil {
		return err
	}
	if automationExecutionForActor(ctx, scoped) != nil {
		return applicationOperationForbidden()
	}
	return nil
}

func authorizeImportExportRecordForm(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string) (int64, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return 0, err
	}
	revision, _, err := authorizeRecordForm(ctx, tx, scoped, projectID, true)
	return revision, err
}

func (s *Service) loadImportExportProjectAccess(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string) (importexportmodel.ProjectAccess, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return importexportmodel.ProjectAccess{}, err
	}
	access, err := loadRecordAccess(ctx, tx, scoped, projectID)
	if err != nil {
		return importexportmodel.ProjectAccess{}, err
	}
	access.projectDefinitions = make(recordProjectDefinitions)
	return s.bindImportExportProjectAccess(access), nil
}

func importWorkItemScope(access recordAccess) workitemmodel.AccessContext {
	return workitemmodel.AccessContext{
		Actor: access.actor, ProjectID: access.projectID, Admin: access.admin,
		ProjectEditor: access.projectEditor, Writing: access.writing,
	}
}

func (s *Service) bindImportExportProjectAccess(access recordAccess) importexportmodel.ProjectAccess {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	loadDefinition := func(ctx context.Context, revision int64) (configmodel.ProjectDefinition, error) {
		return access.projectDefinitions.load(ctx, tx, actor.TenantID(), projectID, revision)
	}
	return importexportmodel.ProjectAccess{
		Admin:          access.admin,
		CheckReadScope: access.checkImportReadScope,
		CheckCreatable: func(ctx context.Context, typeID string) error {
			return access.loadCreatableRecordType(ctx, typeID, access.writing)
		},
		CheckTypeAccessible: func(ctx context.Context, typeID string) error {
			return access.loadUpdatableRecordType(ctx, typeID, access.writing)
		},
		Definition: func(ctx context.Context, revision int64, typeID string) (importexportmodel.Definition, error) {
			definition, err := loadDefinition(ctx, revision)
			if err != nil {
				return importexportmodel.Definition{}, err
			}
			return projectImportExportDefinition(definition, typeID), nil
		},
		AllowsField: func(ctx context.Context, typeID string, field importexportmodel.Field, write bool) (bool, error) {
			policy := fieldDefinitionAccess(configmodel.Field{
				ReadRoleIDs: field.ReadRoleIDs, WriteRoleIDs: field.WriteRoleIDs,
				ReadGroupIDs: field.ReadGroupIDs, WriteGroupIDs: field.WriteGroupIDs,
			})
			grants := policy.read
			if write {
				grants = policy.write
			}
			return access.allowsField(ctx, linkRecord{TypeID: typeID}, grants, access.writing)
		},
		CanReadPeerType: func(ctx context.Context, kind importexportmodel.WorkItemType) (bool, error) {
			return canReadImportPeerType(ctx, access, configmodel.ProjectWorkItemType{
				ID: kind.ID, Visibility: kind.Visibility, ReadGroupIDs: kind.ReadGroupIDs,
			})
		},
		CanReadFilterField: func(ctx context.Context, rel importexportmodel.Relation) (bool, error) {
			return canReadRelationFilterField(ctx, access, configmodel.Relation(rel))
		},
		CrossSpacePeers: func(ctx context.Context, typeID string) (map[string]importexportmodel.CrossSpacePeer, error) {
			return importExportCrossSpacePeers(ctx, access, typeID)
		},
		VisibleRecord: func(ctx context.Context, recordID string) (importexportmodel.Record, error) {
			if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
				return importexportmodel.Record{}, err
			}
			record, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
			return projectImportExportRecord(record), err
		},
		LoadUpdateBatch: func(ctx context.Context, inputs []importexportmodel.UpdateRecordInput, members map[string]bool) (importexportmodel.UpdateBatch, error) {
			return s.loadImportUpdateBatch(ctx, access, inputs, members)
		},
		CrossSpaceEndpoint: func(ctx context.Context, recordID string) (importexportmodel.CrossSpaceEndpoint, error) {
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
				item.Required = item.Required || (item.VisibleWhen != nil && fields[item.FieldID].Required)
				if workitemmodel.RecordFormFieldRequired(item, merged) &&
					!recordFormHasRequiredValue(fields[item.FieldID], merged[item.FieldID]) {
					missingFields = append(missingFields, item.FieldID)
				}
			}
			return missingFields, nil
		},
		PrepareCreation: func(ctx context.Context, revision int64, input importexportmodel.CreateRecordInput) (importexportmodel.Record, error) {
			normalized, err := s.normalizeCreateRecordInput(actor, projectID, fromImportExportCreateInput(input))
			if err != nil {
				return importexportmodel.Record{}, err
			}
			rowAccess := recordAccessFromContext(tx, importWorkItemScope(access))
			rowAccess.projectDefinitions = access.projectDefinitions
			creation, err := s.prepareRecordCreation(ctx, tx, rowAccess, actor, projectID, revision, normalized, recordCreationOptions{}, false)
			return importexportmodel.Record{ID: creation.Record.ID, TypeID: creation.Record.TypeID, Values: creation.Record.Values}, err
		},
		CheckProspectiveAudience: func(ctx context.Context, record importexportmodel.Record) error {
			return checkProspectiveImportRecordAudience(ctx, access, record)
		},
	}
}

func loadImportExportMemberDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]importexportmodel.Member, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id, COALESCE(l.login, '')
		FROM project_members pm
		JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (pm.tenant_id, pm.member_id)
		LEFT JOIN managed_logins l ON (l.tenant_id, l.user_id) = (tm.tenant_id, tm.user_id)
		WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND tm.disabled_at IS NULL`, tenantID, projectID)
	return scanRows(rows, err, func(row scanner) (importexportmodel.Member, error) {
		var member importexportmodel.Member
		err := row.Scan(&member.ID, &member.Login)
		return member, err
	})
}

func importExportCrossSpacePeers(ctx context.Context, access recordAccess, typeID string) (map[string]importexportmodel.CrossSpacePeer, error) {
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
	bindings := crossspacemodel.FieldRelationIDs(snapshot.Bindings, typeID)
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
	result := make(map[string]importexportmodel.CrossSpacePeer, len(bindings))
	for fieldID, id := range bindings {
		result[fieldID] = importexportmodel.CrossSpacePeer{RelationID: id, ProjectID: activePeers[id]}
	}
	return result, nil
}

func loadImportExportCrossSpaceRelation(ctx context.Context, tx *sql.Tx, tenantID, relationID string) (importexportmodel.CrossSpaceRelation, error) {
	relation, err := loadCrossSpaceRelation(ctx, tx, tenantID, relationID)
	if err != nil {
		return importexportmodel.CrossSpaceRelation{}, err
	}
	return importexportmodel.CrossSpaceRelation{
		Active: relation.State == crossSpaceRelationActive,
		Source: importexportmodel.CrossSpaceRelationEndpoint(relation.Source),
		Target: importexportmodel.CrossSpaceRelationEndpoint(relation.Target),
	}, nil
}

func loadImportExportEndpoint(ctx context.Context, access recordAccess, recordID string) (importexportmodel.CrossSpaceEndpoint, error) {
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return importexportmodel.CrossSpaceEndpoint{}, err
	}
	if err := requireCrossSpaceLinkRecordUpdate(ctx, access, recordID); err != nil {
		if domain, ok := errs.As(err); ok && (domain.Status == 403 || domain.Status == 404) {
			err = invisibleRecord()
		}
		return importexportmodel.CrossSpaceEndpoint{}, err
	}
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID, false)
	if err != nil {
		return importexportmodel.CrossSpaceEndpoint{}, err
	}
	return importexportmodel.CrossSpaceEndpoint{
		SpaceID: record.SpaceID, ProjectID: record.ProjectID, TypeID: record.TypeID,
		FlowKey: record.flowKey, Disabled: record.typeDisabled,
	}, nil
}

func projectImportExportRecord(record linkRecord) importexportmodel.Record {
	return importexportmodel.Record{ID: record.ID, TypeID: record.TypeID, Values: record.Values}
}

func fromImportExportCreateInput(input importexportmodel.CreateRecordInput) workitembiz.CreateWorkItemInput {
	result := workitembiz.CreateWorkItemInput{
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
		result.CrossSpaceFieldValues = make(map[string][]workitemmodel.CrossSpaceFieldValue, len(input.CrossSpaceFieldValues))
		for fieldID, values := range input.CrossSpaceFieldValues {
			projected := make([]workitemmodel.CrossSpaceFieldValue, len(values))
			for i, value := range values {
				projected[i] = workitemmodel.CrossSpaceFieldValue(value)
			}
			result.CrossSpaceFieldValues[fieldID] = projected
		}
	}
	return result
}

func projectImportExportDefinition(definition configmodel.ProjectDefinition, typeID string) importexportmodel.Definition {
	result := importexportmodel.Definition{
		Types:     make([]importexportmodel.WorkItemType, len(definition.Types)),
		Relations: make([]importexportmodel.Relation, len(definition.Relations)),
	}
	for i, rel := range definition.Relations {
		result.Relations[i] = importexportmodel.Relation(rel)
	}
	for i, kind := range definition.Types {
		if kind.ID == typeID {
			result.Types[i] = projectImportExportType(definition, kind)
		} else {
			result.Types[i] = importexportmodel.WorkItemType{
				ID: kind.ID, Visibility: kind.Visibility, ReadGroupIDs: kind.ReadGroupIDs,
			}
		}
	}
	return result
}

func projectImportExportType(definition configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) importexportmodel.WorkItemType {
	form := definitionRecordForm(definition, kind.CreateFormID)
	// The preview checks conditional requirements after merging each row with defaults.
	conditional := make(map[string]bool)
	if form != nil {
		for _, field := range form.Fields {
			conditional[field.FieldID] = field.VisibleWhen != nil
		}
	}
	result := importexportmodel.WorkItemType{
		ID: kind.ID, IsTask: kind.IsTask, Visibility: kind.Visibility, ReadGroupIDs: kind.ReadGroupIDs,
		HasVisibilityRules: len(kind.VisibilityRules) > 0,
		Fields:             make(map[string]importexportmodel.Field, len(kind.FieldBindings)),
		FieldBindings:      make([]importexportmodel.FieldBinding, len(kind.FieldBindings)),
		CrossSpaceFields:   make([]importexportmodel.CrossSpaceField, len(kind.CrossSpaceFields)),
	}
	for id, field := range projectTypeFields(definition, kind) {
		field.Required = field.Required && !conditional[id]
		options := make([]importexportmodel.Option, len(field.Options))
		for i, option := range field.Options {
			options[i] = importexportmodel.Option{
				ID: option.ID, Label: option.Label, Disabled: option.Disabled, ParentID: option.ParentID,
			}
		}
		result.Fields[id] = importexportmodel.Field{
			ID: field.ID, Name: field.Name, Kind: field.Kind, Required: field.Required, Options: options,
			ReadRoleIDs: field.ReadRoleIDs, WriteRoleIDs: field.WriteRoleIDs,
			ReadGroupIDs: field.ReadGroupIDs, WriteGroupIDs: field.WriteGroupIDs,
			ValidateValue: func(value json.RawMessage) error {
				if err := validateSnapshotFieldValue(field, value); err != nil {
					return err
				}
				return workitemmodel.ValidateFieldValueOptionAvailability(field, nil, value)
			},
			ValidateUpdateValue: func(value json.RawMessage) error {
				return validateSnapshotFieldValue(field, value)
			},
		}
	}
	for i, binding := range kind.FieldBindings {
		result.FieldBindings[i] = importexportmodel.FieldBinding{
			FieldID: binding.FieldID, Required: binding.Required && !conditional[binding.FieldID], DefaultValue: binding.DefaultValue,
		}
	}
	for i, field := range kind.CrossSpaceFields {
		result.CrossSpaceFields[i] = importexportmodel.CrossSpaceField{
			ID: field.ID, Name: field.Name, Contexts: field.Contexts, RequiredOnCreate: field.RequiredOnCreate,
		}
	}
	if form != nil {
		result.FormFields = make([]importexportmodel.FormField, len(form.Fields))
		for i, field := range form.Fields {
			result.FormFields[i] = importexportmodel.FormField{FieldID: field.FieldID, Required: field.Required && !conditional[field.FieldID]}
		}
	}
	return result
}

func canReadImportPeerType(ctx context.Context, access recordAccess, peer configmodel.ProjectWorkItemType) (bool, error) {
	if peer.ID == "" {
		return false, nil
	}
	if access.admin {
		return true, nil
	}
	if access.actor.IsApplication() && peer.Visibility == participantsRecordVisibility {
		return false, nil
	}
	return access.canReadTypeGroups(ctx, peer.ReadGroupIDs, access.writing)
}

func canReadRelationFilterField(ctx context.Context, access recordAccess, rel configmodel.Relation) (bool, error) {
	if access.admin || rel.TargetFieldID == "" {
		return true, nil
	}
	fields, err := access.fieldPolicies(ctx, rel.TargetTypeID)
	if err != nil {
		return false, err
	}
	policy, exists := fields[rel.TargetFieldID]
	if !exists {
		return false, nil
	}
	return access.allowsField(ctx, linkRecord{TypeID: rel.TargetTypeID}, policy.read, access.writing)
}

func loadActiveCrossSpaceRelationPeers(ctx context.Context, access recordAccess, relationIDs []string) (map[string]string, error) {
	if len(relationIDs) == 0 {
		return map[string]string{}, nil
	}
	type pair struct {
		relationID    string
		peerProjectID string
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT id, CASE WHEN source_project_id = $2 THEN target_project_id ELSE source_project_id END
		FROM cross_space_relations
		WHERE tenant_id = $1 AND state = 'active' AND id = ANY($3::text[])
			AND (source_project_id = $2 OR target_project_id = $2)`,
		access.actor.TenantID(), access.projectID, relationIDs)
	items, err := scanRows(rows, err, func(row scanner) (pair, error) {
		var p pair
		err := row.Scan(&p.relationID, &p.peerProjectID)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(items))
	for _, item := range items {
		result[item.relationID] = item.peerProjectID
	}
	return result, nil
}

func checkProspectiveImportRecordAudience(ctx context.Context, access recordAccess, record importexportmodel.Record) error {
	if access.admin {
		return nil
	}
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT project_record_audience_allows(tenant_id, project_id,
		NULL::uuid, NULLIF($4, ''), $5::jsonb, visibility_rules, NULLIF($4, ''))
		FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID(), access.projectID, record.TypeID, access.memberID(), string(attributes)).Scan(&allowed)
	if err == nil && !allowed {
		return recordAudienceForbidden()
	}
	return err
}

// ImportExportProjectWriteRevisionTx rechecks the queued project's scope while locked.
func ImportExportProjectWriteRevisionTx(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string) (int64, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return 0, err
	}
	return projectRevisionForScope(ctx, tx, scoped, projectID, applicationScopeWorkItemsWrite, true)
}

// ImportExportSharedProjectWriteRevisionTx rechecks scope under the anchor's shared lock.
func ImportExportSharedProjectWriteRevisionTx(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string) (int64, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return 0, err
	}
	return lockSharedRecordCreationProjectRevision(ctx, tx, scoped, projectID)
}

// ImportExportAllowsSharedCreationTx reports whether a row can create only its own work item.
func ImportExportAllowsSharedCreationTx(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string, revision int64, typeID string) (bool, error) {
	return canShareRecordCreationProjectTx(ctx, tx, actor.TenantID(), projectID, revision, typeID, false)
}

// LockImportExportTenantDirectoryTx fences member and project permissions for a batch.
func LockImportExportTenantDirectoryTx(ctx context.Context, tx *sql.Tx, tenantID string) error {
	return lockTenantDirectory(ctx, tx, tenantID, false)
}

// ImportExportApplicationScopesTx snapshots the authenticated installation's live scopes.
func ImportExportApplicationScopesTx(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor) ([]string, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return nil, err
	}
	return liveApplicationScopesForActor(ctx, tx, scoped)
}

// ImportExportWriteAccessTx binds record creation to the current row savepoint's
// transaction, the authorized scope, and the project rows locked by the batch.
func (s *Service) ImportExportWriteAccessTx(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string) (importexportmodel.WriteProjectAccess, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return importexportmodel.WriteProjectAccess{}, err
	}
	access, err := loadRecordWriteAccess(ctx, tx, scoped, projectID)
	if err != nil {
		return importexportmodel.WriteProjectAccess{}, err
	}
	access.projectDefinitions = make(recordProjectDefinitions)
	pipeline := s.Pipeline()
	return importexportmodel.WriteProjectAccess{
		ProjectAccess: s.bindImportExportProjectAccess(access),
		CreateWorkItem: func(ctx context.Context, revision int64, importID string, input importexportmodel.CreateRecordInput, datePlan importexportmodel.DateRulePlan, lockedProjects map[string]bool) (string, error) {
			accessCtx := importWorkItemScope(access)
			normalized, err := pipeline.NormalizeCreateInput(accessCtx.Actor, projectID, fromImportExportCreateInput(input))
			if err != nil {
				return "", err
			}
			for _, values := range normalized.CrossSpaceFieldValues {
				for _, value := range values {
					if !lockedProjects[value.ProjectID] {
						return "", crossSpaceLinkUnavailable()
					}
				}
			}
			var dateRuleProjects []string
			if datePlan != nil {
				dateRuleProjects = datePlan.ProjectIDs()
			}
			dateProjectsLocked := !slices.ContainsFunc(dateRuleProjects, func(id string) bool {
				_, locked := lockedProjects[id]
				return !locked
			})
			record, _, err := pipeline.CreateRecordWithPipelineTx(ctx, tx, workitemmodel.CreateRecordTxRequest{
				Access: accessCtx, ConfigRevision: revision, Input: normalized, ImportID: importID,
			}, datePlan, dateProjectsLocked)
			return record.ID, err
		},
	}, nil
}

func loadImportTargetIDs(ctx context.Context, access recordAccess, inputs []importexportmodel.UpdateRecordInput) ([]string, error) {
	var ids, prefixes []string
	var numbers []int64
	for _, input := range inputs {
		if input.RecordID != "" {
			if workitembiz.ValidWorkItemID(input.RecordID) {
				ids = append(ids, input.RecordID)
			}
		} else if prefix, number, ok := validate.ParseRecordDisplayCode(input.DisplayCode); ok {
			prefixes = append(prefixes, prefix)
			numbers = append(numbers, number)
		}
	}
	if len(numbers) > 0 {
		rows, err := access.tx.QueryContext(ctx, `SELECT r.id
			FROM unnest($3::text[], $4::bigint[]) AS code(prefix, number)
			JOIN project_record_number_series series
				ON (series.tenant_id, series.project_id, series.prefix) = ($1, $2, code.prefix)
			JOIN records r ON (r.tenant_id, r.project_id, r.number_series_id, r.record_number)
				= (series.tenant_id, series.project_id, series.id, code.number)
			WHERE `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active),
			access.actor.TenantID(), access.projectID, prefixes, numbers, access.memberID(), access.admin)
		resolved, err := scanRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		ids = append(ids, resolved...)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (s *Service) loadImportUpdateBatch(ctx context.Context, access recordAccess, inputs []importexportmodel.UpdateRecordInput, members map[string]bool) (importexportmodel.UpdateBatch, error) {
	ids, err := loadImportTargetIDs(ctx, access, inputs)
	if err != nil {
		return importexportmodel.UpdateBatch{}, err
	}
	batch := importexportmodel.UpdateBatch{
		Records: make(map[string]importexportmodel.Record, len(ids)),
		Codes:   make(map[string]string, len(ids)),
	}
	if len(ids) == 0 {
		return batch, nil
	}
	// A historical report needs only the current visibility of the saved IDs.
	if members == nil {
		visible, err := access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
		if err != nil {
			return importexportmodel.UpdateBatch{}, err
		}
		for id := range visible {
			batch.Records[id] = importexportmodel.Record{ID: id}
		}
		return batch, nil
	}
	access, err = access.loadRecordFacts(ctx, ids, authzsql.Active, factRequest{members: members})
	if err != nil {
		return importexportmodel.UpdateBatch{}, err
	}
	for id := range access.facts.revisions {
		record, ok := access.facts.records[id]
		if !ok {
			continue
		}
		values, err := access.projectRecordFieldValues(ctx, record, record.Values)
		if err != nil {
			return importexportmodel.UpdateBatch{}, err
		}
		batch.Records[id] = importexportmodel.Record{
			ID: id, TypeID: record.TypeID, Title: record.Title, Values: values,
			AssigneeIDs: record.AssigneeIDs, Schedule: (*importexportmodel.Schedule)(record.Schedule),
		}
		if record.DisplayCode != "" {
			batch.Codes[record.DisplayCode] = id
		}
	}
	batch.PrepareUpdates = func(ctx context.Context, revision int64, inputs []importexportmodel.UpdateRecordInput) ([]importexportmodel.UpdateRecordResult, error) {
		results := make([]importexportmodel.UpdateRecordResult, len(inputs))
		proposed := make([]workitembiz.Record, len(inputs))
		for i, input := range inputs {
			result, err := s.applyImportExportRecordUpdate(ctx, access, revision, "", input, &proposed[i])
			if _, _, fatal := rejectionReason(err); fatal != nil {
				return nil, fatal
			}
			result.Rejected = err
			results[i] = result
		}
		denied, err := access.deniedAudiences(ctx, proposed)
		if err != nil {
			return nil, err
		}
		for i := range denied {
			results[i].Rejected = recordAudienceForbidden()
		}
		return results, nil
	}
	if access.writing {
		batch.UpdateRecord = func(ctx context.Context, revision int64, importID string, input importexportmodel.UpdateRecordInput) (importexportmodel.UpdateRecordResult, error) {
			return s.applyImportExportRecordUpdate(ctx, access, revision, importID, input, nil)
		}
	}
	return batch, nil
}

func (s *Service) applyImportExportRecordUpdate(ctx context.Context, rowAccess recordAccess, revision int64, importID string,
	input importexportmodel.UpdateRecordInput, proposed *workitembiz.Record,
) (importexportmodel.UpdateRecordResult, error) {
	dryRun := proposed != nil
	if _, visible := rowAccess.facts.revisions[input.RecordID]; !visible {
		return importexportmodel.UpdateRecordResult{}, invisibleRecord()
	}
	before, err := rowAccess.fullRecord(ctx, input.RecordID)
	if err != nil {
		return importexportmodel.UpdateRecordResult{}, err
	}
	if before.TypeID != input.TypeID {
		return importexportmodel.UpdateRecordResult{}, invalid("record_type_mismatch", "工作项类型与当前导入会话不一致")
	}

	// Empty rows still require both batch and ordinary update rights.
	if input.Title == nil && len(input.Values) == 0 && input.AssigneeIDs == nil && input.Schedule == nil {
		if err := rowAccess.requireBatchUpdateAccess(ctx, before.ID); err != nil {
			return importexportmodel.UpdateRecordResult{}, err
		}
		return importUpdateDecision(before, recordUpdate{}, false)
	}

	definition, err := rowAccess.projectDefinitions.load(ctx, rowAccess.tx, rowAccess.actor.TenantID(), rowAccess.projectID, revision)
	if err != nil {
		return importexportmodel.UpdateRecordResult{}, err
	}
	kind, err := configuredProjectType(definition, before.TypeID)
	if err != nil {
		return importexportmodel.UpdateRecordResult{}, err
	}
	var values map[string]json.RawMessage
	if len(input.Values) > 0 {
		fields := rowAccess.facts.typeFields(definition, kind)
		values = mergeImportPartialDateRanges(fields, before.Values, input.Values)
	}
	var schedule *Schedule
	if input.Schedule != nil {
		copied := Schedule(*input.Schedule)
		// Preserve omitted schedule parts (start, due, estimate) instead of clearing them.
		if before.Schedule != nil {
			if copied.StartDate == "" {
				copied.StartDate = before.Schedule.StartDate
			}
			if copied.DueDate == "" {
				copied.DueDate = before.Schedule.DueDate
			}
			if before.Schedule.EstimateMinutes != nil {
				est := *before.Schedule.EstimateMinutes
				copied.EstimateMinutes = &est
			}
		}
		schedule = &copied
	}

	txInput := workitemtx.UpdateRecordTxInput{
		Revision:    before.Revision,
		Title:       input.Title,
		Values:      values,
		AssigneeIDs: input.AssigneeIDs,
		Schedule:    schedule,
		ImportID:    importID,
	}
	update, err := normalizeRecordUpdate(rowAccess.actor, txInput)
	if err != nil {
		return importexportmodel.UpdateRecordResult{}, err
	}
	update.batch = true
	// Preflight checks all proposed audiences together. Related participants
	// are checked again inside the update under the project and group locks.
	update.deferRecordAudienceCheck = true
	after, err := s.updateRecordInTransaction(ctx, rowAccess, revision, before.ID, update, dryRun)
	if err != nil {
		if domain, ok := errs.As(err); ok && domain.Code == "field_write_forbidden" && len(values) > 0 {
			if forbiddenIDs := forbiddenImportFieldIDs(ctx, rowAccess, before, values); len(forbiddenIDs) > 0 {
				err = domain.WithDetails(map[string]any{"fieldIds": forbiddenIDs})
			}
		}
		return importexportmodel.UpdateRecordResult{}, err
	}
	if !dryRun {
		return importexportmodel.UpdateRecordResult{RecordID: before.ID, Changed: after.Revision != before.Revision}, nil
	}
	*proposed = after
	changed := after.Title != before.Title ||
		!slices.Equal(before.AssigneeIDs, after.AssigneeIDs) ||
		!schedulesEqual(before.Schedule, after.Schedule) ||
		len(changedRecordFields(before.Values, after.Values)) > 0
	return importUpdateDecision(before, update, changed)
}

func importUpdateDecision(before workitembiz.Record, update recordUpdate, changed bool) (importexportmodel.UpdateRecordResult, error) {
	// Bind the resolved inputs, including an explicit no-op, to the observed revision.
	raw, err := json.Marshal(struct {
		ID          string
		Revision    int64
		Changed     bool
		Title       *string
		Values      map[string]json.RawMessage
		AssigneeIDs []string
		Schedule    *Schedule
	}{
		ID: before.ID, Revision: before.Revision, Changed: changed,
		Title: update.Title, Values: update.Values, AssigneeIDs: update.AssigneeIDs, Schedule: update.Schedule,
	})
	if err != nil {
		return importexportmodel.UpdateRecordResult{}, err
	}
	digest := sha256.Sum256(raw)
	return importexportmodel.UpdateRecordResult{RecordID: before.ID, Changed: changed, Digest: hex.EncodeToString(digest[:])}, nil
}

func mergeImportPartialDateRanges(fields map[string]configmodel.Field, before, submitted map[string]json.RawMessage) map[string]json.RawMessage {
	var merged map[string]json.RawMessage
	for id, raw := range submitted {
		if fields[id].Kind != "date_range" {
			continue
		}
		var next struct {
			StartDate string `json:"startDate"`
			EndDate   string `json:"endDate"`
		}
		if json.Unmarshal(raw, &next) != nil || (next.StartDate != "" && next.EndDate != "") {
			continue
		}
		var prev struct {
			StartDate string `json:"startDate"`
			EndDate   string `json:"endDate"`
		}
		if len(before[id]) == 0 || json.Unmarshal(before[id], &prev) != nil {
			continue
		}
		if next.StartDate == "" {
			next.StartDate = prev.StartDate
		}
		if next.EndDate == "" {
			next.EndDate = prev.EndDate
		}
		encoded, err := json.Marshal(next)
		if err != nil {
			continue
		}
		if merged == nil {
			merged = maps.Clone(submitted)
		}
		merged[id] = encoded
	}
	if merged != nil {
		return merged
	}
	return submitted
}

func forbiddenImportFieldIDs(ctx context.Context, access recordAccess, record workitembiz.Record, values map[string]json.RawMessage) []string {
	if access.admin || len(values) == 0 {
		return nil
	}
	policies, err := access.fieldPoliciesFor(ctx, record.TypeID, mapKeys(values))
	if err != nil {
		return nil
	}
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(values)) {
		policy, ok := policies[id]
		if !ok {
			continue
		}
		canRead, err := access.allowsRecordField(ctx, record, policy.read, false)
		if err != nil || !canRead {
			continue
		}
		canWrite, err := access.allowsRecordField(ctx, record, policy.write, false)
		if err != nil || !canWrite {
			ids = append(ids, id)
		}
	}
	return ids
}

// LockImportExportCreationProjectsTx locks both writable targets and readable
// date-rule sources in project-ID order. The worker reauthorizes the anchor.
func LockImportExportCreationProjectsTx(ctx context.Context, tx *sql.Tx, actor importexportmodel.Actor, projectID string, targets map[string]bool, dateRuleProjects []string, sharedProjectLock bool) (map[string]bool, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return nil, err
	}
	return lockRecordCreationProjects(ctx, tx, scoped, projectID, targets, dateRuleProjects, true, sharedProjectLock)
}
