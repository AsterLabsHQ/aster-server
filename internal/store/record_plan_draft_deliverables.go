package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"

	"ones.local/backend/internal/workitemkit"
)

const maxPlanDeliverableTargets = 100

type RecordPlanDraftDeliverables struct {
	Fields map[string]json.RawMessage       `json:"fields,omitempty"`
	Links  []RecordPlanDraftDeliverableLink `json:"links,omitempty"`
}

type RecordPlanDraftDeliverableLink struct {
	ProjectPlanDeliverableRelation
	TargetIDs []string `json:"targetIds"`
}

type RecordPlanDeliverableOptions struct {
	Fields    []RecordPlanDeliverableField    `json:"fields,omitempty"`
	Relations []RecordPlanDeliverableRelation `json:"relations,omitempty"`
}

type RecordPlanDeliverableField struct {
	Field
	Value   json.RawMessage `json:"value,omitempty"`
	CanEdit bool            `json:"canEdit"`
}

type RecordPlanDeliverableRelation struct {
	ProjectPlanDeliverableRelation
	Name         string               `json:"name"`
	TargetTypeID string               `json:"targetTypeId"`
	Targets      []RecordLinkEndpoint `json:"targets"`
	CanEdit      bool                 `json:"canEdit"`
}

func invalidRecordPlanDeliverables() error {
	return invalid("invalid_record_plan_deliverables", "请选择当前活动配置的交付物字段或工作项关系")
}

