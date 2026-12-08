package store

import (
	"context"
	"database/sql"
	"slices"

	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/workitemkit"
)

// ImportExportExecutionCollaborators joins the import worker's transaction
// with the project, record, installation and event operations they own.
func (s *Store) ImportExportExecutionCollaborators() importexportkit.ExecutionCollaborators {
	return importexportkit.ExecutionCollaborators{
		BindNotificationWriter: s.withNotificationWriter,
		LockTenantDirectory: func(ctx context.Context, tx *sql.Tx, tenantID string) error {
			return lockTenantDirectory(ctx, tx, tenantID, false)
		},
		ProjectWriteRevision:               importExportProjectWriteRevision,
		LoadWriteAccess:                    s.loadImportExportWriteAccess,
		HasDateRuleDefaults:                importExportHasDateRuleDefaults,
		PrepareDateRulePlanner:             prepareImportExportDateRulePlanner,
		LockDateRuleMember:                 lockImportExportDateRuleMember,
		LockCreationProjects:               lockImportExportCreationProjects,
		SnapshotApplicationAuthorization:   snapshotImportExportApplicationAuthorization,
		BindApplicationDiscovery:           bindImportExportApplicationDiscovery,
		LockApplicationInstallation:        lockImportExportApplicationInstallation,
		RequireApplicationExecutionSession: requireImportExportExecutionSession,
		LockBatchErrorProjectScope:         lockImportExportBatchErrorProjectScope,
		AppendCompleted:                    appendImportExportCompleted,
	}
}

func importExportProjectWriteRevision(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (int64, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return 0, err
	}
	return projectRevisionForScope(ctx, tx, principal, projectID, ApplicationScopeWorkItemsWrite, true)
}

func (s *Store) loadImportExportWriteAccess(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (importexportkit.WriteProjectAccess, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return importexportkit.WriteProjectAccess{}, err
	}
	access, err := loadRecordWriteAccess(ctx, tx, principal, projectID)
	if err != nil {
		return importexportkit.WriteProjectAccess{}, err
	}
	return importexportkit.WriteProjectAccess{
		ProjectAccess: bindImportExportProjectAccess(access, nil),
		CreateRecord: func(ctx context.Context, revision int64, importID string, input importexportkit.CreateRecordInput, datePlan importexportkit.DateRulePlan, lockedProjects map[string]bool) (string, error) {
			pipeline, err := recordPipelineFrom(ctx)
			if err != nil {
				return "", err
			}
			accessCtx, err := workItemAccessFromRecordAccess(access)
			if err != nil {
				return "", err
			}
			command := workItemCreateInputFrom(fromImportExportCreateInput(input))
			normalized, err := pipeline.NormalizeCreateInput(accessCtx.Actor, projectID, command)
			if err != nil {
				return "", err
			}
			// Recheck the projects from the normalized row because mappings or
			// links may have changed after the read-only discovery snapshot.
			for _, values := range normalized.CrossSpaceFieldValues {
				for _, value := range values {
					if !lockedProjects[value.ProjectID] {
						return "", crossSpaceLinkUnavailable()
					}
				}
			}
			plan, _ := datePlan.(createRecordDateRulePlan)
			dateProjectsLocked := !slices.ContainsFunc(plan.projects, func(id string) bool {
				_, locked := lockedProjects[id]
				return !locked
			})
			record, _, err := pipeline.CreateRecordWithPipelineTx(ctx, tx, workitemkit.CreateRecordTxRequest{
				Access:         accessCtx,
				ConfigRevision: revision,
				Input:          normalized,
				ImportID:       importID,
			}, plan, dateProjectsLocked)
			return record.ID, err
		},
	}, nil
}

func (plan createRecordDateRulePlan) ProjectIDs() []string {
	return plan.projects
}

func importExportHasDateRuleDefaults(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (bool, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return false, err
	}
	return hasCreateRecordDateRuleDefaults(ctx, tx, principal, projectID, "")
}

func prepareImportExportDateRulePlanner(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, revision int64, typeID string) (importexportkit.DateRulePlanner, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return nil, err
	}
	defaults, err := loadProjectCrossProjectDateRuleBindings(ctx, tx, actor.TenantID(), projectID)
	if err != nil {
		return nil, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return nil, err
	}
	kind, err := configuredProjectType(definition, typeID)
	if err != nil {
		return nil, err
	}
	plans := make(map[string]createRecordDateRulePlan)
	return func(ctx context.Context, row importexportkit.CreateRecordInput) importexportkit.DateRulePlan {
		input := fromImportExportCreateInput(row)
		values, err := recordDefaults(input.Values, definition, kind)
		if err != nil {
			return nil
		}
		selection, err := resolveProjectCreateBusinessLine(ctx, tx, actor.TenantID(), projectID, kind.BusinessLineForm, values, input.businessLineChoice(), false)
		if err != nil {
			return nil
		}
		workflowID := selectRecordCreationWorkflowForBusinessLine(kind, input.WorkflowID, values, selection.routingKey)
		if plan, ok := plans[workflowID]; ok {
			return plan
		}
		plan := planCreateRecordDateRuleSources(ctx, tx, principal, projectID, workflowID, definition.Workflows, defaults.Bindings)
		plans[workflowID] = plan
		return plan
	}, nil
}

func lockImportExportDateRuleMember(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor) error {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return err
	}
	return lockCreateRecordDateRuleMemberAccount(ctx, tx, principal)
}

func lockImportExportCreationProjects(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, targets map[string]bool, dateRuleProjects []string) (map[string]bool, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return nil, err
	}
	return lockRecordCreationProjects(ctx, tx, principal, projectID, targets, dateRuleProjects, true)
}

func lockImportExportBatchErrorProjectScope(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active(tenant_id, id) FROM projects
		WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, projectID).Scan(&active)
	return active, err
}

func appendImportExportCompleted(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string, completion importexportkit.Completion) error {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return err
	}
	data := recordImportCompletedEventData{
		ImportID: completion.ImportID, TypeID: completion.TypeID, Status: completion.Status,
		TotalRows: completion.TotalRows, CreatedRows: completion.CreatedRows,
		FailedRows: completion.FailedRows, SkippedRows: completion.SkippedRows,
	}
	return appendEvent(ctx, tx, principal, projectID, recordImportCompletedEvent,
		eventResource{Type: "record_import", ID: completion.ImportID}, data)
}
