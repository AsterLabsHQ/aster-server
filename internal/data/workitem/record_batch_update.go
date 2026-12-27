package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	maxRecordBatchUpdateItems  = 50
	maxRecordBatchUpdateRows   = 500
	recordBatchUpdateOperation = "batch_update_records"
)

type recordBatchUpdatePlan struct {
	items          []recordBatchUpdateEntry
	configRevision int64
	operation      string
	digest         [sha256.Size]byte
	// placement also moves the placed items in the saved order of the project.
	placement *workitembiz.RecordPlacement
	placed    []string
}

type recordBatchUpdateEntry struct {
	id     string
	update recordUpdate
	// changes holds the submitted input of a field update, to tell which part fails.
	changes workitembiz.RecordBatchUpdateItem
	// rejected is the input error of an item that brings its own changes. The
	// preview reports it on the item, so the other items are still checked.
	rejected error
}

// recordBatchRow is hashed without omitempty: clearing a member list or a
// schedule must not look like leaving it unchanged.
type recordBatchRow struct {
	ID          string
	Revision    workitembiz.WorkItemRevision
	Title       *string
	Values      map[string]json.RawMessage
	AssigneeIDs []string
	Schedule    *Schedule
}

// Import chunks use each locked target at most once. Other batch writes reload it.
type recordBatchState struct {
	records       map[string]workitembiz.Record
	actions       map[string]recordActionAccess
	revisions     map[string]workitembiz.WorkItemRevision
	importMembers map[string]bool
}

func (access recordAccess) forBatchCheck(ctx context.Context, recordIDs []string) (recordAccess, error) {
	return access.forBatchRead(ctx, recordIDs, authzsql.Active)
}

func (access recordAccess) forBatchRead(ctx context.Context, recordIDs []string, lifecycle authzsql.Lifecycle) (recordAccess, error) {
	ids := slices.DeleteFunc(slices.Clone(recordIDs), func(id string) bool { return !workitembiz.ValidWorkItemID(id) })
	revisions, err := access.loadWorkItemRevisions(ctx, ids, lifecycle)
	if err != nil {
		return recordAccess{}, err
	}
	return access.loadBatchRows(ctx, ids, lifecycle, revisions)
}

