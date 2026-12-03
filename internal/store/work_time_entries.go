package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

const (
	createWorkTimeEntryOperation = "create_work_time_entry"
	workTimeEntryColumns         = `e.id::text,e.project_id,e.member_id,e.node_id,e.workflow_id,
		COALESCE(e.workflow_config_revision,0),e.workflow_epoch,COALESCE(e.node_attempt,0),to_char(e.work_date,'YYYY-MM-DD'),
		e.minutes,e.description,e.revision,e.created_at,e.updated_at,e.voided_at`
	workTimeEntryRecordMatch = `(e.tenant_id,e.project_id,e.record_id)=(r.tenant_id,r.project_id,r.id)`
)

func scanWorkTimeEntry(row scanner, recordID string) (WorkTimeEntry, error) {
	entry := WorkTimeEntry{RecordID: recordID}
	err := scanWorkTimeEntryFields(row, &entry)
	return entry, err
}

func scanWorkTimeEntryFields(row scanner, entry *WorkTimeEntry, extra ...any) error {
	fields := []any{&entry.ID, &entry.ProjectID, &entry.MemberID, &entry.NodeID, &entry.WorkflowID,
		&entry.WorkflowConfigRevision, &entry.WorkflowEpoch, &entry.NodeAttempt, &entry.WorkDate, &entry.Minutes, &entry.Description,
		&entry.Revision, &entry.CreatedAt, &entry.UpdatedAt, &entry.VoidedAt}
	err := row.Scan(append(fields, extra...)...)
	if err == nil {
		entry.CreatedAt, entry.UpdatedAt = entry.CreatedAt.UTC(), entry.UpdatedAt.UTC()
		if entry.VoidedAt != nil {
			when := entry.VoidedAt.UTC()
			entry.VoidedAt = &when
		}
	}
	return err
}

func (s *Store) ListWorkTimeEntries(ctx context.Context, actor Principal, projectID, recordID string,
	input WorkTimeEntryListInput,
) (WorkTimeEntryPage, error) {
	if actor.IsApplication() {
		return WorkTimeEntryPage{}, applicationOperationForbidden()
	}
	if err := normalizeWorkTimeEntryList(&input); err != nil {
		return WorkTimeEntryPage{}, err
	}
	scopeRaw, err := json.Marshal([]string{"work_time_entries", actor.TenantID, actor.MemberID, projectID, recordID, input.StartDate, input.EndDate})
	if err != nil {
		return WorkTimeEntryPage{}, err
	}
	scope := recordQueryChecksum(scopeRaw)
	position, err := decodeWorkTimeEntryCursor(input.Cursor, scope)
	if err != nil {
		return WorkTimeEntryPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return WorkTimeEntryPage{}, err
	}
	defer tx.Rollback()
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return WorkTimeEntryPage{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, false); err != nil {
		return WorkTimeEntryPage{}, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (WorkTimeEntry, error) {
		return scanWorkTimeEntry(row, recordID)
	}, `SELECT `+workTimeEntryColumns+` FROM records r JOIN work_time_entries e ON `+workTimeEntryRecordMatch+`
		WHERE (r.tenant_id,r.project_id,r.id,e.member_id)=($1,$2,$3,$4) AND e.voided_at IS NULL
		AND e.work_date >= COALESCE(NULLIF($5,'')::date,'-infinity'::date)
		AND e.work_date <= COALESCE(NULLIF($6,'')::date,'infinity'::date)
		AND (NULLIF($7,'') IS NULL OR (e.work_date,e.id)<(NULLIF($7,'')::date,NULLIF($8,'')::uuid))
		ORDER BY e.work_date DESC,e.id DESC LIMIT $9`,
		actor.TenantID, projectID, recordID, actor.MemberID, input.StartDate, input.EndDate, position.Date, position.ID, input.Limit+1)
	if err != nil {
		return WorkTimeEntryPage{}, err
	}
	page := WorkTimeEntryPage{Items: items}
	if len(items) > input.Limit {
		page.Items = items[:input.Limit]
		page.NextCursor, err = encodeWorkTimeEntryCursor(scope, page.Items[input.Limit-1])
		if err != nil {
			return WorkTimeEntryPage{}, err
		}
	}
	return page, tx.Commit()
}

type workTimeEntryCursor struct {
	Scope string `json:"scope"`
	Date  string `json:"date"`
	ID    string `json:"id"`
}

