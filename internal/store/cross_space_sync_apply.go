package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// The worker mints this authority after checking the job under the project and
// relation locks. It scopes the operation to one mapped patch, status edge, or node attempt.
type crossSpaceSyncAuthority struct {
	tx                           *sql.Tx
	projectID, recordID, jobID   string
	fieldIDs                     map[string]bool
	transitionFrom, transitionTo string
	transitionArchive            *crossSpaceTransitionArchive
	nodeID, nodeWorkflowID       string
	nodeAttempt                  int
	nodeActivations              map[string]int
	nodeStatusFrom, nodeStatusTo string
	assigneeRefill               *crossSpaceAssigneeRefill
	assignment                   *crossSpaceNodeSyncWriteAuthority
}

type crossSpaceTransitionArchive struct {
	revision   int64
	archivedAt time.Time
}

func (authority *crossSpaceSyncAuthority) permitsTransitionArchive(resource eventResource, data any, changes []RecordHistoryChange) bool {
	archive := authority.transitionArchive
	details, ok := data.(map[string]time.Time)
	return archive != nil && archive.revision > 0 && resource.Revision == archive.revision &&
		!archive.archivedAt.IsZero() && len(changes) == 0 && ok && len(details) == 1 && details["archivedAt"].Equal(archive.archivedAt)
}

type crossSpaceAssigneeRefill struct {
	nodeID, workflowID string
	revision           int64
	memberIDs          []string
}

func (authority *crossSpaceSyncAuthority) permitsAssigneeRefill(resource eventResource, data any, changes []RecordHistoryChange) bool {
	refill := authority.assigneeRefill
	if refill == nil || (len(authority.fieldIDs) == 0 && (authority.assignment == nil || authority.assignment.roleID == "")) ||
		authority.nodeID != "" || authority.transitionTo != "" ||
		resource.Revision != refill.revision || len(changes) != 0 {
		return false
	}
	details, ok := data.(map[string]any)
	if !ok || len(details) != 4 || details["nodeId"] != refill.nodeID || details["workflowId"] != refill.workflowID {
		return false
	}
	before, beforeOK := details["previousMemberIds"].([]string)
	members, membersOK := details["memberIds"].([]string)
	return beforeOK && len(before) == 0 && membersOK && len(members) > 0 && slices.Equal(members, refill.memberIDs)
}

func (authority *crossSpaceSyncAuthority) matchesWrite(access recordAccess, recordID string) bool {
	return authority != nil && authority.tx != nil && authority.tx == access.tx && access.actor.crossSpaceSync == authority &&
		authority.projectID == access.projectID && authority.recordID == recordID && authority.jobID != "" &&
		access.actor.MemberID == "" && !access.actor.IsApplication() && access.actor.automation == nil &&
		!access.admin && !access.projectEditor && access.writing
}

func (authority *crossSpaceSyncAuthority) requireUpdate(access recordAccess, recordID string, input recordUpdate) error {
	denied := &Error{Code: "cross_space_sync_update_forbidden", Message: "跨空间联动操作超出本次任务授权范围", Status: 403}
	if !authority.matchesWrite(access, recordID) || authority.assignment != nil || authority.nodeID != "" || authority.nodeAttempt != 0 ||
		input.batch || input.Title != nil || input.BusinessLineID != nil ||
		input.Schedule != nil || input.scheduleProvided || input.AssigneeIDs != nil || input.RoleAssignments != nil ||
		input.RoleAppearanceOverrides != nil || input.TransitionValues != nil {
		return denied
	}
	if authority.transitionFrom != "" || authority.transitionTo != "" {
		if authority.transitionFrom == "" || authority.transitionTo == "" || authority.transitionFrom == authority.transitionTo ||
			len(authority.fieldIDs) > 0 || input.Values != nil || input.Status == nil || *input.Status != authority.transitionTo {
			return denied
		}
		return nil
	}
	if input.Status != nil || len(input.Values) == 0 || len(input.Values) != len(authority.fieldIDs) {
		return denied
	}
	for id := range input.Values {
		if !authority.fieldIDs[id] {
			return denied
		}
	}
	return nil
}

type crossSpaceSyncRecord struct {
	link            crossSpaceLinkRecord
	projectRevision int64
	fields          map[string]Field
	workflow        SpaceWorkflow
}

func newCrossSpaceSyncAccess(tx *sql.Tx, actor Principal, projectID string, writing bool) recordAccess {
	return recordAccess{tx: tx, actor: actor, projectID: projectID, writing: writing,
		fieldAccess: make(map[string]map[string]recordFieldAccess), groupAccess: &recordGroupAccess{},
		formulaAccess: &recordFormulaAccess{}, roleDefaults: &recordRoleDefaultsSnapshot{}}
}

