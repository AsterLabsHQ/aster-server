package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	deliverableAutomaticNodeActorID     = workitemmodel.DeliverableAutomaticNodeActorID
	crossProjectNodeStartActorID        = workitemtx.CrossProjectNodeStartActorID
	nodeReviewOpinionHistoryField       = workitemmodel.NodeReviewOpinionHistoryField
	nodeConfirmationOverrideReasonField = workitemmodel.NodeConfirmationOverrideReasonField
	businessLineNodeSuperAdmin          = "super_admin"
	automaticNodeCompletion             = "automatic"
	recordRecoverAction                 = "recover"
)

type recordReviewIssueEventData = workitemmodel.RecordReviewIssueEventData

// RecordHistory returns one cursor-paginated page of audit history entries
// visible to actor for one work item, with privacy and field-level redaction.
func (s *Service) RecordHistory(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.RecordPageQuery) (workitembiz.RecordHistoryPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return workitembiz.RecordHistoryPage{}, err
	}
	scopeHash := sha256.Sum256([]byte(actor.TenantID() + "\x00" + projectID + "\x00" + recordID))
	scope := base64.RawURLEncoding.EncodeToString(scopeHash[:])
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return workitembiz.RecordHistoryPage{}, err
	}
	var page workitembiz.RecordHistoryPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_history.read")
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		position.Scope = scope
		items, nextPosition, err := readRecordHistoryTx(ctx, access, recordID, limit, position)
		if err != nil {
			return err
		}
		page = workitembiz.RecordHistoryPage{Items: items}
		if nextPosition != nil {
			cursor, err := json.Marshal(nextPosition)
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
		}
		return nil
	})
	return page, err
}

const (
	recordHistorySourceIDSQL = `CASE WHEN (audit_events.details->>'sourceId') COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
		THEN (audit_events.details->>'sourceId')::uuid END`
	recordHistoryTargetIDSQL = `CASE WHEN (audit_events.details->>'targetId') COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
		THEN (audit_events.details->>'targetId')::uuid END`

	recordHistoryLinkCheckHead = `SELECT audit_events.id FROM audit_events
	WHERE audit_events.tenant_id = $1 AND audit_events.project_id = $2 AND audit_events.id = ANY($5::text[])
	  AND EXISTS (
		SELECT 1 FROM records source
		JOIN records target ON (target.tenant_id, target.project_id) = (source.tenant_id, source.project_id)
		WHERE (source.tenant_id, source.project_id) = (audit_events.tenant_id, audit_events.project_id)
		  AND source.id = ` + recordHistorySourceIDSQL + `
		  AND target.id = ` + recordHistoryTargetIDSQL + `
		  AND `

	recordHistoryLinkCheckMid = `
		  AND ($4::boolean OR EXISTS (
			SELECT 1 FROM relation_defs definition
			WHERE (definition.tenant_id, definition.project_id, definition.id) =
				(source.tenant_id, source.project_id, audit_events.details->>'relationId')
			  AND definition.source_type_id = source.type_id AND definition.target_type_id = target.type_id
			  AND (definition.target_field_id IS NULL OR false::boolean OR EXISTS (
				SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(target.tenant_id, target.project_id, target.type_id, definition.target_field_id)
				  AND `

	recordHistoryLinkCheckTail = `))
		  ))
	  )`
)

func recordWorkflowMigrationOrigin(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, *recordFlowSnapshot, error) {
	var revision int64
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT r.flow_config_revision, flow.snapshot
		FROM records r JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, recordID).Scan(&revision, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return 0, nil, err
	}
	var flow recordFlowSnapshot
	if err := json.Unmarshal(snapshot, &flow); err != nil {
		return 0, nil, err
	}
	return revision, &flow, nil
}

