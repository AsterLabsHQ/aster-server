package planning

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"reflect"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const maxPlanDeliverableSlots = 40

func validPlanDeliverableRelation(port configmodel.ProjectPlanDeliverableRelation) bool {
	return configIdentifier.MatchString(port.RelationID) && (port.Direction == recordLinkOutbound || port.Direction == recordLinkInbound)
}

func invalidRecordPlanDeliverables() error {
	return planningbiz.Invalid("invalid_record_plan_deliverables", "请选择当前活动配置的交付物字段或工作项关系")
}

func normalizeRecordPlanDraftDeliverables(value *planningbiz.RecordPlanDraftDeliverables) (*planningbiz.RecordPlanDraftDeliverables, error) {
	if value == nil {
		return nil, nil
	}
	if len(value.Fields)+len(value.Links) == 0 || len(value.Fields)+len(value.Links) > maxPlanDeliverableSlots {
		return nil, invalidRecordPlanDeliverables()
	}
	result := &planningbiz.RecordPlanDraftDeliverables{Fields: make(map[string]json.RawMessage, len(value.Fields)), Links: slices.Clone(value.Links)}
	for id, raw := range value.Fields {
		if !configIdentifier.MatchString(id) || !workitemmodel.ValidFieldJSON(raw) || len(raw) > 1<<16 {
			return nil, invalidRecordPlanDeliverables()
		}
		result.Fields[id] = bytes.Clone(raw)
	}
	slices.SortFunc(result.Links, comparePlanDeliverableLinks)
	for i, link := range result.Links {
		if !validPlanDeliverableRelation(link.ProjectPlanDeliverableRelation) || link.TargetIDs == nil ||
			!validDefinitionIDs(link.TargetIDs, maxPlanDeliverableTargets) || i > 0 && comparePlanDeliverableLinks(result.Links[i-1], link) == 0 {
			return nil, invalidRecordPlanDeliverables()
		}
		result.Links[i].TargetIDs = slices.Clone(link.TargetIDs)
		slices.Sort(result.Links[i].TargetIDs)
	}
	return result, nil
}

func comparePlanDeliverableLinks(a, b planningbiz.RecordPlanDraftDeliverableLink) int {
	return cmp.Or(cmp.Compare(a.RelationID, b.RelationID), cmp.Compare(a.Direction, b.Direction))
}

func draftDeliverableJSONEqual(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	if bytes.Equal(a, b) {
		return true
	}
	decode := func(raw json.RawMessage) any {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		_ = decoder.Decode(&value)
		return value
	}
	return reflect.DeepEqual(decode(a), decode(b))
}

func sameRecordPlanDraftDeliverables(a, b *planningbiz.RecordPlanDraftDeliverables) bool {
	if a == nil || b == nil {
		return a == b
	}
	if len(a.Fields) != len(b.Fields) || len(a.Links) != len(b.Links) {
		return false
	}
	for id, value := range a.Fields {
		if !draftDeliverableJSONEqual(value, b.Fields[id]) {
			return false
		}
	}
	return slices.EqualFunc(a.Links, b.Links, func(a, b planningbiz.RecordPlanDraftDeliverableLink) bool {
		return comparePlanDeliverableLinks(a, b) == 0 && slices.Equal(a.TargetIDs, b.TargetIDs)
	})
}

func mergeRecordPlanDraftDeliverables(staged, base, incoming, live *planningbiz.RecordPlanDraftDeliverables) (next, nextBase *planningbiz.RecordPlanDraftDeliverables) {
	if incoming == nil || live == nil {
		return staged, base
	}
	next, nextBase = cloneDraftDeliverables(staged), cloneDraftDeliverables(base)
	for id, value := range incoming.Fields {
		before := live.Fields[id]
		if draftDeliverableJSONEqual(value, before) {
			delete(next.Fields, id)
			delete(nextBase.Fields, id)
			continue
		}
		if _, captured := nextBase.Fields[id]; !captured {
			nextBase.Fields[id] = before
		}
		next.Fields[id] = value
	}
	bySlot := draftDeliverableLinks(next.Links)
	baseBySlot := draftDeliverableLinks(nextBase.Links)
	liveBySlot := draftDeliverableLinks(live.Links)
	for _, entry := range incoming.Links {
		slot := entry.ProjectPlanDeliverableRelation
		before := liveBySlot[slot]
		if slices.Equal(entry.TargetIDs, before.TargetIDs) {
			delete(bySlot, slot)
			delete(baseBySlot, slot)
			continue
		}
		if _, captured := baseBySlot[slot]; !captured {
			baseBySlot[slot] = before
		}
		bySlot[slot] = entry
	}
	next.Links, nextBase.Links = sortedDraftDeliverableLinks(bySlot), sortedDraftDeliverableLinks(baseBySlot)
	if len(next.Fields)+len(next.Links) == 0 {
		return nil, nil
	}
	return next, nextBase
}