func normalizeRecordPlanDraftDeliverables(value *RecordPlanDraftDeliverables) (*RecordPlanDraftDeliverables, error) {
	if value == nil {
		return nil, nil
	}
	if len(value.Fields)+len(value.Links) == 0 || len(value.Fields)+len(value.Links) > maxPlanDeliverableSlots {
		return nil, invalidRecordPlanDeliverables()
	}
	result := &RecordPlanDraftDeliverables{Fields: make(map[string]json.RawMessage, len(value.Fields)), Links: slices.Clone(value.Links)}
	for id, raw := range value.Fields {
		if !configIdentifier.MatchString(id) || !validFieldJSON(raw) || len(raw) > 1<<16 {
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

func comparePlanDeliverableLinks(a, b RecordPlanDraftDeliverableLink) int {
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

func sameRecordPlanDraftDeliverables(a, b *RecordPlanDraftDeliverables) bool {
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
	return slices.EqualFunc(a.Links, b.Links, func(a, b RecordPlanDraftDeliverableLink) bool {
		return comparePlanDeliverableLinks(a, b) == 0 && slices.Equal(a.TargetIDs, b.TargetIDs)
	})
}

func mergeRecordPlanDraftDeliverables(staged, base, incoming, live *RecordPlanDraftDeliverables) (next, nextBase *RecordPlanDraftDeliverables) {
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

func cloneDraftDeliverables(value *RecordPlanDraftDeliverables) *RecordPlanDraftDeliverables {
	result := &RecordPlanDraftDeliverables{Fields: make(map[string]json.RawMessage)}
	if value != nil {
		for id, raw := range value.Fields {
			result.Fields[id] = raw
		}
		result.Links = slices.Clone(value.Links)
	}
	return result
}

func draftDeliverableLinks(links []RecordPlanDraftDeliverableLink) map[ProjectPlanDeliverableRelation]RecordPlanDraftDeliverableLink {
	result := make(map[ProjectPlanDeliverableRelation]RecordPlanDraftDeliverableLink, len(links))
	for _, link := range links {
		result[link.ProjectPlanDeliverableRelation] = link
	}
	return result
}

func sortedDraftDeliverableLinks(links map[ProjectPlanDeliverableRelation]RecordPlanDraftDeliverableLink) []RecordPlanDraftDeliverableLink {
	other := make([]RecordPlanDraftDeliverableLink, 0, len(links))
	for _, entry := range links {
		other = append(other, entry)
	}
	slices.SortFunc(other, comparePlanDeliverableLinks)
	return other
}

type planDeliverableAnchor struct {
	record       Record
	config       *ProjectPlanDeliverables
	fieldDefs    map[string]Field
	relationDefs map[string]Relation
}

func loadPlanDeliverableAnchor(ctx context.Context, access recordAccess, config *ProjectDefinition, root Record, flow *recordFlowSnapshot, row RecordPlanRow) (planDeliverableAnchor, error) {
	var result planDeliverableAnchor
	if row.Kind != "task" && row.Kind != "node" || row.IsMilestone {
		return result, nil
	}
	if row.Kind == "node" {
		if flow == nil || flow.NodeFlow == nil {
			return result, nil
		}
		i := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == row.NodeID })
		if i < 0 || flow.NodeFlow.Nodes[i].PlanDeliverables == nil {
			return result, nil
		}
		if err := validateRecordTaskOwnerNode(ctx, access, root, row.NodeID, false); err != nil {
			return result, err
		}
		result.config, result.record = flow.NodeFlow.Nodes[i].PlanDeliverables, root
	} else {
		record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, row.RecordID)
		if err != nil {
			return result, err
		}
		result.record = record
	}
	if config == nil {
		result.config = nil
		return result, nil
	}
	kind, err := configuredProjectType(*config, result.record.TypeID)
	if err != nil {
		return result, err
	}
	if row.Kind == "task" {
		result.config = kind.PlanDeliverables
	}
	if result.config == nil {
		return result, nil
	}
	result.fieldDefs = projectTypeFields(*config, kind)
	result.relationDefs = indexBy(config.Relations, func(relation Relation) string { return relation.ID })
	return result, nil
}

func (anchor planDeliverableAnchor) field(id string) (Field, bool) {
	field := anchor.fieldDefs[id]
	return field, field.ID != "" && field.Kind != formulaFieldKind && slices.Contains(anchor.config.FieldIDs, id)
}

func (anchor planDeliverableAnchor) relation(port ProjectPlanDeliverableRelation) (Relation, bool) {
	relation := anchor.relationDefs[port.RelationID]
	return relation, slices.Contains(anchor.config.Relations, port) && planDeliverableRelationApplies(port, relation, anchor.record.TypeID)
}

func deliverableRelationLink(port ProjectPlanDeliverableRelation, anchorID, counterpartID string) Link {
	if port.Direction == recordLinkInbound {
		return Link{RelationID: port.RelationID, SourceID: counterpartID, TargetID: anchorID}
	}
	return Link{RelationID: port.RelationID, SourceID: anchorID, TargetID: counterpartID}
}

func (draft recordPlanDraftAccess) readDraftDeliverables(ctx context.Context, row RecordPlanRow, requested *RecordPlanDraftDeliverables,
	validateDesired bool) (*RecordPlanDraftDeliverables, error) {
	if requested == nil {
		return nil, nil
	}
	access := draft.access
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID, access.projectID, draft.configRevision)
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
	if err := action.require(ctx, access, anchor.record, action.policy.Update, access.writing); err != nil {
		if !validateDesired && isUnavailablePlanDeliverable(err) {
			return nil, incompleteRecordPlanScheduleScope()
		}
		return nil, err
	}
	result := &RecordPlanDraftDeliverables{Fields: make(map[string]json.RawMessage, len(requested.Fields))}
	for id, desired := range requested.Fields {
		field, allowed := anchor.field(id)
		if !allowed {
			return nil, incompleteRecordPlanScheduleScope()
		}
		if validateDesired {
			if err := validateRecordFieldValue(field, desired); err != nil {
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
			if _, err := validateLink(ctx, access, deliverableRelationLink(port, anchor.record.ID, id), false); err != nil {
				if isUnavailablePlanDeliverable(err) {
					return nil, incompleteRecordPlanScheduleScope()
				}
				return nil, err
			}
		}
		result.Links = append(result.Links, RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: ids})
	}
	return result, nil
}

func isUnavailablePlanDeliverable(err error) bool {
	var domain *Error
	return errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)
}

// Load display titles after readDetails has authorized all proposed link endpoints.
func (draft recordPlanDraftAccess) loadDeliverableTargetTitles(ctx context.Context, result *RecordPlanDraft) error {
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
	_, err := queryRows(ctx, access.tx, func(row scanner) (struct{}, error) {
		var id, title string
		if err := row.Scan(&id, &title); err != nil {
			return struct{}{}, err
		}
		titles[id] = title
		return struct{}{}, nil
	}, `SELECT id,title FROM records WHERE (tenant_id,project_id) = ($1,$2) AND id=ANY($3::uuid[])
		AND archived_at IS NULL AND deleted_at IS NULL`,
		access.actor.TenantID, access.projectID, slices.Collect(maps.Keys(ids)))
	result.DeliverableTargetTitles = titles
	return err
}