func recordHistoryPinnedHiddenFields(ctx context.Context, access recordAccess, record workitembiz.Record, items []workitembiz.RecordHistoryEntry) (map[int64]map[string]bool, error) {
	var revisions []int64
	for _, entry := range items {
		if (entry.Type == "work_item.status_changed" || entry.Type == "work_item.node_completed") && len(entry.Changes) != 0 {
			revisions = append(revisions, entry.Revision())
		}
	}
	if len(revisions) == 0 {
		return nil, nil
	}
	_, current, err := recordWorkflowMigrationOrigin(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
	if err != nil {
		return nil, err
	}
	currentHidden, err := recordHistoryFlowHiddenFields(ctx, access, record, current)
	if err != nil {
		return nil, err
	}
	hidden := make(map[int64]map[string]bool, len(revisions))
	for _, revision := range revisions {
		hidden[revision] = currentHidden
	}
	type historyEpoch struct {
		Revisions []int64
		Flow      recordFlowSnapshot
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT to_jsonb(array_agg(DISTINCT revision.id)), flow.snapshot
		FROM unnest($4::bigint[]) revision(id)
		JOIN LATERAL (
			SELECT m.source_config_revision, m.source_workflow_id, m.type_id
			FROM record_workflow_migrations m
			WHERE (m.tenant_id, m.project_id, m.record_id) = ($1, $2, $3)
			  AND m.record_revision > revision.id
			ORDER BY m.record_revision LIMIT 1
		) origin ON true
		JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = ($1, $2, origin.source_config_revision, origin.type_id, origin.source_workflow_id)
		GROUP BY flow.config_revision, flow.type_id, flow.flow_key, flow.snapshot`,
		access.actor.TenantID(), access.projectID, record.ID, revisions)
	epochs, err := scanRows(rows, err, func(row scanner) (historyEpoch, error) {
		var epoch historyEpoch
		var encodedRevisions, encodedFlow []byte
		if err := row.Scan(&encodedRevisions, &encodedFlow); err != nil {
			return historyEpoch{}, err
		}
		if err := json.Unmarshal(encodedRevisions, &epoch.Revisions); err != nil {
			return historyEpoch{}, err
		}
		return epoch, json.Unmarshal(encodedFlow, &epoch.Flow)
	})
	if err != nil {
		return nil, err
	}
	for _, epoch := range epochs {
		fields, err := recordHistoryFlowHiddenFields(ctx, access, record, &epoch.Flow)
		if err != nil {
			return nil, err
		}
		for id := range currentHidden {
			fields[id] = true
		}
		for _, revision := range epoch.Revisions {
			hidden[revision] = fields
		}
	}
	return hidden, nil
}

func recordHistoryFlowHiddenFields(ctx context.Context, access recordAccess, record workitembiz.Record, flow *recordFlowSnapshot) (map[string]bool, error) {
	hidden := map[string]bool{}
	if flow == nil {
		return hidden, nil
	}
	for _, form := range flow.Forms {
		for _, field := range form.Fields {
			allowed, err := access.allowsRecordField(ctx, record, fieldDefinitionAccess(field).read, false)
			if err != nil {
				return nil, err
			}
			if !allowed {
				hidden[field.ID] = true
			}
		}
	}
	return hidden, nil
}

// Batch-check which mentioned comments remain readable so deleted comments do
// not disclose mention recipients through history.
func recordHistoryReadableComments(ctx context.Context, access recordAccess, recordID string, items []workitembiz.RecordHistoryEntry) (map[string]bool, error) {
	if access.actor.IsApplication() {
		return nil, nil
	}
	var commentIDs []string
	seen := map[string]bool{}
	for _, entry := range items {
		if entry.Type != eventmodel.RecordCommentMentionedEvent || len(entry.Data) == 0 {
			continue
		}
		var details struct {
			CommentID string `json:"commentId"`
		}
		if json.Unmarshal(entry.Data, &details) != nil || !workitembiz.ValidRecordCommentID(details.CommentID) || seen[details.CommentID] {
			continue
		}
		seen[details.CommentID] = true
		commentIDs = append(commentIDs, details.CommentID)
	}
	if len(commentIDs) == 0 {
		return nil, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT id::text FROM record_comments
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND id=ANY($4::uuid[]) AND deleted_at IS NULL`,
		access.actor.TenantID(), access.projectID, recordID, commentIDs)
	ids, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(ids))
	for _, id := range ids {
		readable[id] = true
	}
	return readable, nil
}

type recordHistoryTypeTransition struct {
	revision       int64
	previousTypeID string
	typeID         string
}

type recordHistoryTypeReadability struct {
	readable bool
	fields   map[string]bool
}

// Tracks past types of one work item so history entries are redacted using the
// type in effect at that revision rather than the current type.
type recordHistoryTypeScope struct {
	currentTypeID string
	transitions   []recordHistoryTypeTransition
	cache         map[string]recordHistoryTypeReadability
}