func cloneDraftDeliverables(value *planningbiz.RecordPlanDraftDeliverables) *planningbiz.RecordPlanDraftDeliverables {
	result := &planningbiz.RecordPlanDraftDeliverables{Fields: make(map[string]json.RawMessage)}
	if value != nil {
		for id, raw := range value.Fields {
			result.Fields[id] = raw
		}
		result.Links = slices.Clone(value.Links)
	}
	return result
}

func draftDeliverableLinks(links []planningbiz.RecordPlanDraftDeliverableLink) map[configmodel.ProjectPlanDeliverableRelation]planningbiz.RecordPlanDraftDeliverableLink {
	result := make(map[configmodel.ProjectPlanDeliverableRelation]planningbiz.RecordPlanDraftDeliverableLink, len(links))
	for _, link := range links {
		result[link.ProjectPlanDeliverableRelation] = link
	}
	return result
}

func sortedDraftDeliverableLinks(links map[configmodel.ProjectPlanDeliverableRelation]planningbiz.RecordPlanDraftDeliverableLink) []planningbiz.RecordPlanDraftDeliverableLink {
	other := make([]planningbiz.RecordPlanDraftDeliverableLink, 0, len(links))
	for _, entry := range links {
		other = append(other, entry)
	}
	slices.SortFunc(other, comparePlanDeliverableLinks)
	return other
}

func deliverableRelationLink(port configmodel.ProjectPlanDeliverableRelation, anchorID, counterpartID string) workitemmodel.Link {
	if port.Direction == recordLinkInbound {
		return workitemmodel.Link{RelationID: port.RelationID, SourceID: counterpartID, TargetID: anchorID}
	}
	return workitemmodel.Link{RelationID: port.RelationID, SourceID: anchorID, TargetID: counterpartID}
}

func fieldDefinitionAccess(field configmodel.Field) recordFieldAccess {
	return recordFieldAccess{
		id:    field.ID,
		read:  recordFieldGrant{roles: field.ReadRoleIDs, groups: field.ReadGroupIDs},
		write: recordFieldGrant{roles: field.WriteRoleIDs, groups: field.WriteGroupIDs},
	}
}

