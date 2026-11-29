package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

type RelatedViewAttachPreview struct {
	PreviewHash string                         `json:"previewHash"`
	Items       []RelatedViewAttachPreviewItem `json:"items"`
}

type RelatedViewAttachPreviewItem struct {
	RelatedViewAttachTarget
	Title          string                       `json:"title"`
	Revision       int64                        `json:"revision"`
	ConfigRevision int64                        `json:"configRevision"`
	Changes        []RelatedViewFieldAdjustment `json:"changes"`
}

type RelatedViewFieldAdjustment struct {
	FieldID     string          `json:"fieldId"`
	FieldName   string          `json:"fieldName"`
	Before      json.RawMessage `json:"before"`
	After       json.RawMessage `json:"after"`
	BeforeLabel string          `json:"beforeLabel,omitempty"`
	AfterLabel  string          `json:"afterLabel,omitempty"`
}

func staleRelatedViewAttachPreview() error {
	return conflict("stale_related_view_attach_preview", "工作项、配置或字段变更预览已更新，请重新预览")
}

func unsupportedRelatedViewAdjustment() error {
	return conflict("related_view_adjustment_unsupported", "当前条件无法自动调整，请先手动编辑工作项后再关联")
}

func relatedViewAttachPreviewHash(actor Principal, projectID, recordID string, guard any, items []RelatedViewAttachPreviewItem) string {
	scope := crossSpaceCursorScope(actor, projectID, recordID, "", "", "related_view_attach_preview")
	data, _ := json.Marshal([]any{scope, guard, items})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

type relatedViewAdjustmentLeaf struct {
	field, kind, operator string
	value                 json.RawMessage
}

func localAdjustmentLeaves(filter *RecordQueryFilter, leaves *[]relatedViewAdjustmentLeaf) bool {
	if filter == nil {
		return true
	}
	if filter.Any != nil || filter.AnchorFieldID != "" {
		return false
	}
	if filter.All == nil {
		*leaves = append(*leaves, relatedViewAdjustmentLeaf{field: filter.FieldID, operator: filter.Operator, value: filter.Value})
	}
	for i := range filter.All {
		if !localAdjustmentLeaves(&filter.All[i], leaves) {
			return false
		}
	}
	return true
}

func portableAdjustmentLeaves(filter *CrossSpaceRelatedViewFilter, leaves *[]relatedViewAdjustmentLeaf) bool {
	if filter == nil {
		return true
	}
	if filter.Any != nil || filter.AnchorFieldID != "" {
		return false
	}
	if filter.All == nil {
		*leaves = append(*leaves, relatedViewAdjustmentLeaf{field: filter.FieldKey, kind: filter.FieldKind, operator: filter.Operator, value: filter.Value})
	}
	for i := range filter.All {
		if !portableAdjustmentLeaves(&filter.All[i], leaves) {
			return false
		}
	}
	return true
}

func planRelatedViewFieldAdjustments(ctx context.Context, access recordAccess, revision int64, recordID string,
	local *RecordQueryFilter, portable *CrossSpaceRelatedViewFilter, needsAdjustment bool) (RelatedViewAttachPreviewItem, error) {
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	item := RelatedViewAttachPreviewItem{RelatedViewAttachTarget: RelatedViewAttachTarget{ProjectID: access.projectID, RecordID: record.ID},
		Title: record.Title, Revision: record.Revision, ConfigRevision: revision, Changes: []RelatedViewFieldAdjustment{}}
	if !needsAdjustment {
		return item, nil
	}
	var leaves []relatedViewAdjustmentLeaf
	if !localAdjustmentLeaves(local, &leaves) || !portableAdjustmentLeaves(portable, &leaves) {
		return RelatedViewAttachPreviewItem{}, unsupportedRelatedViewAdjustment()
	}
	kind, err := scanType(access.tx.QueryRowContext(ctx, projectTypesQuery+` AND t.id = $3`, access.actor.TenantID, access.projectID, record.TypeID))
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	readable, err := access.readableFieldIDs(ctx, record)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	changes, err := relatedViewAdjustmentChanges(kind.Fields, record.Values, readable, leaves, portable != nil)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	if len(changes) == 0 {
		return RelatedViewAttachPreviewItem{}, unsupportedRelatedViewAdjustment()
	}
	item.Changes = changes
	if err := writeRelatedViewFieldAdjustments(ctx, access, item, true); err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	return item, nil
}

func relatedViewAdjustmentChanges(fields []Field, values map[string]json.RawMessage, readable map[string]bool,
	leaves []relatedViewAdjustmentLeaf, portable bool) ([]RelatedViewFieldAdjustment, error) {
	lookup := indexBy(fields, func(field Field) string {
		if portable {
			return field.Key
		}
		return field.ID
	})
	planned := make(map[string]json.RawMessage)
	for _, leaf := range leaves {
		field, ok := lookup[leaf.field]
		if !ok || (portable && field.Kind != leaf.kind) || !fieldReadableByID(readable, field.ID) {
			return nil, fieldWriteForbidden()
		}
		current, ok := planned[field.ID]
		if !ok {
			current = values[field.ID]
		}
		next, err := relatedViewAdjustmentValue(field, current, leaf, portable)
		if err != nil {
			return nil, err
		}
		if next != nil {
			planned[field.ID] = next
		}
	}
	changes := make([]RelatedViewFieldAdjustment, 0, len(planned))
	for _, field := range fields {
		after, changed := planned[field.ID]
		if !changed {
			continue
		}
		before := values[field.ID]
		if len(before) == 0 {
			before = json.RawMessage(`null`)
		}
		if sameRelatedViewAdjustmentValue(before, after) {
			continue
		}
		beforeLabel, _ := panoramaDisplayValue(field, before)
		afterLabel, _ := panoramaDisplayValue(field, after)
		changes = append(changes, RelatedViewFieldAdjustment{FieldID: field.ID, FieldName: field.Name,
			Before: before, After: after, BeforeLabel: beforeLabel, AfterLabel: afterLabel})
	}
	return changes, nil
}

func sameRelatedViewAdjustmentValue(before, after json.RawMessage) bool {
	if bytes.Equal(before, after) {
		return true
	}
	first, firstErr := normalizeRecordFilterValue(before)
	second, secondErr := normalizeRecordFilterValue(after)
	return firstErr == nil && secondErr == nil && bytes.Equal(first, second)
}

func relatedViewAdjustmentValue(field Field, current json.RawMessage, leaf relatedViewAdjustmentLeaf, portable bool) (json.RawMessage, error) {
	if portable && portableRelatedViewChoiceAlreadyMatches(field, current, leaf) {
		return nil, nil
	}
	switch leaf.operator {
	case "is_empty":
		if recordValueCleared(current) || ((field.Kind == "text" || field.Kind == "rich_text") && bytes.Equal(current, []byte(`""`))) ||
			((field.Kind == "multi_select" || field.Kind == "tags") && bytes.Equal(current, []byte(`[]`))) {
			return nil, nil
		}
		return json.RawMessage(`null`), nil
	case "eq":
		if portable && field.Kind == "select" {
			value, err := relatedViewChoiceID(field, leaf.value)
			if err != nil {
				return nil, err
			}
			return json.Marshal(value)
		}
		if portable && field.Kind == "multi_select" {
			var labels []json.RawMessage
			if err := json.Unmarshal(leaf.value, &labels); err != nil {
				return nil, unsupportedRelatedViewAdjustment()
			}
			ids := make([]string, 0, len(labels))
			for _, label := range labels {
				id, err := relatedViewChoiceID(field, label)
				if err != nil || slices.Contains(ids, id) {
					return nil, unsupportedRelatedViewAdjustment()
				}
				ids = append(ids, id)
			}
			return json.Marshal(ids)
		}
		return bytes.Clone(leaf.value), nil
	case "contains":
		if field.Kind != "multi_select" && field.Kind != "tags" {
			return nil, nil
		}
		var item string
		if portable && field.Kind == "multi_select" {
			id, err := relatedViewChoiceID(field, leaf.value)
			if err != nil {
				return nil, err
			}
			item = id
		} else if json.Unmarshal(leaf.value, &item) != nil {
			return nil, unsupportedRelatedViewAdjustment()
		}
		var values []string
		if !recordValueCleared(current) && json.Unmarshal(current, &values) != nil {
			return nil, unsupportedRelatedViewAdjustment()
		}
		if slices.Contains(values, item) {
			return nil, nil
		}
		return json.Marshal(append(values, item))
	default:
		return nil, nil
	}
}

func portableRelatedViewChoiceAlreadyMatches(field Field, current json.RawMessage, leaf relatedViewAdjustmentLeaf) bool {
	if (field.Kind != "select" && field.Kind != "multi_select") ||
		(leaf.operator != "eq" && leaf.operator != "contains") || recordValueCleared(current) {
		return false
	}
	ids := choiceFieldOptions(field, current)
	if ids == nil {
		return false
	}
	options := indexBy(field.Options, func(option Option) string { return option.ID })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		option, exists := options[id]
		if !exists {
			return false
		}
		labels = append(labels, option.Label)
	}
	if leaf.operator == "contains" || field.Kind == "select" {
		var value string
		return json.Unmarshal(leaf.value, &value) == nil && slices.Contains(labels, value)
	}
	var expected []string
	return json.Unmarshal(leaf.value, &expected) == nil && slices.Equal(labels, expected)
}