func loadRecordHistoryTypeScope(ctx context.Context, access recordAccess, record workitembiz.Record, currentReadable map[string]bool) (*recordHistoryTypeScope, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT COALESCE(resource_revision, 0), COALESCE(details->>'previousTypeId', ''), COALESCE(details->>'typeId', '')
		FROM audit_events
		WHERE (tenant_id, project_id, resource_type, resource_id) = ($1, $2, 'work_item', $3)
		  AND event_type = $4
		ORDER BY COALESCE(resource_revision, 0) ASC, occurred_at ASC, id ASC`,
		access.actor.TenantID(), access.projectID, record.ID, eventmodel.RecordTypeChangedEvent)
	transitions, err := scanRows(rows, err, func(row scanner) (recordHistoryTypeTransition, error) {
		var item recordHistoryTypeTransition
		err := row.Scan(&item.revision, &item.previousTypeID, &item.typeID)
		return item, err
	})
	if err != nil || len(transitions) == 0 {
		return nil, err
	}
	return &recordHistoryTypeScope{
		currentTypeID: record.TypeID,
		transitions:   transitions,
		cache: map[string]recordHistoryTypeReadability{
			record.TypeID: {readable: true, fields: currentReadable},
		},
	}, nil
}

func (scope *recordHistoryTypeScope) typeAt(revision int64) string {
	current := scope.currentTypeID
	for _, tr := range scope.transitions {
		if tr.previousTypeID != "" {
			current = tr.previousTypeID
			break
		}
	}
	for _, tr := range scope.transitions {
		if tr.revision < 1 || tr.typeID == "" {
			continue
		}
		if revision < tr.revision {
			break
		}
		current = tr.typeID
	}
	return current
}

func (scope *recordHistoryTypeScope) readability(ctx context.Context, access recordAccess, record workitembiz.Record, typeID string) (recordHistoryTypeReadability, error) {
	if typeID == "" {
		return recordHistoryTypeReadability{}, nil
	}
	if cached, ok := scope.cache[typeID]; ok {
		return cached, nil
	}
	var visibility string
	var rawGroups, rawRules []byte
	err := access.tx.QueryRowContext(ctx, `SELECT visibility, to_jsonb(read_group_ids), visibility_rules FROM entity_types
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID(), access.projectID, typeID).Scan(&visibility, &rawGroups, &rawRules)
	if errors.Is(err, sql.ErrNoRows) {
		result := recordHistoryTypeReadability{}
		scope.cache[typeID] = result
		return result, nil
	}
	if err != nil {
		return recordHistoryTypeReadability{}, err
	}
	var rules []json.RawMessage
	if err := json.Unmarshal(rawRules, &rules); err != nil {
		return recordHistoryTypeReadability{}, err
	}
	// Historical participant or rule-scoped audiences cannot be reconstructed
	// after field and link changes, so non-admins only see project-wide past types.
	if visibility != "project" || len(rules) > 0 {
		result := recordHistoryTypeReadability{readable: false, fields: map[string]bool{}}
		scope.cache[typeID] = result
		return result, nil
	}
	var groups []string
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return recordHistoryTypeReadability{}, err
	}
	canReadType, err := access.canReadTypeGroups(ctx, groups, false)
	if err != nil {
		return recordHistoryTypeReadability{}, err
	}
	if !canReadType {
		result := recordHistoryTypeReadability{readable: false, fields: map[string]bool{}}
		scope.cache[typeID] = result
		return result, nil
	}
	probe := record
	probe.TypeID = typeID
	fields, err := access.readableAllRecordFieldIDs(ctx, probe)
	if err != nil {
		return recordHistoryTypeReadability{}, err
	}
	result := recordHistoryTypeReadability{readable: true, fields: fields}
	scope.cache[typeID] = result
	return result, nil
}

func projectRecordHistoryEntry(ctx context.Context, access recordAccess, record workitembiz.Record, readable map[string]bool,
	historyTypes *recordHistoryTypeScope, pinnedHiddenFields map[string]bool, readableComments map[string]bool, entry *workitembiz.RecordHistoryEntry,
) error {
	memberID := access.memberID()
	redactPersonalOpinion := !access.admin && (memberID == "" || entry.Actor.ID != memberID)
	if redactPersonalOpinion {
		entry.Changes = slices.DeleteFunc(entry.Changes, func(change RecordHistoryChange) bool {
			return change.Field == nodeReviewOpinionHistoryField || change.Field == nodeConfirmationOverrideReasonField
		})
	}
	if eventmodel.IsRecordReviewElementEvent(entry.Type) {
		return projectRecordReviewElementHistory(ctx, access, record, entry)
	}
	if entry.Type == eventmodel.RecordReviewIssueRaisedEvent {
		return projectRecordReviewIssueHistory(ctx, access, record, entry)
	}
	entryReadable := readable
	eventTypeReadable := true
	if readable != nil && historyTypes != nil && entry.Type != eventmodel.RecordTypeChangedEvent {
		eventTypeID := historyTypes.typeAt(entry.Revision())
		if eventTypeID != record.TypeID {
			state, err := historyTypes.readability(ctx, access, record, eventTypeID)
			if err != nil {
				return err
			}
			eventTypeReadable, entryReadable = state.readable, state.fields
		}
	}
	if readable != nil && entry.Type != eventmodel.RecordTypeChangedEvent {
		entry.Changes = slices.DeleteFunc(entry.Changes, func(change RecordHistoryChange) bool {
			if change.FieldID == "" {
				return false
			}
			if !eventTypeReadable || !entryReadable[change.FieldID] {
				return true
			}
			switch entry.Type {
			case "work_item.status_changed", "work_item.node_completed":
				return pinnedHiddenFields[change.FieldID]
			default:
				return false
			}
		})
	}
	return projectRecordHistoryData(ctx, access, record, entryReadable, eventTypeReadable, historyTypes, readableComments, redactPersonalOpinion, entry)
}

