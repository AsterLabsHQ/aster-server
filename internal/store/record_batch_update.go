package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"ones.local/backend/internal/authzsql"
)

const (
	maxRecordBatchUpdateItems  = 50
	recordBatchUpdateOperation = "batch_update_records"
)

type RecordBatchUpdateInput struct {
	ExpectedConfigRevision int64                      `json:"expectedConfigRevision"`
	Items                  []WorkItemBatchItem        `json:"items"`
	Values                 map[string]json.RawMessage `json:"values,omitempty"`
	AssigneeIDs            []string                   `json:"assigneeIds,omitempty"`
	Schedule               *Schedule                  `json:"schedule,omitempty"`
	PreviewHash            string                     `json:"previewHash,omitempty"`
	IdempotencyKey         string                     `json:"-"`
}

type WorkItemBatchItem struct {
	ID       string           `json:"id"`
	Revision WorkItemRevision `json:"revision,omitempty"`
}

type WorkItemBatchResult struct {
	ConfigRevision int64               `json:"configRevision"`
	Items          []WorkItemBatchItem `json:"items"`
}

type RecordBatchUpdatePreviewItem struct {
	ID          string `json:"id"`
	Allowed     bool   `json:"allowed"`
	WillArchive bool   `json:"willArchive,omitempty"`
	Code        string `json:"code,omitempty"`
	Message     string `json:"message,omitempty"`
}

type RecordBatchUpdatePreview struct {
	ConfigRevision int64                          `json:"configRevision"`
	CanApply       bool                           `json:"canApply"`
	Items          []RecordBatchUpdatePreviewItem `json:"items"`
	PreviewHash    string                         `json:"previewHash,omitempty"`
}

type recordBatchUpdatePlan struct {
	items          []recordBatchUpdateEntry
	configRevision int64
	operation      string
	digest         [sha256.Size]byte
}

type recordBatchUpdateEntry struct {
	id     string
	update recordUpdate
}

func (plan recordBatchUpdatePlan) newAttachmentClaims() map[string]string {
	if plan.operation == recordBatchTransitionOperation {
		return make(map[string]string)
	}
	return nil
}

func prepareRecordBatchUpdate(actor Principal, projectID string, input RecordBatchUpdateInput) (recordBatchUpdatePlan, error) {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateItems {
		return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "须提供有效的配置修订号和 1 至 50 条工作项")
	}
	if len(input.Values) > 80 || (len(input.Values) == 0 && input.AssigneeIDs == nil && input.Schedule == nil) {
		return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "须提交至少一项变更，自定义字段最多 80 个")
	}
	for id := range input.Values {
		if !configIdentifier.MatchString(id) {
			return recordBatchUpdatePlan{}, invalid("invalid_fields", "字段标识无效")
		}
	}
	items := slices.Clone(input.Items)
	slices.SortFunc(items, func(a, b WorkItemBatchItem) int { return strings.Compare(a.ID, b.ID) })
	for i, item := range items {
		if !item.Revision.Valid() || !configIdentifier.MatchString(item.ID) || (i != 0 && items[i-1].ID == item.ID) {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "工作项标识须有效且不重复，须提供有效的工作项修订号")
		}
	}
	if len(input.Values) == 0 {
		input.Values = nil
	}
	update, err := normalizeRecordUpdateInput(actor, UpdateRecordInput{
		ExpectedConfigRevision: &input.ExpectedConfigRevision,
		Values:                 input.Values,
		AssigneeIDs:            input.AssigneeIDs,
		Schedule:               input.Schedule,
	}, true)
	if err != nil {
		return recordBatchUpdatePlan{}, err
	}
	update.batch = true
	// The two explicit presence cases distinguish clearing from omission in the hash.
	payload, err := json.Marshal(struct {
		TenantID, ProjectID, MemberID, InstallationID string
		ConfigRevision                                int64
		Items                                         []WorkItemBatchItem
		Values                                        map[string]json.RawMessage
		AssigneeIDs                                   []string
		Schedule                                      *Schedule
		ScheduleProvided                              bool
	}{actor.TenantID, projectID, actor.MemberID, actor.InstallationID, input.ExpectedConfigRevision,
		items, update.Values, update.AssigneeIDs, update.Schedule, update.scheduleProvided})
	if err != nil {
		return recordBatchUpdatePlan{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	entries := make([]recordBatchUpdateEntry, 0, len(items))
	for _, item := range items {
		update.workItemRevision = item.Revision
		entries = append(entries, recordBatchUpdateEntry{id: item.ID, update: update})
	}
	return recordBatchUpdatePlan{items: entries, configRevision: input.ExpectedConfigRevision,
		operation: recordBatchUpdateOperation, digest: sha256.Sum256(payload)}, nil
}

func (s *Store) PreviewRecordBatchUpdate(ctx context.Context, actor Principal, projectID string, input RecordBatchUpdateInput) (RecordBatchUpdatePreview, error) {
	plan, err := prepareRecordBatchUpdate(actor, projectID, input)
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	return s.previewRecordBatchUpdate(ctx, actor, projectID, plan)
}

func (s *Store) previewRecordBatchUpdate(ctx context.Context, actor Principal, projectID string, plan recordBatchUpdatePlan) (RecordBatchUpdatePreview, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	defer tx.Rollback()
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return RecordBatchUpdatePreview{}, err
		}
	}
	if revision != plan.configRevision {
		return RecordBatchUpdatePreview{}, staleRecordBatchConfig()
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordBatchUpdatePreview{}, err
	}
	preview := RecordBatchUpdatePreview{ConfigRevision: revision, CanApply: true, Items: make([]RecordBatchUpdatePreviewItem, 0, len(plan.items))}
	attachmentClaims := plan.newAttachmentClaims()
	for _, row := range plan.items {
		item := RecordBatchUpdatePreviewItem{ID: row.id, Allowed: true}
		update := row.update
		update.batchTransitionAttachmentClaims = attachmentClaims
		record, err := updateRecordInTransaction(ctx, access, revision, row.id, update, true)
		if err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
				return RecordBatchUpdatePreview{}, err
			}
			item.Allowed, item.Code, item.Message = false, domain.Code, domain.Message
			preview.CanApply = false
		} else {
			item.WillArchive = record.ArchivedAt != nil
		}
		preview.Items = append(preview.Items, item)
	}
	if preview.CanApply {
		preview.PreviewHash = hex.EncodeToString(plan.digest[:])
	}
	return preview, tx.Commit()
}

