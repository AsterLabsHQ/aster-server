package workitem

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestRecordCapabilitiesDetailConditions(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	flag := &configmodel.ProjectFormCondition{FieldID: "flag", Equals: json.RawMessage("true")}
	definition := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{{ID: "flag", Kind: "boolean"}, {ID: "notes", Kind: "text"}, {ID: "other", Kind: "text"}},
		Types: []configmodel.ProjectWorkItemType{{
			ID: "issue", DetailFormID: "detail",
			DetailFormVariants: []configmodel.ProjectDetailFormVariant{{FormID: "review", RoleIDs: []string{"reviewer"}}},
			FieldBindings:      []configmodel.ProjectFieldBinding{{FieldID: "flag"}, {FieldID: "notes"}, {FieldID: "other"}},
		}},
		Forms: []configmodel.ProjectForm{
			{ID: "detail", TypeID: "issue", Context: "detail", Fields: []configmodel.ProjectFormField{{FieldID: "notes", VisibleWhen: flag}}},
			{ID: "review", TypeID: "issue", Context: "detail", Fields: []configmodel.ProjectFormField{{FieldID: "notes", ReadOnlyWhen: flag}}},
		},
	}
	check := recordCapabilityCheck{configRevision: 7, access: recordAccess{
		actor: workitembiz.Actor{Subject: member}, admin: true, projectDefinitions: recordProjectDefinitions{7: definition},
	}}
	record := workitembiz.Record{TypeID: "issue", Values: map[string]json.RawMessage{}}
	assertFields := func(want ...string) {
		t.Helper()
		got, err := check.writableFieldIDs(t.Context(), record)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("writable fields: got %v, %v, want %v", got, err, want)
		}
	}
	assertFields("flag", "other")
	record.Values["flag"] = json.RawMessage("true")
	assertFields("flag", "notes", "other")
	record.RoleAssignments = map[string][]string{"reviewer": {"member"}}
	assertFields("flag", "other")
	record.Values["flag"] = json.RawMessage("false")
	assertFields("flag", "notes", "other")

	// Requiredness alone does not need a business-line lookup.
	definition.Forms[0].Fields[0].VisibleWhen = nil
	definition.Forms[1].Fields[0] = configmodel.ProjectFormField{FieldID: "notes", RequiredWhen: flag}
	definition.Types[0].DetailFormVariants[0].BusinessLineKey = "sales"
	record.BusinessLineID = "regional-sales"
	assertFields("flag", "notes", "other")
}