func (access recordAccess) loadBatchRows(ctx context.Context, ids []string, lifecycle authzsql.Lifecycle, revisions map[string]workitembiz.WorkItemRevision) (recordAccess, error) {
	state := &recordBatchState{revisions: revisions, records: make(map[string]workitembiz.Record, len(ids)),
		actions: make(map[string]recordActionAccess, len(ids))}
	var flows map[string]recordFlowSnapshot
	if access.actionRead != nil {
		flows = access.actionRead.flows
		ids = slices.Collect(maps.Keys(revisions))
	}
	rows, err := access.tx.QueryContext(ctx, recordQuery+` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[]) AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), lifecycle), access.actor.TenantID(), access.projectID, ids)
	records, err := scanRows(rows, err, func(row scanner) (workitembiz.Record, error) {
		return scanRecordFlow(row, flows)
	})
	if err != nil {
		return recordAccess{}, err
	}
	for _, record := range records {
		state.records[record.ID] = record
	}
	if !access.admin {
		if state.actions, err = access.loadRecordActions(ctx, ids); err != nil {
			return recordAccess{}, err
		}
	}
	access.checking = state
	return access, nil
}

func (access recordAccess) fullRecord(ctx context.Context, recordID string) (workitembiz.Record, error) {
	if access.checking == nil {
		return findFullRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	}
	record, found := access.checking.records[recordID]
	if !found {
		return workitembiz.Record{}, invisibleRecord()
	}
	return record, nil
}

func (plan recordBatchUpdatePlan) recordIDs() []string {
	ids := make([]string, 0, len(plan.items))
	for _, item := range plan.items {
		ids = append(ids, item.id)
	}
	return ids
}

func (plan recordBatchUpdatePlan) newAttachmentClaims() map[string]string {
	if plan.operation == recordBatchTransitionOperation {
		return make(map[string]string)
	}
	return nil
}

func prepareRecordBatchUpdate(actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchUpdateInput) (recordBatchUpdatePlan, error) {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateRows {
		return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "须提供有效的配置修订号和 1 至 500 条工作项")
	}
	shared := workitembiz.RecordBatchUpdateItem{Values: input.Values, AssigneeIDs: input.AssigneeIDs, Schedule: input.Schedule}
	rows := slices.Clone(input.Items)
	slices.SortFunc(rows, func(a, b workitembiz.RecordBatchUpdateItem) int { return strings.Compare(a.ID, b.ID) })
	for i, row := range rows {
		if !row.Revision.Valid() || !workitembiz.ConfigIdentifier.MatchString(row.ID) || (i != 0 && rows[i-1].ID == row.ID) {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "工作项标识须有效且不重复，须提供有效的工作项修订号")
		}
		if row.Changed() == shared.Changed() {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "请为全部工作项提交相同的变更，或为每条工作项分别提交至少一项变更")
		}
		if err := checkRecordBatchFieldIDs(row.Values); err != nil {
			return recordBatchUpdatePlan{}, err
		}
	}
	if err := checkRecordBatchFieldIDs(shared.Values); err != nil {
		return recordBatchUpdatePlan{}, err
	}
	entries := make([]recordBatchUpdateEntry, 0, len(rows))
	// The two explicit presence cases distinguish clearing from omission in the hash.
	payload := struct {
		TenantID, ProjectID, MemberID, InstallationID string
		ConfigRevision                                int64
		Items                                         []WorkItemBatchItem
		Values                                        map[string]json.RawMessage
		AssigneeIDs                                   []string
		Schedule                                      *Schedule
		ScheduleProvided                              bool
		Rows                                          []recordBatchRow `json:",omitempty"`
	}{TenantID: actor.TenantID(), ProjectID: projectID, MemberID: actor.MemberID(), InstallationID: actor.InstallationID(),
		ConfigRevision: input.ExpectedConfigRevision}
	if shared.Changed() {
		update, err := normalizeRecordBatchChanges(actor, input.ExpectedConfigRevision, shared)
		if err != nil {
			return recordBatchUpdatePlan{}, err
		}
		for _, row := range rows {
			update.workItemRevision = row.Revision
			entries = append(entries, recordBatchUpdateEntry{id: row.ID, update: update, changes: shared})
			payload.Items = append(payload.Items, WorkItemBatchItem{ID: row.ID, Revision: row.Revision})
		}
		payload.Values, payload.AssigneeIDs, payload.Schedule = update.Values, update.AssigneeIDs, update.Schedule
		payload.ScheduleProvided = update.scheduleProvided
	} else {
		for _, row := range rows {
			update, err := normalizeRecordBatchChanges(actor, input.ExpectedConfigRevision, row)
			var domain *errs.Error
			if err != nil && (!errors.As(err, &domain) || domain.Status != http.StatusBadRequest) {
				return recordBatchUpdatePlan{}, err
			}
			update.workItemRevision = row.Revision
			entries = append(entries, recordBatchUpdateEntry{id: row.ID, update: update, changes: row, rejected: err})
			payload.Rows = append(payload.Rows, recordBatchRow(row))
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return recordBatchUpdatePlan{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return recordBatchUpdatePlan{items: entries, configRevision: input.ExpectedConfigRevision,
		operation: recordBatchUpdateOperation, digest: sha256.Sum256(raw)}, nil
}

// checkRecordBatchFieldIDs rejects the whole request, because these mistakes come
// from the client and not from a cell.
func checkRecordBatchFieldIDs(values map[string]json.RawMessage) error {
	if len(values) > 80 {
		return invalid("invalid_record_batch_update", "每条工作项最多修改 80 个自定义字段")
	}
	for id := range values {
		if !workitembiz.ConfigIdentifier.MatchString(id) {
			return invalid("invalid_fields", "字段标识无效")
		}
	}
	return nil
}

func normalizeRecordBatchChanges(actor workitembiz.Actor, configRevision int64, changes workitembiz.RecordBatchUpdateItem) (recordUpdate, error) {
	if len(changes.Values) == 0 {
		changes.Values = nil
	}
	update, err := normalizeRecordUpdateInput(actor, workitemtx.UpdateRecordTxInput{
		ExpectedConfigRevision: &configRevision,
		Title:                  changes.Title,
		Values:                 changes.Values,
		AssigneeIDs:            changes.AssigneeIDs,
		Schedule:               changes.Schedule,
	}, true)
	update.batch = true
	return update, err
}

// PreviewRecordBatchUpdate dry-runs a batch field, assignee, and schedule update.
func (s *Service) PreviewRecordBatchUpdate(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchUpdateInput) (workitembiz.RecordBatchUpdatePreview, error) {
	plan, err := prepareRecordBatchUpdate(actor, projectID, input)
	if err != nil {
		return workitembiz.RecordBatchUpdatePreview{}, err
	}
	return s.previewRecordBatchUpdate(ctx, actor, projectID, plan)
}

func (s *Service) previewRecordBatchUpdate(ctx context.Context, actor workitembiz.Actor, projectID string, plan recordBatchUpdatePlan) (workitembiz.RecordBatchUpdatePreview, error) {
	var preview workitembiz.RecordBatchUpdatePreview
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
				return err
			}
		}
		if revision != plan.configRevision {
			return staleRecordBatchConfig()
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)
		preview = workitembiz.RecordBatchUpdatePreview{ConfigRevision: revision, CanApply: true, Items: make([]RecordBatchUpdatePreviewItem, 0, len(plan.items))}
		if plan.placement != nil {
			if err := access.requirePlacement(ctx, *plan.placement); err != nil {
				return err
			}
		}
		access, err = access.forBatchCheck(ctx, plan.recordIDs())
		if err != nil {
			return err
		}
		attachmentClaims := plan.newAttachmentClaims()
		for _, row := range plan.items {
			item := RecordBatchUpdatePreviewItem{ID: row.id, Allowed: true}
			record, err := s.checkRecordBatchRow(ctx, access, revision, row, attachmentClaims)
			if err != nil {
				var domain *errs.Error
				if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
					return err
				}
				item.Allowed, item.Code, item.Message = false, domain.Code, domain.Message
				preview.CanApply = false
				// Other rejections concern the item as a whole, such as its
				// visibility, its revision, or the permission to change it.
				if domain.Status == http.StatusBadRequest || domain.Code == "field_write_forbidden" {
					item.FieldErrors, err = access.recordBatchFieldErrors(ctx, revision, row)
					if err != nil {
						return err
					}
					if len(item.FieldErrors) == 0 && (domain.Code == "form_field_hidden" || domain.Code == "form_field_read_only") {
						// Batch transitions carry fields in TransitionValues instead of row.changes.Values.
						details, _ := domain.Details.(map[string]any)
						ids, _ := details["fieldIds"].([]string)
						for _, id := range ids {
							item.FieldErrors = append(item.FieldErrors, workitembiz.RecordBatchFieldError{FieldID: id, Code: domain.Code, Message: domain.Message})
						}
					}
				}
			} else {
				item.WillArchive = record.ArchivedAt != nil
			}
			preview.Items = append(preview.Items, item)
		}
		if preview.CanApply {
			preview.PreviewHash = hex.EncodeToString(plan.digest[:])
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordBatchUpdatePreview{}, err
	}
	return preview, nil
}

// checkRecordBatchRow dry-runs one item against the state before the batch.
func (s *Service) checkRecordBatchRow(ctx context.Context, access recordAccess, configRevision int64, row recordBatchUpdateEntry, attachmentClaims map[string]string) (workitembiz.Record, error) {
	if row.rejected != nil {
		if err := access.requireBatchUpdateAccess(ctx, row.id); err != nil {
			return workitembiz.Record{}, err
		}
		if err := access.requireWorkItemRevision(ctx, row.id, row.update.workItemRevision); err != nil {
			return workitembiz.Record{}, err
		}
		return workitembiz.Record{}, row.rejected
	}
	update := row.update
	update.batchTransitionAttachmentClaims = attachmentClaims
	return s.updateRecordInTransaction(ctx, access, configRevision, row.id, update, true)
}

// Invalid or empty rows require the same access as a real edit.
func (access recordAccess) requireBatchUpdateAccess(ctx context.Context, id string) error {
	if err := access.requireVisible(ctx, id); err != nil {
		return err
	}
	record, err := access.fullRecord(ctx, id)
	if err != nil {
		return err
	}
	return access.requireBatchUpdateActions(ctx, record)
}

func (access recordAccess) requireBatchUpdateActions(ctx context.Context, record workitembiz.Record) error {
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	for _, rule := range []*configmodel.WorkItemActionRule{action.policy.BatchUpdate, action.policy.Update} {
		if err := action.require(ctx, access, record, rule, access.writing); err != nil {
			return err
		}
	}
	return requireRecordMutable(record)
}

// recordBatchFieldErrors names the changes of a rejected item that fail on their
// own, so that a grid can mark each cell. It returns none when only the
// combination fails, for example because an unsubmitted required field is empty.
func (access recordAccess) recordBatchFieldErrors(ctx context.Context, configRevision int64, row recordBatchUpdateEntry) ([]workitembiz.RecordBatchFieldError, error) {
	var result []workitembiz.RecordBatchFieldError
	report := func(fieldID, property string, err error) error {
		code, message, err := rejectionReason(err)
		if code != "" {
			result = append(result, workitembiz.RecordBatchFieldError{FieldID: fieldID, Property: property, Code: code, Message: message})
		}
		return err
	}
	tenantID := access.actor.TenantID()
	if row.changes.Title != nil {
		_, err := workitemmodel.NormalizeTitle(*row.changes.Title)
		if err := report("", "title", err); err != nil {
			return nil, err
		}
	}
	if row.changes.AssigneeIDs != nil {
		assignees, err := workitemmodel.NormalizeAssignees(row.changes.AssigneeIDs)
		if err == nil {
			err = validateAssignees(ctx, access.tx, tenantID, access.projectID, assignees)
		}
		if err := report("", "assignees", err); err != nil {
			return nil, err
		}
	}
	if row.changes.Schedule != nil {
		_, err := normalizeSchedule(row.changes.Schedule)
		if err := report("", "schedule", err); err != nil {
			return nil, err
		}
	}
	if len(row.changes.Values) == 0 {
		return result, nil
	}
	record, err := access.fullRecord(ctx, row.id)
	if err != nil {
		return nil, err
	}
	definition, err := access.projectDefinitions.load(ctx, access.tx, tenantID, access.projectID, configRevision)
	if err != nil {
		return nil, err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return nil, err
	}
	fields := projectTypeFields(definition, kind)
	var detailFields map[string]configmodel.ProjectFormField
	var merged map[string]json.RawMessage
	if hasDetailFieldConditions(definition, kind.ID) {
		formID, err := readFullRecordDetailFormID(ctx, access.tx, tenantID, access.projectID, kind, access.memberID(), record)
		if err != nil {
			return nil, err
		}
		if detail := definitionRecordForm(definition, formID); workitemmodel.HasRecordFormEditRules(detail) {
			detailFields = indexBy(detail.Fields, func(field configmodel.ProjectFormField) string { return field.FieldID })
			merged = workitemmodel.RecordFormEditValues(fields, nil, record.Values, row.changes.Values, nil)
			for id := range workitemmodel.HiddenRecordFormFields(detail, merged) {
				field := fields[id]
				field.Required = false
				fields[id] = field
			}
		}
	}
	// One query answers for all cells. The access keeps the policies that it read.
	if _, err := access.fieldPoliciesFor(ctx, record.TypeID, mapKeys(row.changes.Values)); err != nil {
		return nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(row.changes.Values)) {
		if err := report(id, "", access.checkRecordBatchField(ctx, record, fields, detailFields, merged, id, row.changes.Values[id])); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (access recordAccess) checkRecordBatchField(ctx context.Context, record workitembiz.Record, fields map[string]configmodel.Field,
	detailFields map[string]configmodel.ProjectFormField, merged map[string]json.RawMessage, id string, value json.RawMessage,
) error {
	if err := access.checkFieldWrites(ctx, record, map[string]json.RawMessage{id: value}); err != nil {
		return err
	}
	if formField, ok := detailFields[id]; ok {
		if err := workitemmodel.ValidateRecordFormFieldWrite(formField, record.Values[id], value, merged); err != nil {
			return err
		}
	}
	field, exists := fields[id]
	if !exists {
		return unknownRecordField()
	}
	if err := validateRecordFieldValueChange(field, record.Values[id], value); err != nil {
		return err
	}
	if field.Kind == attachmentFieldKind && !jsonValuesEqual(record.Values[id], value) {
		record.Values = map[string]json.RawMessage{id: value}
		return access.checkBatchAttachmentChanges(ctx, record, []string{id})
	}
	members := make(map[string]struct{})
	collectNewFieldMembers(members, field, record.Values[id], value)
	return validateNewFieldMembers(ctx, access.tx, access.actor.TenantID(), access.projectID, members)
}

// ApplyRecordBatchUpdate applies a previewed batch update.
func (s *Service) ApplyRecordBatchUpdate(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchUpdateInput) (workitembiz.WorkItemBatchResult, error) {
	plan, err := prepareRecordBatchUpdate(actor, projectID, input)
	if err != nil {
		return workitembiz.WorkItemBatchResult{}, err
	}
	return s.applyRecordBatchUpdate(ctx, actor, projectID, plan, input.PreviewHash, input.IdempotencyKey)
}

func (s *Service) applyRecordBatchUpdate(ctx context.Context, actor workitembiz.Actor, projectID string, plan recordBatchUpdatePlan, previewHash, idempotencyKey string) (workitembiz.WorkItemBatchResult, error) {
	if previewHash != hex.EncodeToString(plan.digest[:]) {
		return workitembiz.WorkItemBatchResult{}, conflict("invalid_record_batch_preview", "批量修改内容或修订号已变化，请重新预检")
	}
	if idempotencyKey != "" && !workitembiz.ConfigIdentifier.MatchString(idempotencyKey) {
		return workitembiz.WorkItemBatchResult{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	receiptScope := workitemmodel.NewIdempotencyReceiptScope(actor, projectID, plan.operation, idempotencyKey)
	var result workitembiz.WorkItemBatchResult
	guardTenant := plan.operation == recordBatchTransitionOperation && !actor.IsApplication()
	err := s.writeProjectWithTenantGuard(ctx, actor, projectID, applicationScopeWorkItemsWrite, guardTenant, func(tx *sql.Tx, revision int64) error {
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, true); err != nil {
				return err
			}
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if idempotencyKey != "" {
			replayed, err := access.replayWorkItemBatch(ctx, receiptScope, plan.digest, &result)
			if err != nil || replayed {
				return err
			}
		}
		if revision != plan.configRevision {
			return staleRecordBatchConfig()
		}
		// An earlier row must not grant access to a later row selected by a stale or
		// untrusted confirmation. Check all rows on the original project graph first.
		access.projectDefinitions = make(recordProjectDefinitions)
		checking, err := access.forBatchCheck(ctx, plan.recordIDs())
		if err != nil {
			return err
		}
		attachmentClaims := plan.newAttachmentClaims()
		for _, row := range plan.items {
			if _, err := s.checkRecordBatchRow(ctx, checking, revision, row, attachmentClaims); err != nil {
				return err
			}
		}
		archivedIDs, err := s.writeRecordBatchRows(ctx, access, plan)
		if err != nil {
			return err
		}
		if plan.placement != nil {
			if err := access.placeRecords(ctx, plan.placed, *plan.placement); err != nil {
				return err
			}
		}
		// A later row can change the audience or contents of an earlier row.
		lifecycle := authzsql.Active
		if plan.operation == recordBatchTransitionOperation {
			lifecycle = authzsql.NotDeleted
		}
		items, err := access.workItemBatchRevisions(ctx, plan.recordIDs(), lifecycle)
		if err != nil {
			return err
		}
		result = workitembiz.WorkItemBatchResult{ConfigRevision: revision, Items: items}
		if idempotencyKey != "" {
			return saveIdempotencyReceipt(ctx, tx, receiptScope, plan.digest,
				recordBatchUpdateReceipt{WorkItemBatchResult: result, ArchivedIDs: archivedIDs})
		}
		return nil
	})
	if err != nil {
		return workitembiz.WorkItemBatchResult{}, err
	}
	return result, nil
}

type recordBatchDates struct {
	automationtx.Writer
	ids []string
}

func (batch *recordBatchDates) RefreshRecordDatesTx(_ context.Context, _ *sql.Tx, _, _ string, ids ...string) error {
	batch.ids = append(batch.ids, ids...)
	return nil
}

type recordBatchTexts struct {
	searchtx.Writer
	changes []searchmodel.RecordTextInput
}

func (batch *recordBatchTexts) SyncRecordTexts(_ context.Context, _ *sql.Tx, _, _ string, changes ...searchmodel.RecordTextInput) error {
	for _, change := range changes {
		// Avoid retaining every unchanged field until the last row.
		values := make(map[string]json.RawMessage, len(change.FieldIDs))
		for _, id := range change.FieldIDs {
			if value, ok := change.Values[id]; ok {
				values[id] = value
			}
		}
		change.Values = values
		batch.changes = append(batch.changes, change)
	}
	return nil
}

// Field updates never read these projections under the project write lock.
// Transitions can cause other mutations and keep their immediate writers.
func (s *Service) writeRecordBatchRows(ctx context.Context, access recordAccess, plan recordBatchUpdatePlan) ([]string, error) {
	writes := *s
	var dates recordBatchDates
	var texts recordBatchTexts
	if plan.operation == recordBatchUpdateOperation && len(plan.items) > 1 {
		if dates.Writer = s.recordWrites.AutomationDates; dates.Writer != nil {
			writes.recordWrites.AutomationDates = &dates
		}
		if texts.Writer = s.searchDocuments(ctx); texts.Writer != nil {
			writes.searchWriter = &texts
		}
	}
	var archivedIDs []string
	for _, row := range plan.items {
		updated, err := writes.updateRecordInTransaction(ctx, access, plan.configRevision, row.id, row.update, false)
		if err != nil {
			return nil, err
		}
		if updated.ArchivedAt != nil {
			archivedIDs = append(archivedIDs, row.id)
		}
	}
	if len(dates.ids) > 0 {
		if err := dates.Writer.RefreshRecordDatesTx(ctx, access.tx, access.actor.TenantID(), access.projectID, dates.ids...); err != nil {
			return nil, err
		}
	}
	if len(texts.changes) > 0 {
		if err := texts.Writer.SyncRecordTexts(ctx, access.tx, access.actor.TenantID(), access.projectID, texts.changes...); err != nil {
			return nil, err
		}
	}
	return archivedIDs, nil
}

func staleRecordBatchConfig() error {
	return conflict("stale_config_revision", "项目配置已更新，请刷新后重新预检")
}

// Upload claims belong to a single record and field, so a shared batch patch
// permits clearing attachments but cannot claim the same upload for several rows.
func (access recordAccess) checkBatchAttachmentChanges(ctx context.Context, record workitembiz.Record, changedIDs []string) error {
	// Attachments are lists, so other values need no lookup of the field.
	changedIDs = slices.DeleteFunc(slices.Clone(changedIDs), func(id string) bool {
		return !strings.HasPrefix(strings.TrimSpace(string(record.Values[id])), "[")
	})
	if len(changedIDs) == 0 {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT id FROM field_defs WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3
		AND kind = $4 AND id = ANY($5::text[])`, access.actor.TenantID(), access.projectID, record.TypeID, attachmentFieldKind, changedIDs)
	fields, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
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

type recordBatchUpdateReceipt struct {
	workitembiz.WorkItemBatchResult
	ArchivedIDs []string `json:"archivedIds,omitempty"`
}

func (access recordAccess) replayWorkItemBatch(ctx context.Context, scope workitemmodel.IdempotencyReceiptScope, digest [sha256.Size]byte,
	result *workitembiz.WorkItemBatchResult,
) (bool, error) {
	accepted, err := lookupIdempotencyReceipt(ctx, access.tx, scope)
	if err != nil || accepted == nil {
		return false, err
	}
	var receipt recordBatchUpdateReceipt
	if err := json.Unmarshal(accepted.Response, &receipt); err != nil {
		return false, err
	}
	*result = receipt.WorkItemBatchResult
	// The transition already ran. Recheck the current row and action policy
	// without asking whether the already-applied transition can run again.
	for _, item := range result.Items {
		if err := access.requireRecordVisibility(ctx, item.ID, scope.Operation != recordBatchTransitionOperation); err != nil {
			return false, err
		}
		record, err := findFullRecordIncludingArchived(ctx, access.tx, access.actor.TenantID(), access.projectID, item.ID)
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
		if scope.Operation == recordBatchTransitionOperation {
			rule = action.policy.Transition
		}
		if err := action.require(ctx, access, record, rule, access.writing); err != nil {
			return false, err
		}
		if slices.Contains(receipt.ArchivedIDs, item.ID) {
			if err := action.requireArchive(ctx, access, record); err != nil {
				return false, err
			}
		}
	}
	if err := accepted.RequireHash(digest, idempotencyConflictMessage); err != nil {
		return false, err
	}
	return true, nil
}