func projectRecordHistoryData(ctx context.Context, access recordAccess, record workitembiz.Record, readable map[string]bool,
	eventTypeReadable bool, historyTypes *recordHistoryTypeScope, readableComments map[string]bool, redactPersonalOpinion bool, entry *workitembiz.RecordHistoryEntry,
) error {
	fields := entry.DisplayFields()
	if len(fields) == 0 || len(entry.Data) == 0 {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	data, err := selectRecordHistoryFields(entry.Data, fields)
	if err != nil {
		return err
	}
	switch entry.Type {
	case "work_item.schedule_changed":
		for _, name := range []string{"previousSchedule", "schedule"} {
			if err := projectRecordHistoryObject(data, name, "startDate", "dueDate", "estimateMinutes"); err != nil {
				return err
			}
		}
	case "work_item.workflow_migrated":
		if err := projectRecordHistoryObject(data, "previousDefinitionSource", "templateRevision"); err != nil {
			return err
		}
	case "work_item.node_confirmed":
		if redactPersonalOpinion {
			delete(data, "conclusionId")
			delete(data, "conclusionRevised")
			delete(data, "conclusionBlocked")
		}
	case "work_item.node_confirmations_revoked":
		if err := projectRecordHistoryObjectSlice(data, "attempts", "nodeId", "attempt"); err != nil {
			return err
		}
	case eventmodel.RecordCommentMentionedEvent:
		var commentID string
		if rawID := data["commentId"]; len(rawID) > 0 {
			if err := json.Unmarshal(rawID, &commentID); err != nil {
				return err
			}
		}
		if commentID == "" || !readableComments[commentID] {
			delete(data, "mentionMemberIds")
		}
	case eventmodel.RecordTypeChangedEvent:
		if readable != nil {
			if err := projectTypeChangedHistoryEntry(ctx, access, record, historyTypes, readable, data, entry); err != nil {
				return err
			}
		}
	case "work_item.created", "work_item.updated":
		if readable != nil {
			if entry.Type == "work_item.created" && !eventTypeReadable {
				delete(data, "typeId")
				delete(data, "workflowId")
			}
			if fieldIDs := data["fieldIds"]; len(fieldIDs) > 0 {
				var ids []string
				if err := json.Unmarshal(fieldIDs, &ids); err != nil {
					return err
				}
				if !eventTypeReadable {
					ids = []string{}
				} else {
					ids = slices.DeleteFunc(ids, func(id string) bool { return !readable[id] })
				}
				data["fieldIds"], _ = json.Marshal(sliceOrEmpty(ids))
			}
			if rawID := data["ownerId"]; len(rawID) > 0 {
				var ownerID string
				if err := json.Unmarshal(rawID, &ownerID); err != nil {
					return err
				}
				if ownerID != "" {
					if err := access.requireVisible(ctx, ownerID); err != nil {
						var domain *errs.Error
						if !errors.As(err, &domain) || domain.Code != "record_not_found" {
							return err
						}
						delete(data, "ownerId")
					}
				}
			}
		}
	}
	entry.Data, err = json.Marshal(data)
	return err
}

func projectTypeChangedHistoryEntry(ctx context.Context, access recordAccess, record workitembiz.Record,
	historyTypes *recordHistoryTypeScope, currentReadable map[string]bool, data map[string]json.RawMessage,
	entry *workitembiz.RecordHistoryEntry,
) error {
	lookup := func(typeKey string) (recordHistoryTypeReadability, error) {
		var typeID string
		if raw := data[typeKey]; len(raw) > 0 {
			_ = json.Unmarshal(raw, &typeID)
		}
		if historyTypes != nil {
			return historyTypes.readability(ctx, access, record, typeID)
		}
		if typeID == record.TypeID {
			return recordHistoryTypeReadability{readable: true, fields: currentReadable}, nil
		}
		probe := &recordHistoryTypeScope{
			currentTypeID: record.TypeID,
			cache:         map[string]recordHistoryTypeReadability{record.TypeID: {readable: true, fields: currentReadable}},
		}
		return probe.readability(ctx, access, record, typeID)
	}
	targetState, err := lookup("typeId")
	if err != nil {
		return err
	}
	prevState, err := lookup("previousTypeId")
	if err != nil {
		return err
	}
	if err := filterHistoryFieldIDsMap(data, "fieldIds", targetState); err != nil {
		return err
	}
	if err := filterHistoryFieldIDsMap(data, "droppedFieldIds", prevState); err != nil {
		return err
	}
	if !prevState.readable {
		delete(data, "previousTypeId")
		delete(data, "previousWorkflowId")
		delete(data, "previousStatus")
	}
	if !targetState.readable {
		delete(data, "typeId")
		delete(data, "workflowId")
		delete(data, "status")
		delete(data, "statusCategory")
	}
	filtered := entry.Changes[:0]
	for _, change := range entry.Changes {
		if change.FieldID != "" {
			if !targetState.readable || !targetState.fields[change.FieldID] {
				continue
			}
			if !prevState.readable || !prevState.fields[change.FieldID] {
				change.Before = nil
			}
		}
		filtered = append(filtered, change)
	}
	entry.Changes = filtered
	return nil
}

func filterHistoryFieldIDsMap(data map[string]json.RawMessage, fieldKey string, state recordHistoryTypeReadability) error {
	rawIDs := data[fieldKey]
	if len(rawIDs) == 0 {
		return nil
	}
	var ids []string
	if err := json.Unmarshal(rawIDs, &ids); err != nil {
		return err
	}
	if !state.readable {
		ids = []string{}
	} else if state.fields != nil {
		ids = slices.DeleteFunc(ids, func(id string) bool { return !state.fields[id] })
	}
	data[fieldKey], _ = json.Marshal(sliceOrEmpty(ids))
	return nil
}

func selectRecordHistoryFields(raw json.RawMessage, fields []string) (map[string]json.RawMessage, error) {
	var details map[string]json.RawMessage
	if err := json.Unmarshal(raw, &details); err != nil {
		return nil, err
	}
	data := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		if value, ok := details[field]; ok {
			data[field] = value
		}
	}
	return data, nil
}

