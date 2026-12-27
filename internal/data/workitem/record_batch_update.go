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

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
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
	changes     workitembiz.RecordBatchUpdateItem
	rejected    error
	proposed    workitembiz.Record
	sprint      *batchSprintMove
	sprintError error
}

func (row recordBatchUpdateEntry) sprintOnly() bool {
	c := row.changes
	return c.SprintID.Changed() && c.Values == nil && c.AssigneeIDs == nil && c.Schedule == nil && c.Title == nil
}

// All direct edits are resolved against the same authorized project snapshot.
type recordBatchState struct {
	records       map[string]workitembiz.Record
	actions       map[string]recordActionAccess
	revisions     map[string]workitembiz.WorkItemRevision
	importMembers map[string]bool
	edits         *batchEdits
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
	state := &recordBatchState{revisions: revisions, records: make(map[string]workitembiz.Record, len(ids)),
		actions: make(map[string]recordActionAccess, len(ids))}
	rows, err := access.tx.QueryContext(ctx, recordQuery+` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[]) AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), lifecycle), access.actor.TenantID(), access.projectID, ids)
	records, err := scanRows(rows, err, scanFullRecord)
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
	shared := input.SharedChanges()
	if err := shared.ValidateChanges(); err != nil {
		return recordBatchUpdatePlan{}, err
	}
	rows := slices.Clone(input.Items)
	slices.SortFunc(rows, func(a, b workitembiz.RecordBatchUpdateItem) int { return strings.Compare(a.ID, b.ID) })
	entries := make([]recordBatchUpdateEntry, 0, len(rows))
	for i, row := range rows {
		if !row.Revision.Valid() || !workitembiz.ValidWorkItemID(row.ID) || (i != 0 && rows[i-1].ID == row.ID) {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "工作项标识须有效且不重复，须提供有效的工作项修订号")
		}
		if row.Changed() == shared.Changed() {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_update", "请为全部工作项提交相同的变更，或为每条工作项分别提交至少一项变更")
		}
		changes := row
		if shared.Changed() {
			changes = shared
		} else if err := row.ValidateChanges(); err != nil {
			return recordBatchUpdatePlan{}, err
		}
		if actor.IsApplication() && (changes.AssigneeIDs != nil || changes.SprintID.Changed()) {
			return recordBatchUpdatePlan{}, applicationOperationForbidden()
		}
		entries = append(entries, recordBatchUpdateEntry{id: row.ID, changes: changes, update: recordUpdate{workItemRevision: row.Revision}})
	}
	if shared.Schedule != nil {
		if _, err := normalizeSchedule(shared.Schedule); err != nil {
			return recordBatchUpdatePlan{}, err
		}
	}
	// Hash the operations themselves, before resolving them against any snapshot.
	input.Items, input.PreviewHash = rows, ""
	raw, err := json.Marshal(struct {
		Operation, TenantID, ProjectID, MemberID, InstallationID string
		Input                                                    workitembiz.RecordBatchUpdateInput
	}{recordBatchUpdateOperation, actor.TenantID(), projectID, actor.MemberID(), actor.InstallationID(), input})
	if err != nil {
		return recordBatchUpdatePlan{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return recordBatchUpdatePlan{items: entries, configRevision: input.ExpectedConfigRevision, operation: recordBatchUpdateOperation, digest: sha256.Sum256(raw)}, nil
}

// Resolve list edits only after authorizing the original record and checking
// the caller's revision. The write pass uses exactly these replacements.
func (row *recordBatchUpdateEntry) resolve(ctx context.Context, access recordAccess, revision int64) error {
	if err := access.requireBatchUpdateAccess(ctx, row.id); err != nil {
		return err
	}
	before := access.checking.records[row.id]
	changes := row.changes
	var values map[string]json.RawMessage
	if changes.Values != nil {
		values = make(map[string]json.RawMessage, len(changes.Values))
		for id := range changes.Values {
			values[id] = nil
		}
		if err := access.checkFieldWrites(ctx, before, values); err != nil {
			return err
		}
	}
	if err := access.requireWorkItemRevision(ctx, row.id, row.update.workItemRevision); err != nil {
		return err
	}
	if row.sprintOnly() {
		return nil
	}
	fields := access.checking.edits.fields[before.TypeID]
	for _, id := range slices.Sorted(maps.Keys(changes.Values)) {
		field, ok := fields[id]
		if !ok {
			return unknownRecordField()
		}
		value, err := changes.Values[id].Resolve(field, before.Values[id])
		if err != nil {
			return err
		}
		values[id] = value
	}
	assignees, err := changes.AssigneeIDs.Resolve(before.AssigneeIDs)
	if err != nil {
		return err
	}
	update, err := normalizeRecordUpdateInput(access.actor, workitemtx.UpdateRecordTxInput{
		ExpectedConfigRevision: &revision, WorkItemRevision: row.update.workItemRevision,
		Title: changes.Title, Values: values, AssigneeIDs: assignees, Schedule: changes.Schedule,
	}, true)
	if err != nil {
		return err
	}
	update.batch = true
	if row.sprint != nil && row.sprint.removed != nil {
		update.removedDeliverableLinks = []workitembiz.Link{row.sprint.removed.Link}
	}
	row.update = update
	return nil
}

// PreviewRecordBatchUpdate checks the proposed edits and sprint memberships under one snapshot.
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
		access, err = s.checkBatch(ctx, access, plan)
		if err != nil {
			return err
		}
		for _, row := range plan.items {
			item := RecordBatchUpdatePreviewItem{ID: row.id, Allowed: true}
			err := row.rejected
			if err != nil {
				var domain *errs.Error
				if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
					return err
				}
				item.Allowed, item.Code, item.Message = false, domain.Code, domain.Message
				preview.CanApply = false
				// Other rejections concern the item as a whole, such as its
				// visibility, its revision, or the permission to change it.
				if row.sprintError != nil {
					item.FieldErrors = []workitembiz.RecordBatchFieldError{{Property: "sprint", Code: domain.Code, Message: domain.Message}}
				} else if domain.Status == http.StatusBadRequest || domain.Code == "field_write_forbidden" {
					item.FieldErrors, err = access.recordBatchFieldErrors(ctx, revision, row)
					if err != nil {
						return err
					}
					if len(item.FieldErrors) == 0 && (domain.Code == "form_field_hidden" || domain.Code == "form_field_read_only") {
						// The transition form can also reject answers by field ID.
						details, _ := domain.Details.(map[string]any)
						ids, _ := details["fieldIds"].([]string)
						for _, id := range ids {
							item.FieldErrors = append(item.FieldErrors, workitembiz.RecordBatchFieldError{FieldID: id, Code: domain.Code, Message: domain.Message})
						}
					}
				}
			} else {
				item.WillArchive = row.proposed.ArchivedAt != nil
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
	record := access.checking.records[row.id]
	if row.changes.Title != nil {
		_, err := workitemmodel.NormalizeTitle(*row.changes.Title)
		if err := report("", "title", err); err != nil {
			return nil, err
		}
	}
	if row.changes.AssigneeIDs != nil {
		assignees, err := row.changes.AssigneeIDs.Resolve(record.AssigneeIDs)
		if err == nil {
			err = access.checking.edits.checkAssignees(assignees)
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
	definition, err := access.projectDefinitions.load(ctx, access.tx, tenantID, access.projectID, configRevision)
	if err != nil {
		return nil, err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return nil, err
	}
	fields := projectTypeFields(definition, kind)
	values := make(map[string]json.RawMessage, len(row.changes.Values))
	fieldErrors := make(map[string]error)
	for id, change := range row.changes.Values {
		field, exists := fields[id]
		if !exists {
			fieldErrors[id] = unknownRecordField()
			continue
		}
		values[id], fieldErrors[id] = change.Resolve(field, record.Values[id])
		if fieldErrors[id] != nil {
			delete(values, id)
		}
	}
	var detailFields map[string]configmodel.ProjectFormField
	var merged map[string]json.RawMessage
	if hasDetailFieldConditions(definition, kind.ID) {
		formID := workitemmodel.SelectedDetailFormID(kind, access.memberID(), record.RoleAssignments, access.checking.edits.routing[record.ID])
		if detail := definitionRecordForm(definition, formID); workitemmodel.HasRecordFormEditRules(detail) {
			detailFields = indexBy(detail.Fields, func(field configmodel.ProjectFormField) string { return field.FieldID })
			merged = workitemmodel.RecordFormEditValues(fields, nil, record.Values, values, nil)
			for id := range workitemmodel.HiddenRecordFormFields(detail, merged) {
				field := fields[id]
				field.Required = false
				fields[id] = field
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(row.changes.Values)) {
		if err := report(id, "", access.checkRecordBatchField(ctx, record, fields, detailFields, merged, id, values[id], fieldErrors[id])); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (access recordAccess) checkRecordBatchField(ctx context.Context, record workitembiz.Record, fields map[string]configmodel.Field,
	detailFields map[string]configmodel.ProjectFormField, merged map[string]json.RawMessage, id string, value json.RawMessage, resolveErr error,
) error {
	if err := access.checkFieldWrites(ctx, record, map[string]json.RawMessage{id: value}); err != nil {
		return err
	}
	if resolveErr != nil {
		return resolveErr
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
	members := make(map[string]struct{})
	collectNewFieldMembers(members, field, record.Values[id], value)
	return access.checking.edits.checkMembers(members)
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
			replayed, err := s.replayWorkItemBatch(ctx, access, revision, receiptScope, plan, &result)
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
		access, err = s.checkBatch(ctx, access, plan)
		if err != nil {
			return err
		}
		for _, row := range plan.items {
			if row.rejected != nil {
				return row.rejected
			}
		}
		archivedIDs, err := s.writeRecordBatchRows(ctx, access, plan)
		if err != nil {
			return err
		}
		access.checking = nil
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
			receipt := recordBatchUpdateReceipt{WorkItemBatchResult: result, ArchivedIDs: archivedIDs}
			for _, row := range plan.items {
				if row.update.Status != nil && (row.update.Values != nil || row.update.AssigneeIDs != nil) {
					receipt.EditedIDs = append(receipt.EditedIDs, row.id)
				}
				receipt.Sprints = append(receipt.Sprints, row.sprint.receipt()...)
			}
			return saveIdempotencyReceipt(ctx, tx, receiptScope, plan.digest, receipt)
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
	if len(plan.items) == 0 {
		return nil, nil
	}
	if plan.operation == recordBatchTransitionOperation {
		cfg := configengine.BuildSprintConfig(access.projectDefinitions[plan.configRevision])
		ctx = withSprintConfigContext(ctx, access.tx, access.actor.TenantID(), access.projectID, cfg)
	}
	var records, fields []string
	for _, row := range plan.items {
		for _, id := range changedRecordFields(access.checking.records[row.id].Values, row.proposed.Values) {
			if access.checking.edits.fields[row.proposed.TypeID][id].Kind == attachmentFieldKind {
				records, fields = append(records, row.id), append(fields, id)
			}
		}
	}
	if len(records) > 0 {
		bindings, err := loadRecordAttachmentBindings(ctx, access.tx, access.actor.TenantID(), access.projectID, access.actor.InstallationID(), records, fields)
		if err != nil {
			return nil, err
		}
		access.checking.edits.bindings = bindings
	}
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
	for i := range plan.items {
		row := &plan.items[i]
		if row.sprintOnly() {
			continue
		}
		updated, err := writes.updateRecordInTransaction(ctx, access, plan.configRevision, row.id, row.update, false)
		if err != nil {
			return nil, err
		}
		row.proposed = updated
		if updated.ArchivedAt != nil {
			archivedIDs = append(archivedIDs, row.id)
		}
	}
	if err := s.writeBatchSprints(ctx, access, plan); err != nil {
		return nil, err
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
	ArchivedIDs []string        `json:"archivedIds,omitempty"`
	EditedIDs   []string        `json:"editedIds,omitempty"`
	Sprints     []sprintReceipt `json:"sprints,omitempty"`
}

func (s *Service) replayWorkItemBatch(ctx context.Context, access recordAccess, revision int64, scope workitemmodel.IdempotencyReceiptScope, plan recordBatchUpdatePlan,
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
	var ids []string
	for _, edge := range receipt.Sprints {
		ids = append(ids, edge.SourceID, edge.TargetID)
	}
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if err := access.lockBatchRecords(ctx, ids); err != nil {
		return false, err
	}
	lifecycle := authzsql.Active
	if scope.Operation == recordBatchTransitionOperation {
		lifecycle = authzsql.NotDeleted
	}
	access, err = access.forBatchRead(ctx, ids, lifecycle)
	if err != nil {
		return false, err
	}
	access.checking.edits = &batchEdits{}
	for _, id := range ids {
		if _, ok := access.checking.revisions[id]; !ok {
			return false, invisibleRecord()
		}
	}
	if err := s.checkSprintReplay(ctx, access, revision, receipt.Sprints); err != nil {
		return false, err
	}
	// The transition already ran. Recheck the current row and action policy
	// without asking whether the already-applied transition can run again.
	for _, item := range result.Items {
		record := access.checking.records[item.ID]
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return false, err
		}
		if err := action.require(ctx, access, record, action.policy.BatchUpdate, access.writing); err != nil {
			return false, err
		}
		rule := action.policy.Update
		if scope.Operation == recordBatchTransitionOperation {
			if slices.Contains(receipt.EditedIDs, item.ID) {
				if err := action.require(ctx, access, record, action.policy.Update, access.writing); err != nil {
					return false, err
				}
			}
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
	if err := accepted.RequireHash(plan.digest, idempotencyConflictMessage); err != nil {
		return false, err
	}
	if err := access.loadBatchFieldPolicies(ctx, plan); err != nil {
		return false, err
	}
	for _, row := range plan.items {
		record := access.checking.records[row.id]
		fields := make(map[string]json.RawMessage)
		for id := range row.changes.Values {
			fields[id] = nil
		}
		maps.Copy(fields, row.update.Values)
		maps.Copy(fields, row.update.TransitionValues)
		if err := access.checkFieldWrites(ctx, record, fields); err != nil {
			return false, err
		}
	}
	return true, nil
}