func relatedViewChoiceID(field Field, jsonLabel json.RawMessage) (string, error) {
	var label string
	if json.Unmarshal(jsonLabel, &label) != nil {
		return "", unsupportedRelatedViewAdjustment()
	}
	var id string
	for _, choice := range field.Options {
		if choice.Label == label {
			if id != "" {
				return "", unsupportedRelatedViewAdjustment()
			}
			id = choice.ID
		}
	}
	if id == "" {
		return "", unsupportedRelatedViewAdjustment()
	}
	return id, nil
}

func applyRelatedViewFieldAdjustments(ctx context.Context, access recordAccess, item RelatedViewAttachPreviewItem) error {
	return writeRelatedViewFieldAdjustments(ctx, access, item, false)
}

func writeRelatedViewFieldAdjustments(ctx context.Context, access recordAccess, item RelatedViewAttachPreviewItem, dryRun bool) error {
	if len(item.Changes) == 0 {
		return nil
	}
	values := make(map[string]json.RawMessage, len(item.Changes))
	for _, change := range item.Changes {
		values[change.FieldID] = change.After
	}
	update, err := normalizeRecordUpdate(access.actor, UpdateRecordInput{Revision: item.Revision, Values: values, ExpectedConfigRevision: &item.ConfigRevision})
	if err != nil {
		return err
	}
	_, err = updateRecordInTransaction(ctx, access, item.ConfigRevision, item.RecordID, update, dryRun)
	return err
}