func projectRecordHistoryObject(data map[string]json.RawMessage, field string, allowed ...string) error {
	raw, ok := data[field]
	if !ok || string(raw) == "null" {
		return nil
	}
	item, err := selectRecordHistoryFields(raw, allowed)
	if err != nil {
		return err
	}
	data[field], err = json.Marshal(item)
	return err
}

func projectRecordHistoryObjectSlice(data map[string]json.RawMessage, field string, allowed ...string) error {
	raw, ok := data[field]
	if !ok || string(raw) == "null" {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	projected := make([]map[string]json.RawMessage, 0, len(items))
	for _, item := range items {
		fields, err := selectRecordHistoryFields(item, allowed)
		if err != nil {
			return err
		}
		projected = append(projected, fields)
	}
	var err error
	data[field], err = json.Marshal(projected)
	return err
}

func loadVisibleHistoryLinksTx(ctx context.Context, access recordAccess, linkEventIDs []string) (map[string]bool, error) {
	visible := make(map[string]bool, len(linkEventIDs))
	if len(linkEventIDs) == 0 {
		return visible, nil
	}
	query := recordHistoryLinkCheckHead +
		authzsql.RowVisible(authzsql.Table("source"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted) +
		` AND ` + authzsql.RowVisible(authzsql.Table("target"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted) +
		recordHistoryLinkCheckMid +
		authzsql.FieldReadable(authzsql.Table("target"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Ref("false")) +
		recordHistoryLinkCheckTail
	rows, err := access.tx.QueryContext(ctx, query, access.actor.TenantID(), access.projectID, access.memberID(), access.admin, linkEventIDs)
	ids, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		visible[id] = true
	}
	return visible, nil
}

// ReadHistoryAccessTx keeps both history readers on the same authorization and redaction path.
func ReadHistoryAccessTx(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string) (workitemtx.HistoryAccess, error) {
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_history.read")
	if err != nil {
		return workitemtx.HistoryAccess{}, err
	}
	return historyAccess(access), nil
}

func historyAccess(access recordAccess) workitemtx.HistoryAccess {
	type loadedRecord struct {
		record   workitembiz.Record
		readable map[string]bool
	}
	records := make(map[string]*loadedRecord)
	loadRecord := func(ctx context.Context, recordID string) (*loadedRecord, error) {
		if cached, ok := records[recordID]; ok {
			return cached, nil
		}
		rec, err := findFullRecordIncludingArchived(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
		if err != nil {
			return nil, err
		}
		readable, err := access.readableAllRecordFieldIDs(ctx, rec)
		if err != nil {
			return nil, err
		}
		cached := &loadedRecord{record: rec, readable: readable}
		records[recordID] = cached
		return cached, nil
	}

	return workitemtx.HistoryAccess{
		MemberID: access.memberID(),
		Admin:    access.admin,
		VisibleLinks: func(ctx context.Context, eventIDs []string) (map[string]bool, error) {
			return loadVisibleHistoryLinksTx(ctx, access, eventIDs)
		},
		Visible: func(ctx context.Context, recordID string, event workitemmodel.HistoryEvent) (bool, error) {
			if access.admin || event.ResourceType != "work_item" || event.Entry.Type != "work_item.updated" {
				return true, nil
			}
			state, err := loadRecord(ctx, recordID)
			if err != nil {
				return false, err
			}
			return event.VisibleUpdate(state.readable), nil
		},
		Project: func(ctx context.Context, recordID string, entries []workitemmodel.RecordHistoryEntry) error {
			state, err := loadRecord(ctx, recordID)
			if err != nil {
				return err
			}
			return projectRecordHistory(ctx, access, state.record, state.readable, entries)
		},
	}
}

func projectRecordHistory(ctx context.Context, access recordAccess, record workitembiz.Record, readable map[string]bool, entries []workitembiz.RecordHistoryEntry) error {
	var pinnedHiddenFields map[int64]map[string]bool
	var historyTypes *recordHistoryTypeScope
	if readable != nil {
		var err error
		pinnedHiddenFields, err = recordHistoryPinnedHiddenFields(ctx, access, record, entries)
		if err != nil {
			return err
		}
		historyTypes, err = loadRecordHistoryTypeScope(ctx, access, record, readable)
		if err != nil {
			return err
		}
	}
	readableComments, err := recordHistoryReadableComments(ctx, access, record.ID, entries)
	if err != nil {
		return err
	}
	for i := range entries {
		if err := projectRecordHistoryEntry(ctx, access, record, readable, historyTypes,
			pinnedHiddenFields[entries[i].Revision()], readableComments, &entries[i]); err != nil {
			return err
		}
	}
	return nil
}

func readRecordHistoryTx(ctx context.Context, access recordAccess, recordID string, limit int, position recordHistoryPosition) ([]workitembiz.RecordHistoryEntry, *recordHistoryPosition, error) {
	history := historyAccess(access)
	requested := map[string]bool{recordID: true}
	items := make([]workitembiz.RecordHistoryEntry, 0, limit+1)
	scanLimit := min(max(limit*2, 32), workitemtx.MaxHistoryScanRows)
	for {
		rows, err := access.tx.QueryContext(ctx, workitemtx.HistoryByRecordsSQL,
			access.actor.TenantID(), access.projectID, []string{recordID}, position.At, position.ID, false,
			nil, nil, scanLimit+1)
		scanned, err := scanRows(rows, err, workitemtx.ScanHistoryRow[scanner])
		if err != nil {
			return nil, nil, err
		}
		hasMore := len(scanned) > scanLimit
		if hasMore {
			scanned = scanned[:scanLimit]
		}
		var links []string
		for _, event := range scanned {
			if event.ResourceType == "record_link" && event.Allowed() {
				links = append(links, event.Entry.ID)
			}
		}
		visibleLinks, err := history.VisibleLinks(ctx, links)
		if err != nil {
			return nil, nil, err
		}
		for _, event := range scanned {
			if !event.Allowed() || len(event.Targets(requested, visibleLinks, requested)) == 0 {
				continue
			}
			visible, err := history.Visible(ctx, recordID, event)
			if err != nil {
				return nil, nil, err
			}
			if visible {
				items = append(items, event.Entry)
				if len(items) > limit {
					break
				}
			}
		}
		if len(items) > limit || !hasMore {
			break
		}
		// Single-record pages continue past hidden events until the page fills.
		last := scanned[len(scanned)-1].Entry
		position.At, position.ID = &last.OccurredAt, last.ID
		scanLimit = workitemtx.MaxHistoryScanRows
	}

	var next *recordHistoryPosition
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		next = &recordHistoryPosition{Scope: position.Scope, At: &last.OccurredAt, ID: last.ID}
	}
	if len(items) != 0 {
		if err := history.Project(ctx, recordID, items); err != nil {
			return nil, nil, err
		}
	}
	return slices.Clip(items), next, nil
}

func projectRecordReviewElementHistory(ctx context.Context, access recordAccess, source workitembiz.Record, entry *workitembiz.RecordHistoryEntry) error {
	var data struct {
		WorkflowID    string `json:"workflowId"`
		NodeID        string `json:"nodeId"`
		DeliverableID string `json:"deliverableId,omitempty"`
	}
	if json.Unmarshal(entry.Data, &data) != nil || !workitembiz.ValidWorkItemID(data.DeliverableID) ||
		!workitembiz.ConfigIdentifier.MatchString(data.WorkflowID) || !workitembiz.ConfigIdentifier.MatchString(data.NodeID) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	var pinnedNode, currentNode []byte
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT origin_node.item, current_node.item, child.deleted_at IS NOT NULL
		FROM record_plan_generated_deliverables binding
		JOIN records source ON (source.tenant_id,source.project_id,source.id)=(binding.tenant_id,binding.project_id,binding.source_id)
		JOIN records child ON (child.tenant_id,child.project_id,child.id)=(binding.tenant_id,binding.project_id,binding.deliverable_id)
		JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,binding.source_config_revision,binding.source_workflow_id)
		JOIN LATERAL (SELECT item FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) origin_node ON true
		LEFT JOIN project_record_flows current_flow ON (current_flow.tenant_id,current_flow.project_id,current_flow.type_id,current_flow.config_revision,current_flow.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,source.flow_config_revision,source.flow_key)
			AND current_flow.flow_key=binding.source_workflow_id
		LEFT JOIN LATERAL (SELECT item FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) current_node ON true
		WHERE (binding.tenant_id,binding.project_id,binding.source_id,binding.deliverable_id,binding.source_workflow_id,binding.source_node_id)
			=($1,$2,$3,$4,$5,$6) AND binding.element_key<>''`, access.actor.TenantID(), access.projectID, source.ID,
		data.DeliverableID, data.WorkflowID, data.NodeID).Scan(&pinnedNode, &currentNode, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	if err != nil {
		return err
	}
	visible, err := canReadReviewHistoryNodes(ctx, access, source.ID, pinnedNode, currentNode)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	visible, err = canReadReviewHistoryRecord(ctx, access, data.DeliverableID, deleted)
	if err != nil {
		return err
	}
	if !visible {
		data.DeliverableID = ""
	}
	entry.Data, err = json.Marshal(data)
	return err
}

func projectRecordReviewIssueHistory(ctx context.Context, access recordAccess, source workitembiz.Record, entry *workitembiz.RecordHistoryEntry) error {
	var data recordReviewIssueEventData
	if json.Unmarshal(entry.Data, &data) != nil || !workitembiz.ValidWorkItemID(data.IssueRecordID) ||
		!workitembiz.ConfigIdentifier.MatchString(data.WorkflowID) || !workitembiz.ConfigIdentifier.MatchString(data.NodeID) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	var pinnedNode, currentNode []byte
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT origin_node.item, current_node.item, issue.deleted_at IS NOT NULL
		FROM record_review_issues binding
		JOIN records source ON (source.tenant_id,source.project_id,source.id)=(binding.tenant_id,binding.project_id,binding.source_record_id)
		JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(binding.tenant_id,binding.project_id,binding.issue_record_id)
		JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,binding.source_flow_config_revision,binding.source_workflow_id)
		JOIN LATERAL (SELECT item FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) origin_node ON true
		LEFT JOIN project_record_flows current_flow ON (current_flow.tenant_id,current_flow.project_id,current_flow.type_id,current_flow.config_revision,current_flow.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,source.flow_config_revision,source.flow_key)
			AND current_flow.flow_key=binding.source_workflow_id
		LEFT JOIN LATERAL (SELECT item FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) current_node ON true
		WHERE (binding.tenant_id,binding.project_id,binding.source_record_id,binding.issue_record_id,binding.source_workflow_id,binding.source_node_id)
			=($1,$2,$3,$4,$5,$6)`, access.actor.TenantID(), access.projectID, source.ID,
		data.IssueRecordID, data.WorkflowID, data.NodeID).Scan(&pinnedNode, &currentNode, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	if err != nil {
		return err
	}
	visible, err := canReadReviewHistoryNodes(ctx, access, source.ID, pinnedNode, currentNode)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	visible, err = canReadReviewHistoryRecord(ctx, access, data.IssueRecordID, deleted)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data, err = json.Marshal(map[string]string{"workflowId": data.WorkflowID, "nodeId": data.NodeID})
		return err
	}
	entry.Data, err = json.Marshal(data)
	return err
}

func canReadReviewHistoryNodes(ctx context.Context, access recordAccess, sourceID string, pinnedNode, currentNode []byte) (bool, error) {
	for _, raw := range [][]byte{pinnedNode, currentNode} {
		if len(raw) == 0 {
			continue
		}
		var node configmodel.ProjectWorkflowNode
		if err := json.Unmarshal(raw, &node); err != nil {
			return false, err
		}
		visible, err := memberNotificationNodeLinkVisible(ctx, access, sourceID, node)
		var problem *errs.Error
		if errors.As(err, &problem) && problem.Code == "record_not_found" {
			return false, nil
		}
		if err != nil || !visible {
			return false, err
		}
	}
	return true, nil
}

func canReadReviewHistoryRecord(ctx context.Context, access recordAccess, recordID string, deleted bool) (bool, error) {
	if deleted {
		return followerRecycleLinkVisible(ctx, access, recordID)
	}
	err := access.checkRecordVisibility(ctx, recordID, authzsql.NotDeleted)
	var problem *errs.Error
	if errors.As(err, &problem) && problem.Code == "record_not_found" {
		return false, nil
	}
	return err == nil, err
}

func followerRecycleLinkVisible(ctx context.Context, access recordAccess, recordID string) (bool, error) {
	if access.admin || !access.projectEditor {
		return access.admin, nil
	}
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Deleted); err != nil {
		var denied *errs.Error
		if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
			return false, nil
		}
		return false, err
	}
	record, err := scanFullRecord(access.tx.QueryRowContext(ctx, recordQuery+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted),
		access.actor.TenantID(), access.projectID, recordID))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = access.requireRecordRecycleAction(ctx, record, recordRecoverAction, false)
	var denied *errs.Error
	if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
		return false, nil
	}
	return err == nil, err
}