func encodeWorkTimeEntryCursor(scope string, last WorkTimeEntry) (string, error) {
	raw, err := json.Marshal(workTimeEntryCursor{Scope: scope, Date: last.WorkDate, ID: last.ID})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeWorkTimeEntryCursor(raw, scope string) (workTimeEntryCursor, error) {
	if raw == "" {
		return workTimeEntryCursor{}, nil
	}
	bad := invalid("invalid_cursor", "工时记录的分页标识无效或不属于此查询")
	if len(raw) > 512 {
		return workTimeEntryCursor{}, bad
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	var position workTimeEntryCursor
	if err != nil || json.Unmarshal(decoded, &position) != nil || position.Scope != scope ||
		position.Date == "" || !validScheduleDate(position.Date) || !validWorkTimeEntryID(position.ID) {
		return workTimeEntryCursor{}, bad
	}
	return position, nil
}

func validWorkTimeEntryID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func (s *Store) CreateWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID string,
	input CreateWorkTimeEntryInput, idempotencyKey string,
) (WorkTimeEntry, error) {
	if actor.IsApplication() {
		return WorkTimeEntry{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(idempotencyKey) {
		return WorkTimeEntry{}, invalid("invalid_idempotency_key", "请提供 1 至 128 个有效字符的幂等键")
	}
	if err := normalizeCreateWorkTimeEntry(&input); err != nil {
		return WorkTimeEntry{}, err
	}
	command, err := json.Marshal(struct {
		RecordID string
		Input    CreateWorkTimeEntryInput
	}{recordID, input})
	if err != nil {
		return WorkTimeEntry{}, err
	}
	digest := sha256.Sum256(command)
	var result WorkTimeEntry
	err = s.writeWorkTimeEntry(ctx, actor, projectID, func(tx *sql.Tx, _ int64) error {
		access, err := authorizeWorkTimeEntryWrite(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		// Recognize accepted commands before applying today's registration policy.
		if replayed, err := access.replayWorkTimeEntryCreate(ctx, idempotencyKey, digest, &result); replayed || err != nil {
			return err
		}
		if err := access.requireWorkTimeTracking(ctx, recordID, input.NodeID); err != nil {
			return err
		}
		if input.NodeID != "" {
			scope, err := loadRecordManualNodeAccess(ctx, access, recordID, input.NodeID, false)
			if err != nil {
				return workTimeEntryNodeError(err)
			}
			if !scope.eligible[actor.MemberID] {
				return &Error{Code: "work_time_entry_node_forbidden", Message: "只有当前节点负责人可以登记实际工时", Status: 403}
			}
			if scope.node.TimeTrackingDisabled {
				return workTimeTrackingForbidden()
			}
		}
		limit, err := access.lockWorkTimeDailyLimit(ctx)
		if err != nil {
			return err
		}
		if err := access.requireWorkTimeDailyCapacity(ctx, limit, input.WorkDate, input.Minutes); err != nil {
			return err
		}
		result, err = access.insertWorkTimeEntry(ctx, recordID, input)
		if err != nil {
			return err
		}
		if err := appendWorkTimeEntryEvent(ctx, access, result, "work_time_entry.created"); err != nil {
			return err
		}
		return access.storeWorkTimeEntryCreateReceipt(ctx, idempotencyKey, digest, result)
	})
	if err != nil {
		return WorkTimeEntry{}, err
	}
	return result, nil
}

func workTimeEntryNodeError(err error) error {
	var problem *Error
	if errors.As(err, &problem) && (problem.Code == "node_personal_plan_not_found" || problem.Code == "record_node_flow_not_found") {
		return missing("work_time_entry_node_not_found", "流程节点不存在或无法访问")
	}
	return err
}

func (access recordAccess) requireWorkTimeTracking(ctx context.Context, recordID, nodeID string) error {
	var mode string
	err := access.tx.QueryRowContext(ctx, `SELECT kind.work_time_tracking FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.actor.TenantID, access.projectID, recordID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return workTimeTrackingForbidden()
	}
	if err != nil {
		return err
	}
	mode = effectiveWorkTimeTracking(mode)
	if mode == WorkTimeTrackingAll || mode == WorkTimeTrackingWorkItem && nodeID == "" || mode == WorkTimeTrackingNode && nodeID != "" {
		return nil
	}
	return workTimeTrackingForbidden()
}

func workTimeTrackingForbidden() error {
	return &Error{Code: "work_time_tracking_disabled", Message: "当前工作项类型或流程节点不允许此类工时登记", Status: 403}
}

func authorizeWorkTimeEntryWrite(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string) (recordAccess, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, "work_time.write_own")
	if err != nil {
		return recordAccess{}, err
	}
	access, err := loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
	if err != nil {
		return recordAccess{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return recordAccess{}, err
	}
	record, err := findRecord(ctx, scope.Transaction(), scope.TenantID(), scope.ProjectID(), recordID)
	if err != nil {
		return recordAccess{}, err
	}
	action, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil {
		return recordAccess{}, err
	}
	if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
		return recordAccess{}, err
	}
	return access, nil
}

func (access recordAccess) insertWorkTimeEntry(ctx context.Context, recordID string, input CreateWorkTimeEntryInput) (WorkTimeEntry, error) {
	tenantID, projectID := access.actor.TenantID, access.projectID
	entryID, err := newSystemID()
	if err != nil {
		return WorkTimeEntry{}, err
	}
	return scanWorkTimeEntry(access.tx.QueryRowContext(ctx, `INSERT INTO work_time_entries AS e
		(tenant_id,project_id,record_id,id,member_id,node_id,workflow_id,workflow_type_id,workflow_config_revision,workflow_epoch,
		 node_attempt,work_date,minutes,description)
		SELECT r.tenant_id,r.project_id,r.id,$4::uuid,$5,$6,
			CASE WHEN $6='' THEN '' ELSE r.flow_key END,
			CASE WHEN $6='' THEN '' ELSE r.type_id END,
			CASE WHEN $6='' THEN NULL ELSE r.flow_config_revision END,
			CASE WHEN $6='' THEN 0 ELSE `+recordWorkflowEpochForRecordSQL+` END,
			CASE WHEN $6='' THEN NULL ELSE `+activeRecordNodeWorkTimeAttemptSQL+`$6) END,$7::text::date,$8,$9
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		RETURNING `+workTimeEntryColumns, tenantID, projectID, recordID, entryID, access.actor.MemberID,
		input.NodeID, input.WorkDate, input.Minutes, input.Description), recordID)
}

func (s *Store) UpdateWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID, entryID string,
	input UpdateWorkTimeEntryInput,
) (WorkTimeEntry, error) {
	if actor.IsApplication() {
		return WorkTimeEntry{}, applicationOperationForbidden()
	}
	if err := normalizeUpdateWorkTimeEntry(&input); err != nil {
		return WorkTimeEntry{}, err
	}
	return s.changeWorkTimeEntry(ctx, actor, projectID, recordID, entryID, input.Revision, &input)
}

func (s *Store) VoidWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID, entryID string,
	revision int64,
) (WorkTimeEntry, error) {
	if actor.IsApplication() {
		return WorkTimeEntry{}, applicationOperationForbidden()
	}
	return s.changeWorkTimeEntry(ctx, actor, projectID, recordID, entryID, revision, nil)
}

func (s *Store) changeWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID, entryID string,
	revision int64, correction *UpdateWorkTimeEntryInput,
) (WorkTimeEntry, error) {
	if revision < 1 || !validWorkTimeEntryID(entryID) {
		return WorkTimeEntry{}, invalid("invalid_work_time_entry", "请提供有效的工时记录标识和修订号")
	}
	var result WorkTimeEntry
	err := s.writeWorkTimeEntry(ctx, actor, projectID, func(tx *sql.Tx, _ int64) error {
		access, err := authorizeWorkTimeEntryWrite(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		current, err := access.findOwnWorkTimeEntry(ctx, recordID, entryID)
		if err != nil {
			return err
		}
		if current.Revision != revision {
			return staleWorkTimeEntryRevision()
		}
		if current.VoidedAt != nil {
			return conflict("work_time_entry_voided", "已作废的工时记录不能修改")
		}
		if correction != nil && (current.WorkDate == correction.WorkDate && current.Minutes == correction.Minutes &&
			current.Description == correction.Description) {
			result = current
			return nil
		}
		limit, err := access.lockWorkTimeDailyLimit(ctx)
		if err != nil {
			return err
		}
		if correction != nil {
			added := correction.Minutes
			if current.WorkDate == correction.WorkDate {
				added -= current.Minutes
			}
			if err := access.requireWorkTimeDailyCapacity(ctx, limit, correction.WorkDate, added); err != nil {
				return err
			}
		}
		result, err = access.applyWorkTimeEntryChange(ctx, recordID, entryID, revision, correction)
		if err != nil {
			return err
		}
		eventType := "work_time_entry.updated"
		if correction == nil {
			eventType = "work_time_entry.voided"
		}
		return appendWorkTimeEntryEvent(ctx, access, result, eventType)
	})
	if err != nil {
		return WorkTimeEntry{}, err
	}
	return result, nil
}

func (access recordAccess) findOwnWorkTimeEntry(ctx context.Context, recordID, entryID string) (WorkTimeEntry, error) {
	entry, err := scanWorkTimeEntry(access.tx.QueryRowContext(ctx, `SELECT `+workTimeEntryColumns+`
		FROM records r JOIN work_time_entries e ON `+workTimeEntryRecordMatch+`
		WHERE (r.tenant_id,r.project_id,r.id,e.member_id,e.id)=($1,$2,$3,$4,$5::uuid)`,
		access.actor.TenantID, access.projectID, recordID, access.actor.MemberID, entryID), recordID)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkTimeEntry{}, missing("work_time_entry_not_found", "工时记录不存在或无法访问")
	}
	return entry, err
}

func (access recordAccess) applyWorkTimeEntryChange(ctx context.Context, recordID, entryID string, revision int64,
	correction *UpdateWorkTimeEntryInput,
) (WorkTimeEntry, error) {
	args := []any{access.actor.TenantID, access.projectID, recordID, access.actor.MemberID, entryID, revision}
	set := `voided_at=statement_timestamp()`
	if correction != nil {
		set = `work_date=$7::text::date,minutes=$8,description=$9`
		args = append(args, correction.WorkDate, correction.Minutes, correction.Description)
	}
	entry, err := scanWorkTimeEntry(access.tx.QueryRowContext(ctx, `UPDATE work_time_entries AS e SET `+set+`,
		revision=e.revision+1,updated_at=statement_timestamp() FROM records r
		WHERE `+workTimeEntryRecordMatch+`
		AND (r.tenant_id,r.project_id,r.id,e.member_id,e.id,e.revision)=($1,$2,$3,$4,$5::uuid,$6)
		AND e.voided_at IS NULL RETURNING `+workTimeEntryColumns, args...), recordID)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkTimeEntry{}, staleWorkTimeEntryRevision()
	}
	return entry, err
}

func staleWorkTimeEntryRevision() error {
	return conflict("stale_work_time_entry_revision", "工时记录已变更，请刷新后重试")
}

func appendWorkTimeEntryEvent(ctx context.Context, access recordAccess, entry WorkTimeEntry, eventType string) error {
	return appendEvent(ctx, access.tx, access.actor, access.projectID, eventType,
		eventResource{Type: "work_time_entry", ID: entry.ID, Revision: entry.Revision},
		map[string]string{"workItemId": entry.RecordID})
}

func (access recordAccess) replayWorkTimeEntryCreate(ctx context.Context, key string, digest [sha256.Size]byte,
	result *WorkTimeEntry,
) (bool, error) {
	var hash, payload []byte
	err := access.tx.QueryRowContext(ctx, `SELECT request_hash,response FROM idempotency_keys
		WHERE (tenant_id,project_id,member_id,operation,key)=($1,$2,$3,$4,$5)`,
		access.actor.TenantID, access.projectID, access.actor.MemberID, createWorkTimeEntryOperation, key).Scan(&hash, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !bytes.Equal(hash, digest[:]) {
		return false, conflict("idempotency_conflict", "该幂等键已用于不同的登记请求")
	}
	return true, json.Unmarshal(payload, result)
}

func (access recordAccess) storeWorkTimeEntryCreateReceipt(ctx context.Context, key string, digest [sha256.Size]byte,
	entry WorkTimeEntry,
) error {
	payload, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	_, err = access.tx.ExecContext(ctx, `INSERT INTO idempotency_keys (tenant_id,project_id,member_id,operation,key,request_hash,response)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, access.actor.TenantID, access.projectID, access.actor.MemberID,
		createWorkTimeEntryOperation, key, digest[:], string(payload))
	return err
}