func loadDraftDeliverableTargets(ctx context.Context, access recordAccess, anchorID string, port ProjectPlanDeliverableRelation) ([]RecordLinkEndpoint, error) {
	anchor, counterpart := "source_id", "target_id"
	if port.Direction == recordLinkInbound {
		anchor, counterpart = counterpart, anchor
	}
	targets, err := queryRows(ctx, access.tx, scanPlanDeliverableTarget, `SELECT peer.id,peer.type_id,peer.title,peer.status,peer.revision
		FROM record_links l JOIN records peer ON (peer.tenant_id,peer.project_id,peer.id) = (l.tenant_id,l.project_id,l.`+counterpart+`)
		WHERE (l.tenant_id,l.project_id,l.relation_id,l.`+anchor+`) = ($1,$2,$3,$4)
		ORDER BY peer.id LIMIT $5`, access.actor.TenantID, access.projectID, port.RelationID, anchorID, maxPlanDeliverableTargets+1)
	if err != nil {
		return nil, err
	}
	if len(targets) > maxPlanDeliverableTargets {
		return nil, incompleteRecordPlanScheduleScope()
	}
	for _, target := range targets {
		if _, err := validateLink(ctx, access, deliverableRelationLink(port, anchorID, target.ID), false); err != nil {
			if isUnavailablePlanDeliverable(err) {
				return nil, incompleteRecordPlanScheduleScope()
			}
			return nil, err
		}
	}
	if targets == nil {
		targets = []RecordLinkEndpoint{}
	}
	return targets, nil
}

func scanPlanDeliverableTarget(row scanner) (RecordLinkEndpoint, error) {
	var target RecordLinkEndpoint
	err := row.Scan(&target.ID, &target.TypeID, &target.Title, &target.Status, &target.Revision)
	return target, err
}

// Project the same active, readable edges as the record links API before
// applying the plan port's display limit.
func loadVisiblePlanDeliverableTargets(ctx context.Context, access recordAccess, anchorID string, port ProjectPlanDeliverableRelation) ([]RecordLinkEndpoint, error) {
	sourceAlias, targetAlias, anchorColumn := "anchor", "r", "source_id"
	if port.Direction == recordLinkInbound {
		sourceAlias, targetAlias, anchorColumn = "r", "anchor", "target_id"
	}
	return queryRows(ctx, access.tx, scanPlanDeliverableTarget, `SELECT r.id,r.type_id,r.title,r.status,r.revision`+
		recordLinkReadFrom(sourceAlias, targetAlias, anchorColumn)+` AND l.relation_id=$6 ORDER BY r.id LIMIT $7`,
		access.actor.TenantID, access.projectID, access.memberID(), access.admin, anchorID, port.RelationID, maxPlanDeliverableTargets+1)
}

func requireDistinctDraftDeliverableSlots(rows map[string]RecordPlanRow, edits []RecordPlanDraftEdit) error {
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
				return invalid("duplicate_record_plan_deliverable", "同一工作项的交付物字段或关联只能在草稿中编辑一次")
			}
		}
		for _, link := range edit.Deliverables.Links {
			if !claim([3]string{anchor, link.Direction, link.RelationID}) {
				return invalid("duplicate_record_plan_deliverable", "同一工作项的交付物字段或关联只能在草稿中编辑一次")
			}
		}
	}
	return nil
}

type draftDeliverableChanges struct {
	values          map[string]map[string]json.RawMessage
	removed         []Link
	added           []Link
	removedByTarget map[string][]Link
}