func (access recordAccess) requireRecordRecycleAction(ctx context.Context, record workitembiz.Record, operation string, batch bool) error {
	if access.admin {
		return nil
	}
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	rule := action.policy.Delete
	if operation == recordRecoverAction {
		rule = action.policy.Recover
	}
	if batch {
		err = action.require(ctx, access, record, action.policy.BatchUpdate, access.writing)
	}
	if err == nil {
		if rule == nil {
			err = recordActionForbidden()
		} else {
			err = action.require(ctx, access, record, rule, access.writing)
		}
	}
	var denied *errs.Error
	if operation == recordRecoverAction && errors.As(err, &denied) && denied.Code == "record_action_forbidden" {
		return invisibleRecord()
	}
	return err
}

func memberNotificationNodeLinkVisible(ctx context.Context, access recordAccess, recordID string, node configmodel.ProjectWorkflowNode) (bool, error) {
	if !node.Restricted || access.admin {
		return true, nil
	}
	if !access.projectEditor {
		return false, nil
	}
	record, err := findFullRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return false, err
	}
	manages, err := canManageRestrictedRecordNode(ctx, access, record)
	if err != nil || manages {
		return manages, err
	}
	var explicit []string
	if node.AssigneeMode != nodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
		if err != nil {
			return false, err
		}
		explicit = sets[node.ID]
	}
	assignees, _, err := resolveRecordNodeAssigneesWithReady(ctx, access.tx, access.actor.TenantID(), access.projectID,
		recordID, record.RoleAssignments, node, explicit)
	return assignees[access.actor.MemberID()], err
}

