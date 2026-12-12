package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

// ImportExportProjectCollaborators connects import previews to the exact
// transaction-bound work-item authorization and creation pipeline.
func (s *Service) ImportExportProjectCollaborators() importexportkit.Collaborators {
	return importexportkit.Collaborators{
		CellRules: importexportkit.CellRules{
			NormalizeTitle:     workitemkit.NormalizeTitle,
			NormalizeAssignees: workitemkit.NormalizeAssignees,
			NormalizeSchedule: func(schedule *importexportkit.Schedule) (*importexportkit.Schedule, error) {
				normalized, err := planningkit.NormalizeSchedule((*planningkit.Schedule)(schedule))
				return (*importexportkit.Schedule)(normalized), err
			},
		},
		RejectAutomationExecution: rejectImportExportAutomationExecution,
		AuthorizeRecordForm:       authorizeImportExportRecordForm,
		LoadAccess:                s.loadImportExportProjectAccess,
		LoadMemberDirectory:       loadImportExportMemberDirectory,
		LoadCrossSpaceRelation:    loadImportExportCrossSpaceRelation,
	}
}

func importExportActor(actor importexportkit.Actor) (Actor, error) {
	switch actor.Kind() {
	case authz.Member, authz.Installation:
	default:
		return Actor{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if actor.IsApplication() && actor.Bearer.Subject() != (authz.Subject{}) && actor.Bearer.Subject() != actor.Subject {
		return Actor{}, invalidApplicationToken()
	}
	return Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, nil
}

func rejectImportExportAutomationExecution(ctx context.Context, actor importexportkit.Actor) error {
	scoped, err := importExportActor(actor)
	if err != nil {
		return err
	}
	if automationExecutionForActor(ctx, scoped) != nil {
		return applicationOperationForbidden()
	}
	return nil
}

func authorizeImportExportRecordForm(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (int64, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return 0, err
	}
	revision, _, err := authorizeRecordForm(ctx, tx, scoped, projectID, true)
	return revision, err
}

func (s *Service) loadImportExportProjectAccess(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (importexportkit.ProjectAccess, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return importexportkit.ProjectAccess{}, err
	}
	access, err := loadRecordAccess(ctx, tx, scoped, projectID)
	if err != nil {
		return importexportkit.ProjectAccess{}, err
	}
	access.projectDefinitions = make(recordProjectDefinitions)
	return s.bindImportExportProjectAccess(access), nil
}

func importWorkItemScope(access recordAccess) workitemkit.AccessContext {
	return workitemkit.AccessContext{
		Actor: access.actor, ProjectID: access.projectID, Admin: access.admin,
		ProjectEditor: access.projectEditor, Writing: access.writing,
	}
}

func (s *Service) bindImportExportProjectAccess(access recordAccess) importexportkit.ProjectAccess {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	loadDefinition := func(ctx context.Context, revision int64) (configmodel.ProjectDefinition, error) {
		return access.projectDefinitions.load(ctx, tx, actor.TenantID(), projectID, revision)
	}
	return importexportkit.ProjectAccess{
		Admin: access.admin,
		CheckMediaCreation: func(ctx context.Context, typeID string) error {
			if actor.IsApplication() {
				if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
					return err
				}
			}
			var enabled bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM entity_types t JOIN field_defs f
                ON (f.tenant_id,f.project_id,f.type_id)=(t.tenant_id,t.project_id,t.id)
                WHERE (t.tenant_id,t.project_id,t.id)=($1,$2,$3) AND t.versioned_media AND f.id='sys_media_versions' AND f.kind='media_versions')`,
				actor.TenantID(), projectID, typeID).Scan(&enabled); err != nil {
				return err
			}
			if !enabled {
				return fieldWriteForbidden()
			}
			policies, err := access.fieldPolicies(ctx, typeID)
			if err != nil {
				return err
			}
			policy, exists := policies["sys_media_versions"]
			if !exists {
				return fieldWriteForbidden()
			}
			for _, grant := range []recordFieldGrant{policy.read, policy.write} {
				// Members can acquire a role through creation defaults. The prospective
				// assignment and final persisted audience are checked separately per row.
				if access.memberID() != "" && len(grant.roles) > 0 {
					continue
				}
				ok, err := access.allowsField(ctx, linkRecord{TypeID: typeID}, grant, access.writing)
				if err != nil {
					return err
				}
				if !ok {
					return fieldWriteForbidden()
				}
			}
			return nil
		},
		VisibleImportVersions: func(ctx context.Context, importID string) ([]importexportkit.ImportVersion, error) {
			if actor.IsApplication() {
				scopes, err := liveApplicationScopesForActor(ctx, tx, actor)
				if err != nil {
					return nil, err
				}
				if !slices.Contains(scopes, applicationScopeWorkItemsRead) {
					return nil, nil
				}
			}
			// Bind to the successful first delivery, even after later appends.
			rows, err := tx.QueryContext(ctx, `SELECT i.row_number,r.id,v.id
                FROM record_import_rows i JOIN records r ON (r.tenant_id,r.project_id,r.id)=(i.tenant_id,i.project_id,i.created_record_id)
                JOIN record_versions v ON (v.tenant_id,v.project_id,v.record_id,v.file_id)=(r.tenant_id,r.project_id,r.id,i.media_upload_id)
                JOIN entity_types t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.type_id)
                JOIN field_defs f ON (f.tenant_id,f.project_id,f.type_id)=(r.tenant_id,r.project_id,r.type_id)
                WHERE (i.tenant_id,i.project_id,i.import_id)=($1,$2,$5) AND i.execution_status='created' AND v.version_no=1
                AND t.versioned_media AND f.id='sys_media_versions' AND f.kind='media_versions'
                AND ($3::text<>'' OR (project_public_field_allows(f.read_role_ids,f.read_group_ids)
                    AND `+authzsql.PublicAudience(authzsql.Table("r"), authzsql.Table("t"))+`))
                AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
                AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("f"), authzsql.Param(3), authzsql.Param(4))+`
                ORDER BY i.row_index`, actor.TenantID(), projectID, access.memberID(), access.admin, importID)
			return scanRows(rows, err, func(row scanner) (importexportkit.ImportVersion, error) {
				v := importexportkit.ImportVersion{Kind: "record_version"}
				err := row.Scan(&v.RowNumber, &v.RecordID, &v.VersionID)
				return v, err
			})
		},
		CheckCreatable: func(ctx context.Context, typeID string) error {
			return access.loadCreatableRecordType(ctx, typeID, access.writing)
		},
		Definition: func(ctx context.Context, revision int64, typeID string) (importexportkit.Definition, error) {
			definition, err := loadDefinition(ctx, revision)
			if err != nil {
				return importexportkit.Definition{}, err
			}
			return projectImportExportDefinition(definition, typeID), nil
		},
		AllowsField: func(ctx context.Context, typeID string, field importexportkit.Field, write bool) (bool, error) {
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
		CanReadPeerType: func(ctx context.Context, kind importexportkit.WorkItemType) (bool, error) {
			return canReadImportPeerType(ctx, access, configmodel.ProjectWorkItemType{
				ID: kind.ID, Visibility: kind.Visibility, ReadGroupIDs: kind.ReadGroupIDs,
			})
		},
		CanReadFilterField: func(ctx context.Context, rel importexportkit.Relation) (bool, error) {
			return canReadRelationFilterField(ctx, access, configmodel.Relation(rel))
		},
		CrossSpacePeers: func(ctx context.Context, typeID string) (map[string]importexportkit.CrossSpacePeer, error) {
			return importExportCrossSpacePeers(ctx, access, typeID)
		},
		VisibleRecord: func(ctx context.Context, recordID string) (importexportkit.Record, error) {
			if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
				return importexportkit.Record{}, err
			}
			record, err := findRecord(ctx, tx, actor.TenantID(), projectID, recordID)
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
			normalized, err := s.normalizeCreateRecordInput(actor, projectID, fromImportExportCreateInput(input))
			if err != nil {
				return importexportkit.Record{}, err
			}
			// Published definitions are immutable. Group membership and role
			// defaults can change while a read-committed preview scans rows.
			rowAccess := recordAccessFromContext(tx, importWorkItemScope(access))
			rowAccess.projectDefinitions = access.projectDefinitions
			creation, err := s.prepareRecordCreation(ctx, tx, rowAccess, actor, projectID, revision, normalized, recordCreationOptions{}, false)
			if err == nil && input.MediaUploadID != "" {
				policies, policyErr := rowAccess.fieldPolicies(ctx, input.TypeID)
				if policyErr != nil {
					return importexportkit.Record{}, policyErr
				}
				policy, exists := policies["sys_media_versions"]
				if !exists {
					return importexportkit.Record{}, fieldWriteForbidden()
				}
				allowed, policyErr := rowAccess.allowsRecordFieldWrite(ctx, creation.Record, policy, false)
				if policyErr != nil {
					return importexportkit.Record{}, policyErr
				}
				if !allowed {
					return importexportkit.Record{}, fieldWriteForbidden()
				}
			}
			return importexportkit.Record{ID: creation.Record.ID, TypeID: creation.Record.TypeID, Values: creation.Record.Values}, err
		},
		CheckProspectiveAudience: func(ctx context.Context, record importexportkit.Record) error {
			return checkProspectiveImportRecordAudience(ctx, access, record)
		},
	}
}

func loadImportExportMemberDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]importexportkit.Member, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id, COALESCE(l.login, '')
		FROM project_members pm
		JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (pm.tenant_id, pm.member_id)
		LEFT JOIN managed_logins l ON (l.tenant_id, l.user_id) = (tm.tenant_id, tm.user_id)
		WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND tm.disabled_at IS NULL`, tenantID, projectID)
	return scanRows(rows, err, func(row scanner) (importexportkit.Member, error) {
		var member importexportkit.Member
		err := row.Scan(&member.ID, &member.Login)
		return member, err
	})
}

func importExportCrossSpacePeers(ctx context.Context, access recordAccess, typeID string) (map[string]importexportkit.CrossSpacePeer, error) {
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
	bindings := crossspacekit.FieldRelationIDs(snapshot.Bindings, typeID)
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
	relation, err := loadCrossSpaceRelation(ctx, tx, tenantID, relationID)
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
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return importexportkit.CrossSpaceEndpoint{}, err
	}
	return importexportkit.CrossSpaceEndpoint{
		SpaceID: record.SpaceID, ProjectID: record.ProjectID, TypeID: record.TypeID,
		FlowKey: record.flowKey, Disabled: record.typeDisabled,
	}, nil
}

func projectImportExportRecord(record linkRecord) importexportkit.Record {
	return importexportkit.Record{ID: record.ID, TypeID: record.TypeID, Values: record.Values}
}

func fromImportExportCreateInput(input importexportkit.CreateRecordInput) CreateWorkItemInput {
	result := CreateWorkItemInput{
		TypeID: input.TypeID, Title: input.Title, Values: input.Values, OwnerID: input.OwnerID,
		AssigneeIDs: input.AssigneeIDs, Schedule: (*Schedule)(input.Schedule),
	}
	if input.MediaUploadID != "" {
		result.FirstVersion = &workitemkit.VersionInput{UploadID: input.MediaUploadID, Description: input.VersionDescription}
	}
	if input.InitialLinks != nil {
		result.InitialLinks = make([]CreateRecordInitialLink, len(input.InitialLinks))
		for i, link := range input.InitialLinks {
			result.InitialLinks[i] = CreateRecordInitialLink{RelationID: link.RelationID, Direction: link.Direction, RecordID: link.RecordID}
		}
	}
	if input.CrossSpaceFieldValues != nil {
		result.CrossSpaceFieldValues = make(map[string][]workitemkit.CrossSpaceFieldValue, len(input.CrossSpaceFieldValues))
		for fieldID, values := range input.CrossSpaceFieldValues {
			projected := make([]workitemkit.CrossSpaceFieldValue, len(values))
			for i, value := range values {
				projected[i] = workitemkit.CrossSpaceFieldValue(value)
			}
			result.CrossSpaceFieldValues[fieldID] = projected
		}
	}
	return result
}

func projectImportExportDefinition(definition configmodel.ProjectDefinition, typeID string) importexportkit.Definition {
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

func projectImportExportType(definition configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) importexportkit.WorkItemType {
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

func checkProspectiveImportRecordAudience(ctx context.Context, access recordAccess, record importexportkit.Record) error {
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
func ImportExportProjectWriteRevisionTx(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (int64, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return 0, err
	}
	return projectRevisionForScope(ctx, tx, scoped, projectID, applicationScopeWorkItemsWrite, true)
}

// ImportExportSharedProjectWriteRevisionTx rechecks scope under the anchor's shared lock.
func ImportExportSharedProjectWriteRevisionTx(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (int64, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return 0, err
	}
	return lockSharedRecordCreationProjectRevision(ctx, tx, scoped, projectID)
}

// ImportExportAllowsSharedCreationTx reports whether a row can create only its own work item.
func ImportExportAllowsSharedCreationTx(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, revision int64, typeID string) (bool, error) {
	return canShareRecordCreationProjectTx(ctx, tx, actor.TenantID(), projectID, revision, typeID, false)
}

// LockImportExportTenantDirectoryTx fences member and project permissions for a batch.
func LockImportExportTenantDirectoryTx(ctx context.Context, tx *sql.Tx, tenantID string) error {
	return lockTenantDirectory(ctx, tx, tenantID, false)
}

// ImportExportApplicationScopesTx snapshots the authenticated installation's live scopes.
func ImportExportApplicationScopesTx(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor) ([]string, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return nil, err
	}
	return liveApplicationScopesForActor(ctx, tx, scoped)
}

// ImportExportWriteAccessTx binds record creation to the current row savepoint's
// transaction, the authorized scope, and the project rows locked by the batch.
func (s *Service) ImportExportWriteAccessTx(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (importexportkit.WriteProjectAccess, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return importexportkit.WriteProjectAccess{}, err
	}
	access, err := loadRecordWriteAccess(ctx, tx, scoped, projectID)
	if err != nil {
		return importexportkit.WriteProjectAccess{}, err
	}
	access.projectDefinitions = make(recordProjectDefinitions)
	pipeline := s.Pipeline()
	return importexportkit.WriteProjectAccess{
		ProjectAccess: s.bindImportExportProjectAccess(access),
		CreateRecord: func(ctx context.Context, revision int64, importID string, input importexportkit.CreateRecordInput, datePlan importexportkit.DateRulePlan, lockedProjects map[string]bool) (string, error) {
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
			record, _, err := pipeline.CreateRecordWithPipelineTx(ctx, tx, workitemkit.CreateRecordTxRequest{
				Access: accessCtx, ConfigRevision: revision, Input: normalized, ImportID: importID,
			}, datePlan, dateProjectsLocked)
			return record.ID, err
		},
	}, nil
}

// LockImportExportCreationProjectsTx locks both writable targets and readable
// date-rule sources in project-ID order. The worker reauthorizes the anchor.
func LockImportExportCreationProjectsTx(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, targets map[string]bool, dateRuleProjects []string, sharedProjectLock bool) (map[string]bool, error) {
	scoped, err := importExportActor(actor)
	if err != nil {
		return nil, err
	}
	return lockRecordCreationProjects(ctx, tx, scoped, projectID, targets, dateRuleProjects, true, sharedProjectLock)
}
