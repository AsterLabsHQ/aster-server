package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const maxPanoramaMembershipEdit = 500

func (s service) updatePanoramaViewMembership(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaViewMembershipInput](ctx, maxRecordValueJSONBody, validatePanoramaViewMembershipJSON)
	if !ok {
		return nil
	}
	if !store.ValidPanoramaSettingsRevision(input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	if len(input.AddRecords)+len(input.RemoveRecords) == 0 || !validPanoramaMembershipEdit(input.AddRecords, input.RemoveRecords) {
		return writeError(ctx, http.StatusBadRequest, "invalid_panorama_view_membership", "supply 1 to 500 distinct project and work item references across addRecords and removeRecords")
	}
	view, err := s.storage.UpdatePanoramaViewMembership(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, view)
}

func validatePanoramaViewMembershipJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "addRecords", "removeRecords"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "addRecords" || name == "removeRecords" {
			return validatePanoramaRecordReferencesJSON(value)
		}
		return nil
	})
}

func validatePanoramaViewSeedJSON(raw json.RawMessage) error {
	if err := validatePanoramaRecordReferencesJSON(raw); err != nil {
		return err
	}
	var records []store.PanoramaViewRecordRef
	if json.Unmarshal(raw, &records) != nil || !validPanoramaMembershipEdit(records, nil) {
		return errors.New("records must contain distinct project and work item references")
	}
	return nil
}

func validatePanoramaRecordReferencesJSON(raw json.RawMessage) error {
	return visitPanoramaViewArray(raw, maxPanoramaMembershipEdit, func(record json.RawMessage) error {
		if err := validateObjectProperties(record, "projectId", "recordId"); err != nil {
			return err
		}
		var ref store.PanoramaViewRecordRef
		if json.Unmarshal(record, &ref) != nil || !validIdentifier(ref.ProjectID) || !store.ValidWorkItemID(ref.RecordID) {
			return errors.New("each panorama record reference requires valid projectId and recordId")
		}
		return nil
	})
}

func validPanoramaMembershipEdit(first, second []store.PanoramaViewRecordRef) bool {
	count := len(first) + len(second)
	if count > maxPanoramaMembershipEdit {
		return false
	}
	seen := make(map[store.PanoramaViewRecordRef]struct{}, count)
	for _, records := range [][]store.PanoramaViewRecordRef{first, second} {
		for _, ref := range records {
			if _, exists := seen[ref]; exists {
				return false
			}
			seen[ref] = struct{}{}
		}
	}
	return true
}
