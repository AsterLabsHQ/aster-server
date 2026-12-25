package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func (s *Service) applyCrossSpaceSyncJob(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (status, code string, err error) {
	relation, err := loadCrossSpaceRelation(ctx, tx, job.TenantID, job.RelationID, false)
	if crossSpaceSyncDomainStatus(err) == 404 || (err == nil && relation.State != crossSpaceRelationActive) {
		return crossSpaceSyncSkipped, "relation_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	states, err := loadCrossSpaceSyncDirections(ctx, tx, job.TenantID, job.RelationID)
	if err != nil {
		return "", "", err
	}
	state := states[job.Direction]
	grant, rule := state.Grant, state.Rule
	if !grant.Enabled || !rule.Enabled || grant.Revision != job.GrantRevision ||
		rule.Revision != job.RuleRevision || rule.GrantRevision != grant.Revision || len(rule.Mappings) == 0 {
		return crossSpaceSyncSkipped, "authorization_changed", nil
	}
	linked, err := crossSpaceSyncEdgeExists(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if !linked {
		return crossSpaceSyncSkipped, "link_unavailable", nil
	}
	sourceDefinition, targetDefinition := crossSpaceSyncEndpoints(relation, job.Direction)
	sourceCatalog, err := s.collaborators.Sync.LoadSyncCatalog(ctx, tx, job.TenantID, sourceDefinition)
	if err != nil {
		return "", "", err
	}
	targetCatalog, err := s.collaborators.Sync.LoadSyncCatalog(ctx, tx, job.TenantID, targetDefinition)
	if err != nil {
		return "", "", err
	}
	if !crossspacemodel.CrossSpaceSyncGrantCurrent(grant, sourceCatalog) || !crossspacemodel.CrossSpaceSyncMappingsValid(rule.Mappings, grant.Fields, targetCatalog.Fields) {
		return crossSpaceSyncSkipped, "definition_unavailable", nil
	}
	source, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, sourceDefinition, true, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	target, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, job.TenantID, job.TargetProjectID, job.TargetRecordID, targetDefinition, true, true)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(grant.WorkflowIDs, source.WorkflowID) || !slices.ContainsFunc(targetCatalog.Workflows, func(workflow CrossSpaceSyncWorkflow) bool {
		return workflow.ID == target.WorkflowID
	}) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	checkAction, err := s.collaborators.Worker.TargetActionCheck(ctx, tx, job, false)
	if err != nil {
		return "", "", err
	}
	allowed, err := checkAction(ctx)
	if err != nil {
		return "", "", err
	}
	if !allowed {
		return crossSpaceSyncSkipped, "target_action_denied", nil
	}
	if sourceCatalog.Revision != job.SourceDefinitionRevision || targetCatalog.Revision != job.TargetDefinitionRevision {
		return crossSpaceSyncSkipped, "definition_changed", nil
	}
	return s.updateCrossSpaceSyncFields(ctx, tx, job, grant, rule, source, target)
}

func crossSpaceSyncEdgeExists(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (bool, error) {
	sourceProject, sourceRecord, targetProject, targetRecord := job.SourceProjectID, job.SourceRecordID, job.TargetProjectID, job.TargetRecordID
	if job.Direction == CrossSpaceSyncTargetToSource {
		sourceProject, sourceRecord, targetProject, targetRecord = targetProject, targetRecord, sourceProject, sourceRecord
	}
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM cross_space_record_links
		WHERE (tenant_id,id,relation_id,source_project_id,source_record_id,target_project_id,target_record_id)=($1,$2,$3,$4,$5,$6,$7))`,
		job.TenantID, job.EdgeID, job.RelationID, sourceProject, sourceRecord, targetProject, targetRecord).Scan(&found)
	return found, err
}

func (s *Service) updateCrossSpaceSyncFields(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, grant CrossSpaceSyncGrant, rule CrossSpaceSyncRule,
	source, target crossspacemodel.SyncRecord) (status, code string, err error) {
	sourceAgreed := indexDirectionRows(grant.Fields, func(field CrossSpaceSyncField) string { return field.ID })
	var mappings []CrossSpaceSyncFieldMapping
	var fieldIDs []string
	blocked := ""
	for _, mapping := range rule.Mappings {
		if !slices.Contains(job.FieldIDs, mapping.SourceFieldID) {
			continue
		}
		from, to := source.Fields[mapping.SourceFieldID], target.Fields[mapping.TargetFieldID]
		if from.Kind == "" || from.Kind != sourceAgreed[mapping.SourceFieldID].Kind || to.Kind != from.Kind {
			blocked = "field_unavailable"
			continue
		}
		mappings = append(mappings, mapping)
		fieldIDs = append(fieldIDs, mapping.SourceFieldID)
	}
	if len(mappings) == 0 {
		if blocked == "" {
			blocked = "no_mapped_fields"
		}
		return crossSpaceSyncSkipped, blocked, nil
	}
	job.FieldIDs = fieldIDs
	job.FieldIDs, err = s.collaborators.Worker.CurrentSourceFields(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if len(job.FieldIDs) == 0 {
		return crossSpaceSyncSkipped, "source_fields_superseded", nil
	}
	if len(job.FieldIDs) < len(fieldIDs) {
		blocked = "source_fields_superseded"
	}
	values, err := s.collaborators.Worker.ReadSourceFieldValues(ctx, tx, job, job.FieldIDs)
	if err != nil {
		return "", "", err
	}
	patch := make(map[string]json.RawMessage, len(mappings))
	for _, mapping := range mappings {
		if !slices.Contains(job.FieldIDs, mapping.SourceFieldID) {
			continue
		}
		value, rejected := crossspacemodel.MapCrossSpaceSyncValue(source.Fields[mapping.SourceFieldID], target.Fields[mapping.TargetFieldID],
			values[mapping.SourceFieldID], mapping.Options)
		if rejected != "" {
			blocked = rejected
			continue
		}
		patch[mapping.TargetFieldID] = value
	}
	if len(patch) == 0 {
		return crossSpaceSyncSkipped, blocked, nil
	}
	patch, edited, err := s.collaborators.Worker.GuardTargetFieldValues(ctx, tx, job, patch)
	if err != nil {
		return "", "", err
	}
	if len(patch) == 0 {
		switch {
		case edited:
			return crossSpaceSyncSkipped, "target_field_changed", nil
		case blocked != "":
			return crossSpaceSyncSkipped, blocked, nil
		default:
			return crossSpaceSyncSkipped, "unchanged", nil
		}
	}
	write, err := s.collaborators.Worker.PrepareFieldWrite(ctx, tx, job, source, target, mappings, patch)
	if err != nil {
		return "", "", err
	}
	if err := write(ctx); err != nil {
		if errs.HasCode(err, "record_terminated") {
			return crossSpaceSyncSkipped, "record_terminated", nil
		}
		if errs.HasCode(err, "record_frozen") {
			return crossSpaceSyncSkipped, "record_frozen", nil
		}
		switch status := crossSpaceSyncDomainStatus(err); {
		case status == 403:
			return crossSpaceSyncSkipped, "target_action_denied", nil
		case status == 404:
			return crossSpaceSyncSkipped, "endpoint_unavailable", nil
		case status >= 400 && status < 500:
			return crossSpaceSyncFailed, "target_update_rejected", nil
		default:
			return "", "", err
		}
	}
	if edited || blocked != "" {
		return crossSpaceSyncSucceeded, "partially_applied", nil
	}
	return crossSpaceSyncSucceeded, "applied", nil
}

func crossSpaceSyncDomainStatus(err error) int {
	return crossspacemodel.SyncDomainStatus(err)
}