func (s *Store) ApplyRecordBatchUpdate(ctx context.Context, actor Principal, projectID string, input RecordBatchUpdateInput) (WorkItemBatchResult, error) {
	plan, err := prepareRecordBatchUpdate(actor, projectID, input)
	if err != nil {
		return WorkItemBatchResult{}, err
	}
	return s.applyRecordBatchUpdate(ctx, actor, projectID, plan, input.PreviewHash, input.IdempotencyKey)
}

func (s *Store) applyRecordBatchUpdate(ctx context.Context, actor Principal, projectID string, plan recordBatchUpdatePlan, previewHash, idempotencyKey string) (WorkItemBatchResult, error) {
	if previewHash != hex.EncodeToString(plan.digest[:]) {
		return WorkItemBatchResult{}, conflict("invalid_record_batch_preview", "批量修改内容或修订号已变化，请重新预检")
	}
	if idempotencyKey != "" && !configIdentifier.MatchString(idempotencyKey) {
		return WorkItemBatchResult{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	var result WorkItemBatchResult
	guardTenant := plan.operation == recordBatchTransitionOperation && !actor.IsApplication()
	err := s.writeProjectWithTenantGuard(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, guardTenant, func(tx *sql.Tx, revision int64) error {
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, true); err != nil {
				return err
			}
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if idempotencyKey != "" {
			replayed, err := access.replayWorkItemBatch(ctx, plan.operation, idempotencyKey, plan.digest, &result)
			if err != nil || replayed {
				return err
			}
		}
		if revision != plan.configRevision {
			return staleRecordBatchConfig()
		}
		// An earlier row must not grant access to a later row selected by a stale or
		// untrusted confirmation. Check all rows on the original project graph first.
		attachmentClaims := plan.newAttachmentClaims()
		for _, row := range plan.items {
			update := row.update
			update.batchTransitionAttachmentClaims = attachmentClaims
			if _, err := updateRecordInTransaction(ctx, access, revision, row.id, update, true); err != nil {
				return err
			}
		}
		ids := make([]string, 0, len(plan.items))
		var usedArchiveTopology bool
		for _, row := range plan.items {
			updated, err := updateRecordInTransaction(ctx, access, revision, row.id, row.update, false)
			if err != nil {
				return err
			}
			usedArchiveTopology = usedArchiveTopology || updated.ArchivedAt != nil
			ids = append(ids, row.id)
		}
		// A later row can change the audience or contents of an earlier row.
		lifecycle := authzsql.Active
		if plan.operation == recordBatchTransitionOperation {
			lifecycle = authzsql.NotDeleted
		}
		items, err := access.workItemBatchRevisions(ctx, ids, lifecycle)
		if err != nil {
			return err
		}
		result = WorkItemBatchResult{ConfigRevision: revision, Items: items}
		if idempotencyKey != "" {
			return access.storeRecordBatchUpdateReceipt(ctx, plan.operation, idempotencyKey, plan.digest,
				recordBatchUpdateReceipt{WorkItemBatchResult: result, UsedArchiveTopology: usedArchiveTopology})
		}
		return nil
	})
	if err != nil {
		return WorkItemBatchResult{}, err
	}
	return result, nil
}

func staleRecordBatchConfig() error {
	return conflict("stale_config_revision", "项目配置已更新，请刷新后重新预检")
}

func (access recordAccess) storeRecordBatchUpdateReceipt(ctx context.Context, operation, key string, digest [sha256.Size]byte, result any) error {
	actor := access.actor
	payload, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = access.tx.ExecContext(ctx, `INSERT INTO idempotency_keys
		(tenant_id, project_id, member_id, installation_id, operation, key, request_hash, response)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $6, $7, $8)`,
		actor.TenantID, access.projectID, actor.MemberID, actor.InstallationID, operation, key, digest[:], string(payload))
	return err
}

// Upload claims belong to a single record and field, so a shared batch patch
// permits clearing attachments but cannot claim the same upload for several rows.
func (access recordAccess) checkBatchAttachmentChanges(ctx context.Context, record Record, changedIDs []string) error {
	if len(changedIDs) == 0 {
		return nil
	}
	fields, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM field_defs WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3
		AND kind = $4 AND id = ANY($5::text[])`, access.actor.TenantID, access.projectID, record.TypeID, attachmentFieldKind, changedIDs)
	if err != nil {
		return err
	}
	for _, field := range fields {
		if raw := record.Values[field]; len(raw) > 0 && !recordValueCleared(raw) {
			attachments, err := parseAttachmentFieldIDs(raw)
			if err != nil {
				return err
			}
			if len(attachments) > 0 {
				return invalid("batch_attachment_reference", "批量修改不能添加附件，请在单条工作项内上传或选择附件")
			}
		}
	}
	return nil
}

// Check the proposed values and assignees against the current audience graph.
// Apply subsequently checks every row against the graph after all writes.
func (access recordAccess) checkProspectiveRecordAudience(ctx context.Context, record Record) error {
	if access.admin {
		return nil
	}
	value, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	roles, err := json.Marshal(record.RoleAssignments)
	if err != nil {
		return err
	}
	memberID := access.memberID()
	assigned := memberID != "" && slices.Contains(record.AssigneeIDs, memberID)
	for _, role := range record.RoleAssignments {
		assigned = assigned || (memberID != "" && slices.Contains(role, memberID))
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT
		(kind.visibility = 'project' OR candidate.participant)
		AND project_record_audience_path_allows_with_candidate(r.tenant_id, r.project_id, r.id,
			r.created_by_member_id, $6::jsonb, kind.visibility_rules, $4, ARRAY[r.id], candidate.participant, $7::text[], $8::jsonb)
		FROM records r JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		CROSS JOIN LATERAL (SELECT NULLIF($4, '') IS NOT NULL AND (COALESCE(r.created_by_member_id = $4, false) OR $5) AS participant) candidate
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`,
		access.actor.TenantID, access.projectID, record.ID, memberID, assigned, string(value), sliceOrEmpty(record.AssigneeIDs), string(roles)).Scan(&allowed)
	if err == nil && !allowed {
		return recordAudienceForbidden()
	}
	return err
}

