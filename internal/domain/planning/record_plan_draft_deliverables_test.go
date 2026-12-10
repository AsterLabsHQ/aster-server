package planning

import (
	"encoding/json"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
)

func TestPlanDraftDeliverablesCaptureEachSlotOnce(t *testing.T) {
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
	link := func(ids ...string) RecordPlanDraftDeliverableLink {
		return RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: ids}
	}
	fields := func(values map[string]string) map[string]json.RawMessage {
		result := make(map[string]json.RawMessage)
		for id, value := range values {
			result[id] = json.RawMessage(value)
		}
		return result
	}
	first := &RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `"first"`}), Links: []RecordPlanDraftDeliverableLink{link("draft-id")}}
	live := &RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `null`}), Links: []RecordPlanDraftDeliverableLink{link("live-id")}}
	staged, base := mergeRecordPlanDraftDeliverables(nil, nil, first, live)
	if !sameRecordPlanDraftDeliverables(staged, first) || !sameRecordPlanDraftDeliverables(base, live) {
		t.Fatalf("initial staging did not capture the live field and peer: %+v %+v", staged, base)
	}
	second := &RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `"new"`, "proof": `{"value": 3}`}), Links: []RecordPlanDraftDeliverableLink{link("second-id")}}
	changedLive := &RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `"previous"`, "proof": `null`}), Links: []RecordPlanDraftDeliverableLink{link("different-id")}}
	staged, base = mergeRecordPlanDraftDeliverables(staged, base, second, changedLive)
	wantBase := &RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `null`, "proof": `null`}), Links: []RecordPlanDraftDeliverableLink{link("live-id")}}
	if !sameRecordPlanDraftDeliverables(staged, second) || !sameRecordPlanDraftDeliverables(base, wantBase) {
		t.Fatalf("editing another slot replaced a captured base: %+v %+v", staged, base)
	}
	staged, base = mergeRecordPlanDraftDeliverables(staged, base, changedLive, changedLive)
	if staged != nil || base != nil {
		t.Fatalf("staging the current value should remove each edit: %+v %+v", staged, base)
	}
}
