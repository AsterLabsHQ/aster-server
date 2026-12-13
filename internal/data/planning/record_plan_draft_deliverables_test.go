package planning

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

func TestPlanDraftDeliverablesCaptureEachSlotOnce(t *testing.T) {
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
	link := func(ids ...string) planningbiz.RecordPlanDraftDeliverableLink {
		return planningbiz.RecordPlanDraftDeliverableLink{ProjectPlanDeliverableRelation: port, TargetIDs: ids}
	}
	fields := func(values map[string]string) map[string]json.RawMessage {
		result := make(map[string]json.RawMessage)
		for id, value := range values {
			result[id] = json.RawMessage(value)
		}
		return result
	}
	first := &planningbiz.RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `"first"`}), Links: []planningbiz.RecordPlanDraftDeliverableLink{link("draft-id")}}
	live := &planningbiz.RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `null`}), Links: []planningbiz.RecordPlanDraftDeliverableLink{link("live-id")}}
	staged, base := mergeRecordPlanDraftDeliverables(nil, nil, first, live)
	if !sameRecordPlanDraftDeliverables(staged, first) || !sameRecordPlanDraftDeliverables(base, live) {
		t.Fatalf("initial staging did not capture the live field and peer: %+v %+v", staged, base)
	}
	second := &planningbiz.RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `"new"`, "proof": `{"value": 3}`}), Links: []planningbiz.RecordPlanDraftDeliverableLink{link("second-id")}}
	changedLive := &planningbiz.RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `"previous"`, "proof": `null`}), Links: []planningbiz.RecordPlanDraftDeliverableLink{link("different-id")}}
	staged, base = mergeRecordPlanDraftDeliverables(staged, base, second, changedLive)
	wantBase := &planningbiz.RecordPlanDraftDeliverables{Fields: fields(map[string]string{"notes": `null`, "proof": `null`}), Links: []planningbiz.RecordPlanDraftDeliverableLink{link("live-id")}}
	if !sameRecordPlanDraftDeliverables(staged, second) || !sameRecordPlanDraftDeliverables(base, wantBase) {
		t.Fatalf("editing another slot replaced a captured base: %+v %+v", staged, base)
	}
	staged, base = mergeRecordPlanDraftDeliverables(staged, base, changedLive, changedLive)
	if staged != nil || base != nil {
		t.Fatalf("staging the current value should remove each edit: %+v %+v", staged, base)
	}
}
