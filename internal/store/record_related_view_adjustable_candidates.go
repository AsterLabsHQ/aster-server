package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

// Bound the number of potentially expensive work item validations per page.
const relatedViewAdjustableScanLimit = 50

func relatedViewAdjustmentSearchAvailable(local *RecordQueryFilter, portable *CrossSpaceRelatedViewFilter, localFields map[string]Field) bool {
	var leaves []relatedViewAdjustmentLeaf
	if !localAdjustmentLeaves(local, &leaves) || !portableAdjustmentLeaves(portable, &leaves) {
		return false
	}
	for _, leaf := range leaves {
		switch leaf.operator {
		case "eq", "is_empty":
			return true
		case "contains":
			kind := leaf.kind
			if portable == nil {
				kind = localFields[leaf.field].Kind
			}
			if kind == "multi_select" || kind == "tags" {
				return true
			}
		}
	}
	return false
}

func skipRelatedViewAdjustmentCandidate(err error) bool {
	var issue *Error
	if !errors.As(err, &issue) {
		return false
	}
	switch issue.Status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict:
		return true
	default:
		return false
	}
}

func relatedViewAdjustmentPatch(item RelatedViewAttachPreviewItem) ([]byte, error) {
	values := make(map[string]json.RawMessage, len(item.Changes))
	for _, change := range item.Changes {
		values[change.FieldID] = change.After
	}
	return json.Marshal(values)
}

func relatedViewProspectiveAttributesSQL(attributes, patch string) string {
	// A null field update removes the key. Preserve nested values and other
	// existing attributes just as the normal record update does.
	return "(" + attributes + " - ARRAY(SELECT key FROM jsonb_each(" + patch + ") WHERE value = 'null'::jsonb))" +
		" || COALESCE((SELECT jsonb_object_agg(key, value) FROM jsonb_each(" + patch + ") WHERE value <> 'null'::jsonb), '{}'::jsonb)"
}

func relatedViewProspectiveFilterMatches(ctx context.Context, access recordAccess, item RelatedViewAttachPreviewItem,
	local *recordLinkView, portable *CrossSpaceRelatedViewFilter) (bool, error) {
	if (local == nil || local.source.Filter == nil) && portable == nil {
		return true, nil
	}
	patch, err := relatedViewAdjustmentPatch(item)
	if err != nil {
		return false, err
	}
	args := []any{access.actor.TenantID, access.projectID, access.memberID(), access.admin, item.RecordID, string(patch)}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	var clause string
	if local != nil {
		clause, err = local.filterPredicate(bind)
	} else {
		var predicate string
		predicate, err = crossSpaceRelatedViewFilterPredicate(portable, bind, "$3", "$4")
		clause = " AND (" + predicate + ")"
	}
	if err != nil {
		return false, err
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (
		SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.flow_key, `+relatedViewProspectiveAttributesSQL("r.attributes", "$6::jsonb")+` AS attributes
		FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5::uuid)
			AND $3::text IS NOT NULL AND $4::boolean IS NOT NULL
			AND r.archived_at IS NULL AND r.deleted_at IS NULL
		) r WHERE TRUE`+clause+`)`, args...).Scan(&matches)
	return matches, err
}