func (draft recordPlanDraftAccess) planDraftDeliverableChanges(ctx context.Context, rows map[string]RecordPlanRow,
	edits []RecordPlanDraftEdit) (draftDeliverableChanges, error) {
	change := draftDeliverableChanges{values: make(map[string]map[string]json.RawMessage)}
	if err := requireDistinctDraftDeliverableSlots(rows, edits); err != nil {
		return change, err
	}
	type slotKey struct {
		ProjectPlanDeliverableRelation
		anchor string
	}
	requested := make(map[slotKey][]string)
	candidates := make(map[Link]bool) // value is desired presence
	current := make(map[Link]bool)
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
		source, sourceEdited := requested[slotKey{ProjectPlanDeliverableRelation{RelationID: link.RelationID, Direction: recordLinkOutbound}, link.SourceID}]
		target, targetEdited := requested[slotKey{ProjectPlanDeliverableRelation{RelationID: link.RelationID, Direction: recordLinkInbound}, link.TargetID}]
		if sourceEdited && targetEdited && slices.Contains(source, link.TargetID) != slices.Contains(target, link.SourceID) {
			return change, invalid("conflicting_record_plan_deliverable", "同一交付物关系两端的草稿修改冲突")
		}
		if desired && !current[link] {
			change.added = append(change.added, link)
		}
		if !desired && current[link] {
			change.removed = append(change.removed, link)
		}
	}
	compare := func(a, b Link) int {
		return cmp.Or(cmp.Compare(a.RelationID, b.RelationID), cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.TargetID, b.TargetID))
	}
	slices.SortFunc(change.added, compare)
	slices.SortFunc(change.removed, compare)
	change.removedByTarget = make(map[string][]Link)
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
	resultValues := make(map[string]map[string]json.RawMessage, len(change.values))
	for _, id := range slices.Sorted(maps.Keys(change.values)) {
		record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, id)
		if err != nil {
			return err
		}
		input := UpdateRecordInput{Revision: record.Revision, Values: change.values[id]}
		values, _, err := prepareRecordValues(ctx, access.tx, access.actor.TenantID, access.projectID, draft.configRevision,
			access.memberID(), record, input, nil, change.removedByTarget[id])
		if err != nil {
			return err
		}
		resultValues[id] = values
	}
	for _, link := range change.added {
		definition, err := validateLink(ctx, access, link, false)
		if err != nil {
			return err
		}
		if definition.TargetFieldID == "" {
			continue
		}
		values, edited := resultValues[link.TargetID]
		if !edited {
			target, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, link.TargetID)
			if err != nil {
				return err
			}
			values = target.Values
		}
		var option string
		if json.Unmarshal(values[definition.TargetFieldID], &option) != nil || option != definition.TargetOptionID {
			return invalid("invalid_link_category", "目标工作项的分类与关系定义不匹配")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) requireDraftDeliverableCardinality(ctx context.Context, change draftDeliverableChanges) error {
	type endpoint struct{ relationID, recordID, direction string }
	deltas := make(map[endpoint]int)
	track := func(links []Link, delta int) {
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
		column, limit := "source_id", "source_max"
		if key.direction == recordLinkInbound {
			column, limit = "target_id", "target_max"
		}
		var count int
		var maximum *int
		err := access.tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM record_links l
			WHERE (l.tenant_id,l.project_id,l.relation_id,l.`+column+`) = ($1,$2,$3,$4)), d.`+limit+`
			FROM relation_defs d WHERE (d.tenant_id,d.project_id,d.id) = ($1,$2,$3)`,
			access.actor.TenantID, access.projectID, key.relationID, key.recordID).Scan(&count, &maximum)
		if err != nil {
			return err
		}
		if maximum != nil && count+delta > *maximum {
			return conflict("relation_limit", "此关系的关联数量已达到上限")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) applyDraftWorkItemEdits(ctx context.Context, rows map[string]RecordPlanRow, edits []RecordPlanDraftEdit) error {
	change, err := draft.planDraftDeliverableChanges(ctx, rows, edits)
	if err != nil {
		return err
	}
	access := draft.access
	for _, links := range [][]Link{change.removed, change.added} {
		for _, link := range links {
			if err := requireDeliverableLinkPublication(ctx, access, draft.configRevision, link); err != nil {
				return err
			}
		}
	}
	updates := make(map[string]UpdateRecordInput, len(change.values))
	for recordID, values := range change.values {
		updates[recordID] = UpdateRecordInput{Values: values}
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
	// An existing link can grant access to a work item. Authorize its record
	// changes before removing links, then verify the final record audience.
	updatedRecords := slices.Sorted(maps.Keys(updates))
	deferAudienceCheck := len(change.removed)+len(change.added) != 0
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return err
	}
	for _, recordID := range updatedRecords {
		current, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
		if err != nil {
			return err
		}
		update := updates[recordID]
		if _, err := pipeline.UpdateRecordTx(ctx, access.tx, workitemkit.UpdateRecordTxRequest{
			Access:         accessCtx,
			ConfigRevision: draft.configRevision,
			RecordID:       recordID,
			Input: workitemkit.UpdateRecordTxInput{
				Revision:                 current.Revision,
				Values:                   update.Values,
				AssigneeIDs:              update.AssigneeIDs,
				RemovedDeliverableLinks:  change.removedByTarget[recordID],
				DeferRecordAudienceCheck: deferAudienceCheck,
			},
		}); err != nil {
			return err
		}
	}
	for _, link := range change.removed {
		if err := deleteAuthorizedLinkInTransaction(ctx, access, link, draft.configRevision); err != nil {
			return err
		}
	}
	for _, link := range change.added {
		// Check the selector with persisted values. The gap between the old and
		// new links may temporarily remove the endpoint's inherited visibility.
		definition, err := validateLinkDefinition(ctx, access, link, true)
		if err != nil {
			return err
		}
		if err := insertRecordLinkWithEvent(ctx, access, link, definition); err != nil {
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

func projectRecordPlanDeliverableOptions(ctx context.Context, access recordAccess, revision int64, canEdit bool, root Record,
	flow *recordFlowSnapshot, rows []RecordPlanRow) error {
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
	if err != nil {
		return err
	}
	var configuredTypes []string
	for _, kind := range definition.Types {
		if kind.IsTask && kind.PlanDeliverables != nil {
			configuredTypes = append(configuredTypes, kind.ID)
		}
	}
	var tasks map[string]struct{}
	if len(configuredTypes) != 0 {
		var candidates []string
		for _, row := range rows {
			if row.Kind == "task" {
				candidates = append(candidates, row.RecordID)
			}
		}
		ids, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT id FROM records WHERE (tenant_id,project_id) = ($1,$2) AND id=ANY($3::uuid[]) AND type_id=ANY($4::text[])`,
			access.actor.TenantID, access.projectID, candidates, configuredTypes)
		if err != nil {
			return err
		}
		tasks = make(map[string]struct{}, len(ids))
		for _, id := range ids {
			tasks[id] = struct{}{}
		}
	}
	for i := range rows {
		row := &rows[i]
		if _, enabled := tasks[row.RecordID]; row.Kind != "node" && !enabled {
			continue
		}
		anchor, err := loadPlanDeliverableAnchor(ctx, access, &definition, root, flow, *row)
		if isUnavailablePlanDeliverable(err) {
			continue
		}
		if err != nil {
			return err
		}
		if anchor.config == nil {
			continue
		}
		editable := canEdit && (row.Kind == "node" || row.CanEditTaskDependencies)
		options, err := anchor.options(ctx, access, editable)
		if err != nil {
			return err
		}
		row.PlanDeliverables = options
	}
	return nil
}

