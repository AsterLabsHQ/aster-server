package store

import (
	"encoding/json"
	"testing"
)

func TestPlanDraftDeliverablesCaptureEachSlotOnce(t *testing.T) {
	port := ProjectPlanDeliverableRelation{RelationID: "evidence", Direction: recordLinkOutbound}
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

func TestProjectPlanDeliverablesValidateAndRewrite(t *testing.T) {
	config := &ProjectPlanDeliverables{FieldIDs: []string{"brief"}, Relations: []ProjectPlanDeliverableRelation{{RelationID: "evidence", Direction: recordLinkInbound}}}
	fields := map[string]ProjectField{"brief": {ID: "brief", Kind: "link"}}
	bound := map[string]bool{"brief": true}
	relations := map[string]Relation{"evidence": {ID: "evidence", SourceTypeID: "review", TargetTypeID: "delivery"}}
	if err := normalizeProjectPlanDeliverables(&config); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPlanDeliverables(config, "delivery", bound, fields, relations); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPlanDeliverables(config, "review", bound, fields, relations); err == nil {
		t.Fatal("an inbound relation is only valid on its target type")
	}
	if err := validateProjectPlanDeliverables(config, "delivery", nil, fields, relations); err == nil {
		t.Fatal("unbound field was accepted as a deliverable")
	}
	rewritten := rewriteProjectPlanDeliverables(config, func(kind, id string) string { return kind + "-" + id })
	if rewritten.FieldIDs[0] != "field-brief" || rewritten.Relations[0].RelationID != "relation-evidence" || config.FieldIDs[0] != "brief" || config.Relations[0].RelationID != "evidence" {
		t.Fatalf("import rewrite lost the configured references or changed its source: %+v %+v", rewritten, config)
	}
}