func loadCrossSpaceSyncRecord(ctx context.Context, access recordAccess, recordID string, endpoint CrossSpaceRelationEndpoint, fields bool) (crossSpaceSyncRecord, error) {
	var result crossSpaceSyncRecord
	if err := access.checkRecordVisibility(ctx, recordID, true); err != nil {
		return result, err
	}
	record, err := loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return result, err
	}
	if record.typeDisabled || record.flowKey == "" || !record.matches(endpoint) {
		return result, invisibleRecord()
	}
	err = access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision,0) FROM projects
		WHERE tenant_id=$1 AND id=$2 AND space_id=$3`, access.actor.TenantID, access.projectID, endpoint.SpaceID).
		Scan(&result.projectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, invisibleRecord()
	}
	if err != nil {
		return result, err
	}
	release, err := loadAdoptedSpaceRelease(ctx, access.tx, access.actor.TenantID, access.projectID, result.projectRevision)
	if err != nil {
		return result, err
	}
	if !crossSpaceDefinitionMatchesEndpoint(release, endpoint) {
		return result, invisibleRecord()
	}
	kind, err := configuredSpaceType(release.Configuration, record.TypeID)
	if err != nil || kind.Disabled || !slices.Contains(kind.WorkflowIDs, record.flowKey) {
		return result, invisibleRecord()
	}
	result.link = record
	if !fields {
		index := slices.IndexFunc(release.Configuration.Workflows, func(workflow SpaceWorkflow) bool { return workflow.ID == record.flowKey })
		if index < 0 {
			return result, invisibleRecord()
		}
		result.workflow = release.Configuration.Workflows[index]
		return result, nil
	}
	policies, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return result, err
	}
	result.fields = spaceTypeFields(release.Configuration, kind)
	for id, field := range result.fields {
		policy, exists := policies[id]
		if !exists || field.hasReadRestrictions() || field.hasWriteRestrictions() ||
			len(policy.read.roles)+len(policy.read.groups)+len(policy.write.roles)+len(policy.write.groups) != 0 {
			delete(result.fields, id)
		}
	}
	return result, nil
}

// Callers hold both project rows, the endpoint spaces, the job, and a shared
// relation lock. The worker rolls back any guarded failure before saving a receipt.
func applyCrossSpaceSyncJob(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (status, code string, err error) {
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
	sourceCatalog, err := loadCrossSpaceSyncCatalog(ctx, tx, job.TenantID, sourceDefinition)
	if err != nil {
		return "", "", err
	}
	targetCatalog, err := loadCrossSpaceSyncCatalog(ctx, tx, job.TenantID, targetDefinition)
	if err != nil {
		return "", "", err
	}
	if !crossSpaceSyncGrantCurrent(grant, sourceCatalog) || !crossSpaceSyncMappingsValid(rule.Mappings, grant.Fields, targetCatalog.fields) {
		return crossSpaceSyncSkipped, "definition_unavailable", nil
	}
	actor := Principal{TenantID: job.TenantID}
	sourceAccess := newCrossSpaceSyncAccess(tx, actor, job.SourceProjectID, false)
	source, err := loadCrossSpaceSyncRecord(ctx, sourceAccess, job.SourceRecordID, sourceDefinition, true)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	targetAccess := newCrossSpaceSyncAccess(tx, actor, job.TargetProjectID, true)
	target, err := loadCrossSpaceSyncRecord(ctx, targetAccess, job.TargetRecordID, targetDefinition, true)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(grant.WorkflowIDs, source.link.flowKey) || !slices.ContainsFunc(targetCatalog.workflows, func(workflow CrossSpaceSyncWorkflow) bool {
		return workflow.ID == target.link.flowKey
	}) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	action, err := targetAccess.loadRecordActionAccess(ctx, target.link.ID)
	if err != nil {
		return "", "", err
	}
	allowed, err := action.allows(ctx, targetAccess, Record{ID: target.link.ID}, action.policy.Update, false)
	if err != nil {
		return "", "", err
	}
	if !allowed {
		return crossSpaceSyncSkipped, "target_action_denied", nil
	}
	if sourceCatalog.revision != job.SourceDefinitionRevision || targetCatalog.revision != job.TargetDefinitionRevision ||
		source.projectRevision != job.SourceProjectRevision || target.projectRevision != job.TargetProjectRevision {
		return crossSpaceSyncSkipped, "definition_changed", nil
	}
	return updateCrossSpaceSyncFields(ctx, tx, job, grant, rule, source, target, targetAccess)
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

func updateCrossSpaceSyncFields(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, grant CrossSpaceSyncGrant, rule CrossSpaceSyncRule,
	source, target crossSpaceSyncRecord, targetAccess recordAccess) (status, code string, err error) {
	sourceAgreed := indexBy(grant.Fields, func(field CrossSpaceSyncField) string { return field.ID })
	var mappings []CrossSpaceSyncFieldMapping
	var fieldIDs []string
	blocked := ""
	for _, mapping := range rule.Mappings {
		if !slices.Contains(job.FieldIDs, mapping.SourceFieldID) {
			continue
		}
		from, to := source.fields[mapping.SourceFieldID], target.fields[mapping.TargetFieldID]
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
	job.FieldIDs, err = currentCrossSpaceSyncSourceFields(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if len(job.FieldIDs) == 0 {
		return crossSpaceSyncSkipped, "source_fields_superseded", nil
	}
	if len(job.FieldIDs) < len(fieldIDs) {
		blocked = "source_fields_superseded"
	}
	values, err := readCrossSpaceSyncSource(ctx, tx, job, job.FieldIDs)
	if err != nil {
		return "", "", err
	}
	patch := make(map[string]json.RawMessage, len(mappings))
	for _, mapping := range mappings {
		if !slices.Contains(job.FieldIDs, mapping.SourceFieldID) {
			continue
		}
		value, rejected := mapCrossSpaceSyncValue(source.fields[mapping.SourceFieldID], target.fields[mapping.TargetFieldID],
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
	patch, edited, err := protectCrossSpaceSyncTarget(ctx, tx, job, patch)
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
	allowed := make(map[string]bool, len(patch))
	for id := range patch {
		allowed[id] = true
	}
	targetAccess.actor.crossSpaceSync = &crossSpaceSyncAuthority{tx: tx, projectID: job.TargetProjectID,
		recordID: job.TargetRecordID, jobID: job.ID, fieldIDs: allowed}
	update, err := normalizeRecordUpdate(targetAccess.actor, UpdateRecordInput{Revision: target.link.Revision,
		ExpectedConfigRevision: &target.projectRevision, Values: patch})
	if err != nil {
		return "", "", err
	}
	if _, err := updateRecordInTransaction(ctx, targetAccess, target.projectRevision, target.link.ID, update, false); err != nil {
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

func readCrossSpaceSyncSource(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, fieldIDs []string) (map[string]json.RawMessage, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT jsonb_object_agg(value.key,value.value)
		FROM jsonb_each(r.attributes) value WHERE value.key=ANY($4::text[])), '{}'::jsonb)
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, job.TenantID, job.SourceProjectID,
		job.SourceRecordID, fieldIDs).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var values map[string]json.RawMessage
	err = json.Unmarshal(raw, &values)
	return values, err
}

func mapCrossSpaceSyncValue(source, target Field, value json.RawMessage, options map[string]string) (json.RawMessage, string) {
	if source.Kind != target.Kind || !crossSpaceSyncFieldKind(source.Kind) {
		return nil, "field_unavailable"
	}
	if value == nil {
		// The worker proves these source IDs against a committed field change and
		// its latest value. An absent attribute here represents an explicit clear.
		value = json.RawMessage("null")
	}
	if err := validateRecordFieldValue(source, value); err != nil {
		return nil, "source_value_unavailable"
	}
	if !recordValueCleared(value) && (source.Kind == "select" || source.Kind == "multi_select") {
		ids := choiceFieldOptions(source, value)
		mapped := make([]string, 0, len(ids))
		for _, id := range ids {
			option, exists := options[id]
			if !exists {
				return nil, "option_not_mapped"
			}
			if !slices.Contains(mapped, option) {
				mapped = append(mapped, option)
			}
		}
		if source.Kind == "select" {
			value, _ = json.Marshal(mapped[0])
		} else {
			value, _ = json.Marshal(mapped)
		}
	}
	if err := validateRecordFieldValue(target, value); err != nil {
		return nil, "target_value_unavailable"
	}
	return value, ""
}

func protectCrossSpaceSyncTarget(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, patch map[string]json.RawMessage) (map[string]json.RawMessage, bool, error) {
	payload, err := json.Marshal(patch)
	if err != nil {
		return nil, false, err
	}
	var raw []byte
	var edited bool
	err = tx.QueryRowContext(ctx, `WITH newer_edits AS (
		SELECT DISTINCT changes.item->>'fieldId' AS id FROM audit_events a
		CROSS JOIN LATERAL jsonb_array_elements(a.private_changes) changes(item)
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3::uuid::text) AND a.resource_type='work_item'
		AND a.event_type='work_item.updated' AND a.resource_revision>$4
		AND a.private_changes IS NOT NULL
		AND changes.item->>'field'='value' AND $5::jsonb ? (changes.item->>'fieldId')
	) SELECT COALESCE(jsonb_object_agg(proposed.key,proposed.value) FILTER (WHERE newer_edits.id IS NULL),'{}'::jsonb),
		count(newer_edits.id)>0 FROM records r CROSS JOIN jsonb_each($5::jsonb) proposed
		LEFT JOIN newer_edits ON newer_edits.id=proposed.key
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND COALESCE(r.attributes->proposed.key,'null'::jsonb) IS DISTINCT FROM proposed.value`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, job.TargetRevision, string(payload)).Scan(&raw, &edited)
	if err != nil {
		return nil, false, err
	}
	var guarded map[string]json.RawMessage
	err = json.Unmarshal(raw, &guarded)
	return guarded, edited, err
}

func crossSpaceSyncDomainStatus(err error) int {
	var domain *Error
	if errors.As(err, &domain) {
		return domain.Status
	}
	return 0
}