func (anchor planDeliverableAnchor) options(ctx context.Context, access recordAccess, editable bool) (*RecordPlanDeliverableOptions, error) {
	result := &RecordPlanDeliverableOptions{}
	policies, err := access.fieldPolicies(ctx, anchor.record.TypeID)
	if err != nil {
		return nil, err
	}
	for _, id := range anchor.config.FieldIDs {
		field, configured := anchor.field(id)
		policy, exists := policies[id]
		if !configured || !exists {
			continue
		}
		canRead, err := access.allowsField(ctx, anchor.record, policy.read, false)
		if err != nil {
			return nil, err
		}
		if !canRead {
			continue
		}
		canWrite, err := access.allowsField(ctx, anchor.record, policy.write, false)
		if err != nil {
			return nil, err
		}
		field.ReadRoleIDs, field.WriteRoleIDs, field.ReadGroupIDs, field.WriteGroupIDs = nil, nil, nil, nil
		result.Fields = append(result.Fields, RecordPlanDeliverableField{Field: field, Value: anchor.record.Values[id], CanEdit: editable && canWrite})
	}
	for _, port := range anchor.config.Relations {
		relation, configured := anchor.relation(port)
		if !configured {
			continue
		}
		targets, err := loadVisiblePlanDeliverableTargets(ctx, access, anchor.record.ID, port)
		if err != nil {
			return nil, err
		}
		if len(targets) > maxPlanDeliverableTargets {
			continue
		}
		name, typeID := relation.Name, relation.TargetTypeID
		if port.Direction == recordLinkInbound {
			name, typeID = relation.ReverseName, relation.SourceTypeID
		}
		result.Relations = append(result.Relations, RecordPlanDeliverableRelation{
			ProjectPlanDeliverableRelation: port, Name: name, TargetTypeID: typeID, Targets: targets, CanEdit: editable,
		})
	}
	if len(result.Fields)+len(result.Relations) == 0 {
		return nil, nil
	}
	return result, nil
}