func (access planAccess) checkFieldWrites(ctx context.Context, record workitemmodel.Record, values map[string]json.RawMessage) error {
	if access.admin || len(values) == 0 {
		return nil
	}
	fields, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return err
	}
	for id := range values {
		field, exists := fields[id]
		if !exists {
			continue
		}
		allowed, err := access.allowsFieldWrite(ctx, record, field, access.writing)
		if err != nil {
			return err
		}
		if !allowed {
			return forbidden("field_write_forbidden", "当前成员无权修改此字段")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) readDraftDeliverables(ctx context.Context, row planningbiz.RecordPlanRow, requested *planningbiz.RecordPlanDraftDeliverables,
	validateDesired bool) (*planningbiz.RecordPlanDraftDeliverables, error) {
	if requested == nil {
		return nil, nil
	}
	access := draft.access
	definition, err := loadProjectDefinitionSnapshot(ctx, access.tx, access.tenantID(), access.projectID, draft.configRevision)
	if err != nil {
		return nil, err
	}
	anchor, err := loadPlanDeliverableAnchor(ctx, access, &definition, draft.root, draft.flow, row)
	if err != nil {
		if isUnavailablePlanDeliverable(err) {
			return nil, incompleteRecordPlanScheduleScope()
		}
		return nil, err
	}
	if anchor.config == nil {
		return nil, incompleteRecordPlanScheduleScope()
	}
	action, err := access.loadRecordActionAccess(ctx, anchor.record.ID)
	if err != nil {
		return nil, err
	}
	if err := action.requireUpdate(ctx, access, anchor.record, access.writing); err != nil {
		if !validateDesired && isUnavailablePlanDeliverable(err) {
			return nil, incompleteRecordPlanScheduleScope()
		}
		return nil, err
	}
	result := &planningbiz.RecordPlanDraftDeliverables{Fields: make(map[string]json.RawMessage, len(requested.Fields))}
	for id, desired := range requested.Fields {
		field, allowed := anchor.field(id)
		if !allowed {
			return nil, incompleteRecordPlanScheduleScope()
		}
		if validateDesired {
			if err := workitemmodel.ValidateRecordFieldValueChange(field, anchor.record.Values[id], desired); err != nil {
				return nil, err
			}
		}
		value := anchor.record.Values[id]
		if len(value) == 0 {
			value = json.RawMessage("null")
		}
		result.Fields[id] = value
	}
	if err := access.checkFieldWrites(ctx, anchor.record, requested.Fields); err != nil {
		if !validateDesired && isUnavailablePlanDeliverable(err) {
			return nil, incompleteRecordPlanScheduleScope()
		}
		return nil, err
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return nil, err
	}
	accessCtx := access.workItemAccess()
	for _, link := range requested.Links {
		port := link.ProjectPlanDeliverableRelation
		if _, allowed := anchor.relation(port); !allowed {
			return nil, incompleteRecordPlanScheduleScope()
		}
		targets, err := loadDraftDeliverableTargets(ctx, access, anchor.record.ID, port)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(targets))
		for _, target := range targets {
			ids = append(ids, target.ID)
		}
		for _, id := range link.TargetIDs {
			if id == anchor.record.ID {
				return nil, invalidRecordPlanDeliverables()
			}
			if _, err := pipeline.ValidateLinkTx(ctx, access.tx, accessCtx, deliverableRelationLink(port, anchor.record.ID, id), false); err != nil {
				if isUnavailablePlanDeliverable(err) {
					return nil, incompleteRecordPlanScheduleScope()
				}
				return nil, err
			}
		}
		result.Links = append(result.Links, planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: ids})
	}
	return result, nil
}

