package configengine

import "testing"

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