func (access recordAccess) loadRecordBatchUpdateReceipt(ctx context.Context, operation, key string) ([]byte, []byte, error) {
	actor := access.actor
	var hash, payload []byte
	err := access.tx.QueryRowContext(ctx, `SELECT request_hash, response FROM idempotency_keys
		WHERE tenant_id = $1 AND project_id = $2 AND operation = $6 AND key = $3
		AND member_id IS NOT DISTINCT FROM NULLIF($4, '') AND installation_id IS NOT DISTINCT FROM NULLIF($5, '')`,
		actor.TenantID, access.projectID, key, actor.MemberID, actor.InstallationID, operation).Scan(&hash, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	return hash, payload, err
}

type recordBatchUpdateReceipt struct {
	WorkItemBatchResult
	UsedArchiveTopology bool `json:"usedArchiveTopology,omitempty"`
}

func (access recordAccess) replayWorkItemBatch(ctx context.Context, operation, key string, digest [sha256.Size]byte,
	result *WorkItemBatchResult,
) (bool, error) {
	hash, payload, err := access.loadRecordBatchUpdateReceipt(ctx, operation, key)
	if err != nil || payload == nil {
		return false, err
	}
	var receipt recordBatchUpdateReceipt
	if err := json.Unmarshal(payload, &receipt); err != nil {
		return false, err
	}
	*result = receipt.WorkItemBatchResult
	// The transition already ran. Recheck the current row and action policy
	// without asking whether the already-applied transition can run again.
	for _, item := range result.Items {
		if err := access.requireRecordVisibility(ctx, item.ID, operation != recordBatchTransitionOperation); err != nil {
			return false, err
		}
		record, err := findRecordIncludingArchived(ctx, access.tx, access.actor.TenantID, access.projectID, item.ID)
		if err != nil {
			return false, err
		}
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return false, err
		}
		if err := action.require(ctx, access, record, action.policy.BatchUpdate, access.writing); err != nil {
			return false, err
		}
		rule := action.policy.Update
		if operation == recordBatchTransitionOperation {
			rule = action.policy.Transition
		}
		if err := action.require(ctx, access, record, rule, access.writing); err != nil {
			return false, err
		}
	}
	if receipt.UsedArchiveTopology {
		if err := access.requireCompleteRecordLifecycleTopology(ctx); err != nil {
			return false, err
		}
	}
	if !bytes.Equal(hash, digest[:]) {
		return false, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	return true, nil
}