func (draft recordPlanDraftAccess) loadDeliverableTargetTitles(ctx context.Context, result *planningbiz.RecordPlanDraft) error {
	ids := make(map[string]struct{})
	for _, edit := range result.Changes {
		if edit.Deliverables == nil {
			continue
		}
		for _, link := range edit.Deliverables.Links {
			for _, id := range link.TargetIDs {
				ids[id] = struct{}{}
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	titles := make(map[string]string, len(ids))
	access := draft.access
	qRows, qErr := access.tx.QueryContext(ctx, `SELECT id,title FROM records WHERE (tenant_id,project_id) = ($1,$2) AND id=ANY($3::uuid[])
		AND archived_at IS NULL AND deleted_at IS NULL`,
		access.tenantID(), access.projectID, slices.Collect(maps.Keys(ids)))
	_, err := scanRows(qRows, qErr, func(row scanner) (struct{}, error) {
		var id, title string
		if err := row.Scan(&id, &title); err != nil {
			return struct{}{}, err
		}
		titles[id] = title
		return struct{}{}, nil
	})
	result.DeliverableTargetTitles = titles
	return err
}

func loadDraftDeliverableTargets(ctx context.Context, access planAccess, anchorID string, port configmodel.ProjectPlanDeliverableRelation) ([]crossspacemodel.RecordLinkEndpoint, error) {
	var qRows *sql.Rows
	var qErr error
	if port.Direction == recordLinkInbound {
		qRows, qErr = access.tx.QueryContext(ctx, `SELECT peer.id,peer.type_id,peer.title,peer.status,peer.revision
			FROM record_links l JOIN records peer ON (peer.tenant_id,peer.project_id,peer.id) = (l.tenant_id,l.project_id,l.source_id)
			WHERE (l.tenant_id,l.project_id,l.relation_id,l.target_id) = ($1,$2,$3,$4)
			ORDER BY peer.id LIMIT $5`, access.tenantID(), access.projectID, port.RelationID, anchorID, maxPlanDeliverableTargets+1)
	} else {
		qRows, qErr = access.tx.QueryContext(ctx, `SELECT peer.id,peer.type_id,peer.title,peer.status,peer.revision
			FROM record_links l JOIN records peer ON (peer.tenant_id,peer.project_id,peer.id) = (l.tenant_id,l.project_id,l.target_id)
			WHERE (l.tenant_id,l.project_id,l.relation_id,l.source_id) = ($1,$2,$3,$4)
			ORDER BY peer.id LIMIT $5`, access.tenantID(), access.projectID, port.RelationID, anchorID, maxPlanDeliverableTargets+1)
	}
	targets, err := scanRows(qRows, qErr, scanPlanDeliverableTarget)
	if err != nil {
		return nil, err
	}
	if len(targets) > maxPlanDeliverableTargets {
		return nil, incompleteRecordPlanScheduleScope()
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return nil, err
	}
	accessCtx := access.workItemAccess()
	for _, target := range targets {
		if _, err := pipeline.ValidateLinkTx(ctx, access.tx, accessCtx, deliverableRelationLink(port, anchorID, target.ID), false); err != nil {
			if isUnavailablePlanDeliverable(err) {
				return nil, incompleteRecordPlanScheduleScope()
			}
			return nil, err
		}
	}
	if targets == nil {
		targets = []crossspacemodel.RecordLinkEndpoint{}
	}
	return targets, nil
}

func scanPlanDeliverableTarget(row scanner) (crossspacemodel.RecordLinkEndpoint, error) {
	var target crossspacemodel.RecordLinkEndpoint
	err := row.Scan(&target.ID, &target.TypeID, &target.Title, &target.Status, &target.Revision)
	return target, err
}

func requireDistinctDraftDeliverableSlots(rows map[string]planningbiz.RecordPlanRow, edits []planningbiz.RecordPlanDraftEdit) error {
	seen := make(map[[3]string]bool)
	claim := func(key [3]string) bool {
		duplicate := seen[key]
		seen[key] = true
		return !duplicate
	}
	for _, edit := range edits {
		if edit.Deliverables == nil {
			continue
		}
		anchor := rows[edit.RowID].RecordID
		for id := range edit.Deliverables.Fields {
			if !claim([3]string{anchor, "field", id}) {
				return planningbiz.Invalid("duplicate_record_plan_deliverable", "同一工作项的交付物字段或关联只能在草稿中编辑一次")
			}
		}
		for _, link := range edit.Deliverables.Links {
			if !claim([3]string{anchor, link.Direction, link.RelationID}) {
				return planningbiz.Invalid("duplicate_record_plan_deliverable", "同一工作项的交付物字段或关联只能在草稿中编辑一次")
			}
		}
	}
	return nil
}

type draftDeliverableChanges struct {
	values          map[string]map[string]json.RawMessage
	removed         []workitemmodel.Link
	added           []workitemmodel.Link
	removedByTarget map[string][]workitemmodel.Link
}

func (draft recordPlanDraftAccess) planDraftDeliverableChanges(ctx context.Context, rows map[string]planningbiz.RecordPlanRow,
	edits []planningbiz.RecordPlanDraftEdit) (draftDeliverableChanges, error) {
	change := draftDeliverableChanges{values: make(map[string]map[string]json.RawMessage)}
	if err := requireDistinctDraftDeliverableSlots(rows, edits); err != nil {
		return change, err
	}
	type slotKey struct {
		configmodel.ProjectPlanDeliverableRelation
		anchor string
	}
	requested := make(map[slotKey][]string)
	candidates := make(map[workitemmodel.Link]bool)
	current := make(map[workitemmodel.Link]bool)
	for _, edit := range edits {
		if edit.Deliverables == nil {
			continue
		}
		row := rows[edit.RowID]
		live, err := draft.readDraftDeliverables(ctx, row, edit.Deliverables, true)
		if err != nil {
			return change, err
		}
		for id, raw := range edit.Deliverables.Fields {
			if change.values[row.RecordID] == nil {
				change.values[row.RecordID] = make(map[string]json.RawMessage)
			}
			change.values[row.RecordID][id] = raw
		}
		for _, link := range live.Links {
			for _, peerID := range link.TargetIDs {
				key := deliverableRelationLink(link.ProjectPlanDeliverableRelation, row.RecordID, peerID)
				if _, set := candidates[key]; !set {
					candidates[key] = false
				}
				current[key] = true
			}
		}
		for _, link := range edit.Deliverables.Links {
			requested[slotKey{link.ProjectPlanDeliverableRelation, row.RecordID}] = link.TargetIDs
			for _, peerID := range link.TargetIDs {
				candidates[deliverableRelationLink(link.ProjectPlanDeliverableRelation, row.RecordID, peerID)] = true
			}
		}
	}
	for link, desired := range candidates {
		source, sourceEdited := requested[slotKey{configmodel.ProjectPlanDeliverableRelation{RelationID: link.RelationID, Direction: recordLinkOutbound}, link.SourceID}]
		target, targetEdited := requested[slotKey{configmodel.ProjectPlanDeliverableRelation{RelationID: link.RelationID, Direction: recordLinkInbound}, link.TargetID}]
		if sourceEdited && targetEdited && slices.Contains(source, link.TargetID) != slices.Contains(target, link.SourceID) {
			return change, planningbiz.Invalid("conflicting_record_plan_deliverable", "同一交付物关系两端的草稿修改冲突")
		}
		if desired && !current[link] {
			change.added = append(change.added, link)
		}
		if !desired && current[link] {
			change.removed = append(change.removed, link)
		}
	}
	compare := func(a, b workitemmodel.Link) int {
		return cmp.Or(cmp.Compare(a.RelationID, b.RelationID), cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.TargetID, b.TargetID))
	}
	slices.SortFunc(change.added, compare)
	slices.SortFunc(change.removed, compare)
	change.removedByTarget = make(map[string][]workitemmodel.Link)
	for _, link := range change.removed {
		change.removedByTarget[link.TargetID] = append(change.removedByTarget[link.TargetID], link)
	}
	if err := draft.validateDraftDeliverableValues(ctx, change); err != nil {
		return change, err
	}
	return change, draft.requireDraftDeliverableCardinality(ctx, change)
}

func (draft recordPlanDraftAccess) validateDraftDeliverableValues(ctx context.Context, change draftDeliverableChanges) error {
	access := draft.access
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	accessCtx := access.workItemAccess()
	resultValues := make(map[string]map[string]json.RawMessage, len(change.values))
	for _, id := range slices.Sorted(maps.Keys(change.values)) {
		record, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, id)
		if err != nil {
			return err
		}
		input := workitemtx.UpdateRecordTxInput{Revision: record.Revision, Values: change.values[id]}
		values, _, err := pipeline.PrepareRecordValuesTx(ctx, access.tx, access.tenantID(), access.projectID, draft.configRevision,
			access.memberID(), record, input, nil, change.removedByTarget[id])
		if err != nil {
			return err
		}
		resultValues[id] = values
	}
	for _, link := range change.added {
		definition, err := pipeline.ValidateLinkTx(ctx, access.tx, accessCtx, link, false)
		if err != nil {
			return err
		}
		if definition.TargetFieldID == "" {
			continue
		}
		values, edited := resultValues[link.TargetID]
		if !edited {
			target, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, link.TargetID)
			if err != nil {
				return err
			}
			values = target.Values
		}
		var option string
		if json.Unmarshal(values[definition.TargetFieldID], &option) != nil || option != definition.TargetOptionID {
			return planningbiz.Invalid("invalid_link_category", "目标工作项的分类与关系定义不匹配")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) requireDraftDeliverableCardinality(ctx context.Context, change draftDeliverableChanges) error {
	type endpoint struct{ relationID, recordID, direction string }
	deltas := make(map[endpoint]int)
	track := func(links []workitemmodel.Link, delta int) {
		for _, link := range links {
			deltas[endpoint{link.RelationID, link.SourceID, recordLinkOutbound}] += delta
			deltas[endpoint{link.RelationID, link.TargetID, recordLinkInbound}] += delta
		}
	}
	track(change.added, 1)
	track(change.removed, -1)
	access := draft.access
	for key, delta := range deltas {
		if delta <= 0 {
			continue
		}
		var count int
		var maximum *int
		var err error
		if key.direction == recordLinkInbound {
			err = access.tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM record_links l
				WHERE (l.tenant_id,l.project_id,l.relation_id,l.target_id) = ($1,$2,$3,$4)), d.target_max
				FROM relation_defs d WHERE (d.tenant_id,d.project_id,d.id) = ($1,$2,$3)`,
				access.tenantID(), access.projectID, key.relationID, key.recordID).Scan(&count, &maximum)
		} else {
			err = access.tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM record_links l
				WHERE (l.tenant_id,l.project_id,l.relation_id,l.source_id) = ($1,$2,$3,$4)), d.source_max
				FROM relation_defs d WHERE (d.tenant_id,d.project_id,d.id) = ($1,$2,$3)`,
				access.tenantID(), access.projectID, key.relationID, key.recordID).Scan(&count, &maximum)
		}
		if err != nil {
			return err
		}
		if maximum != nil && count+delta > *maximum {
			return conflict("relation_limit", "此关系的关联数量已达到上限")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) applyDraftWorkItemEdits(ctx context.Context, rows map[string]planningbiz.RecordPlanRow, edits []planningbiz.RecordPlanDraftEdit) error {
	change, err := draft.planDraftDeliverableChanges(ctx, rows, edits)
	if err != nil {
		return err
	}
	access := draft.access
	for _, links := range [][]workitemmodel.Link{change.removed, change.added} {
		for _, link := range links {
			if err := requireDeliverableLinkPublication(ctx, access, draft.configRevision, link); err != nil {
				return err
			}
		}
	}
	updates := make(map[string]workitemtx.UpdateRecordTxInput, len(change.values))
	for recordID, values := range change.values {
		updates[recordID] = workitemtx.UpdateRecordTxInput{Values: values}
	}
	for _, edit := range edits {
		if edit.Assignees == nil {
			continue
		}
		row := rows[edit.RowID]
		if row.Kind == "node" {
			if err := draft.applyDraftNodeAssignees(ctx, row, *edit.Assignees); err != nil {
				return err
			}
			continue
		}
		update := updates[row.RecordID]
		update.AssigneeIDs = sliceOrEmpty(*edit.Assignees)
		updates[row.RecordID] = update
	}
	updatedRecords := slices.Sorted(maps.Keys(updates))
	deferAudienceCheck := len(change.removed)+len(change.added) != 0
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	accessCtx := access.workItemAccess()
	for _, recordID := range updatedRecords {
		current, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, recordID)
		if err != nil {
			return err
		}
		update := updates[recordID]
		update.Revision = current.Revision
		update.RemovedDeliverableLinks = change.removedByTarget[recordID]
		update.DeferRecordAudienceCheck = deferAudienceCheck
		if _, err := pipeline.UpdateRecordTx(ctx, access.tx, workitemtx.UpdateRecordTxRequest{
			Access:         accessCtx,
			ConfigRevision: draft.configRevision,
			RecordID:       recordID,
			Input:          update,
		}); err != nil {
			return err
		}
	}
	for _, link := range change.removed {
		if err := pipeline.DeleteAuthorizedLinkTx(ctx, access.tx, accessCtx, link, draft.configRevision); err != nil {
			return err
		}
	}
	for _, link := range change.added {
		definition, err := pipeline.ValidateLinkDefinitionTx(ctx, access.tx, accessCtx, link, true)
		if err != nil {
			return err
		}
		if err := pipeline.InsertRecordLinkWithEventTx(ctx, access.tx, accessCtx, link, definition); err != nil {
			return err
		}
	}
	if deferAudienceCheck {
		for _, recordID := range updatedRecords {
			if err := access.requireRecordAudienceAfterWrite(ctx, recordID); err != nil {
				return err
			}
		}
	}
	return nil
}