func canManageRestrictedRecordNode(ctx context.Context, access recordAccess, record workitembiz.Record) (bool, error) {
	if access.admin {
		return true, nil
	}
	role, err := resolveBusinessLineNodeGrant(ctx, access, record)
	return role == businessLineNodeSuperAdmin, err
}

func resolveBusinessLineNodeGrant(ctx context.Context, access recordAccess, record workitembiz.Record) (string, error) {
	if record.BusinessLineID == "" || record.ArchivedAt != nil || (!access.admin && !access.projectEditor) || access.actor.IsApplication() {
		return "", nil
	}
	if access.writing {
		// Project writes already hold the project lock. Lock only the directory
		// row here so a grant revocation or lineage update serializes with use.
		var revision int64
		err := access.tx.QueryRowContext(ctx, `SELECT directory.revision FROM space_business_line_directories directory
			JOIN projects project ON (project.tenant_id, project.space_id) = (directory.tenant_id, directory.space_id)
			WHERE (project.tenant_id, project.id) = ($1, $2) FOR SHARE OF directory`, access.actor.TenantID(), access.projectID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
	if access.actionRead != nil {
		return access.actionRead.nodes[record.ID].delegation, nil
	}
	roles, err := access.businessLineNodeGrants(ctx, []string{record.ID}, []string{record.BusinessLineID})
	return roles[record.ID], err
}

func (access recordAccess) businessLineNodeGrants(ctx context.Context, ids, lines []string) (map[string]string, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT wanted.id, grant_role.name
	FROM unnest($3::uuid[], $6::text[]) AS wanted(id, line)
	CROSS JOIN LATERAL (WITH RECURSIVE ancestors(space_id, id, parent_id, active, depth) AS (
		SELECT line.space_id, line.id, line.parent_id, line.active, 1
		FROM records record
		JOIN projects project ON (project.tenant_id, project.id, project.space_id)
			= (record.tenant_id, record.project_id, record.business_line_space_id)
		JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id)
			= (record.tenant_id, project.space_id, record.business_line_id)
		WHERE (record.tenant_id, record.project_id, record.id, record.business_line_id) = ($1, $2, wanted.id, wanted.line)
			AND record.archived_at IS NULL
		UNION ALL
		SELECT parent.space_id, parent.id, parent.parent_id, parent.active, child.depth + 1
		FROM ancestors child
		JOIN space_business_lines parent ON (parent.tenant_id, parent.space_id, parent.id) = ($1, child.space_id, child.parent_id)
		WHERE child.depth < $5
	)
	SELECT COALESCE((
		SELECT grant_entry.role FROM ancestors line
		JOIN space_business_line_node_grants grant_entry ON (grant_entry.tenant_id, grant_entry.space_id, grant_entry.business_line_id, grant_entry.member_id)
			= ($1, line.space_id, line.id, $4)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (grant_entry.tenant_id, grant_entry.member_id)
		WHERE (line.depth = 1 OR grant_entry.include_descendants) AND member.disabled_at IS NULL
			AND (SELECT bool_and(active) AND bool_or(parent_id IS NULL) FROM ancestors)
		ORDER BY (grant_entry.role = 'super_admin') DESC LIMIT 1
	), '')) AS grant_role(name)`,
		access.actor.TenantID(), access.projectID, ids, access.memberID(), definitionmodel.MaxBusinessLineDepth, lines)
	result := make(map[string]string, len(ids))
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id, role string
		err := row.Scan(&id, &role)
		result[id] = role
		return struct{}{}, err
	})
	return result, err
}

const activeRecordNodeEditorSQL = `pm.role IN ('admin','editor') AND m.disabled_at IS NULL`

func loadRecordNodeAssigneeSets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error) {
	type assignment struct{ nodeID, memberID string }
	rows, err := tx.QueryContext(ctx, `SELECT owner.node_id,owner.member_id FROM record_node_assignees owner JOIN records r
		ON (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
		 = (owner.tenant_id,owner.project_id,owner.record_id,owner.type_id,owner.flow_config_revision,owner.flow_key)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, recordID)
	items, err := scanRows(rows, err, func(row scanner) (assignment, error) {
		var entry assignment
		err := row.Scan(&entry.nodeID, &entry.memberID)
		return entry, err
	})
	if err != nil {
		return nil, err
	}
	sets := make(map[string][]string)
	for _, row := range items {
		sets[row.nodeID] = append(sets[row.nodeID], row.memberID)
	}
	for _, members := range sets {
		slices.Sort(members)
	}
	return sets, nil
}

func recordNodeProjectEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($3::text[] IS NULL OR pm.member_id=ANY($3))
		AND `+activeRecordNodeEditorSQL, tenantID, projectID, memberIDs)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func resolveRecordNodeAssigneesWithReady(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, roles map[string][]string,
	node configmodel.ProjectWorkflowNode, explicit []string) (map[string]bool, bool, error) {
	mode := node.AssigneeMode
	selected := explicit
	if mode == nodeAssigneeModeRoleLinked {
		selected = nil
		for _, role := range node.RoleIDs {
			selected = append(selected, roles[role]...)
		}
	}
	if node.Completion == automaticNodeCompletion || len(selected) == 0 {
		return nil, false, nil
	}
	var editors []string
	var err error
	if mode == nodeAssigneeModeRoleLinked {
		editors, err = recordNodeProjectEditors(ctx, tx, tenantID, projectID, selected)
	} else {
		editors, err = recordNodeAssignableEditors(ctx, tx, tenantID, projectID, recordID, selected)
	}
	if err != nil {
		return nil, false, err
	}
	eligible := workitemmodel.RecordNodeAssigneesFromEditors(roles, node, explicit, editors)
	return eligible, workitemmodel.RecordNodeAssigneesReady(node, roles, eligible), nil
}

func containsNodeRole(roles []string, assignments map[string][]string, memberID string) bool {
	return slices.ContainsFunc(roles, func(id string) bool { return slices.Contains(assignments[id], memberID) })
}
