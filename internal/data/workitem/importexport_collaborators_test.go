package workitem

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestImportUpdateRequiresBothActions(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "editor")
	if err != nil {
		t.Fatal(err)
	}
	before := workitembiz.Record{ID: "item", TypeID: "bug", Revision: 7}
	access := recordAccess{
		actor: workitembiz.Actor{Subject: subject}, projectEditor: true,
		projectDefinitions: recordProjectDefinitions{1: {Types: []configmodel.ProjectWorkItemType{{ID: before.TypeID}}}},
		facts: &recordFacts{
			revisions: map[string]workitembiz.WorkItemRevision{before.ID: ""},
			records:   map[string]workitembiz.Record{before.ID: before},
			actions:   make(map[string]recordActionAccess),
			members:   map[string]bool{},
		},
	}
	allow := &configmodel.WorkItemActionRule{ProjectEditors: true}
	deny := &configmodel.WorkItemActionRule{Creator: true}
	title := "新标题"
	service := &Service{}
	for _, writing := range []bool{false, true} {
		access.writing = writing
		for _, policy := range []configmodel.WorkItemActionPolicy{
			{Update: allow, BatchUpdate: deny},
			{Update: deny, BatchUpdate: allow},
		} {
			access.facts.actions[before.ID] = recordActionAccess{policy: policy, projectVisible: true}
			for _, value := range []*string{nil, &title} {
				input := importexportmodel.UpdateRecordInput{RecordID: before.ID, TypeID: before.TypeID, Title: value}
				var proposed *workitembiz.Record
				if !writing {
					proposed = &workitembiz.Record{}
				}
				_, err := service.applyImportExportRecordUpdate(t.Context(), access, 1, "", input, proposed)
				if domain, ok := errs.As(err); !ok || domain.Code != "record_action_forbidden" {
					t.Fatalf("writing=%v, title=%v, policy=%+v, got %v", writing, value, policy, err)
				}
			}
		}
	}
}

func TestImportUpdateDecision(t *testing.T) {
	before := workitembiz.Record{ID: "first", Revision: 7}
	var update recordUpdate
	update.AssigneeIDs = []string{"alice"}
	update.Values = map[string]json.RawMessage{"priority": json.RawMessage(`"high"`)}
	digest := func(item workitembiz.Record, input recordUpdate, changed bool) string {
		t.Helper()
		result, err := importUpdateDecision(item, input, changed)
		if err != nil || result.RecordID != item.ID || result.Changed != changed || result.Digest == "" {
			t.Fatalf("decision = %+v, err = %v", result, err)
		}
		return result.Digest
	}
	approved := digest(before, update, false)
	if approved != digest(before, update, false) || approved == digest(before, update, true) {
		t.Fatal("decision must bind the no-op result deterministically")
	}
	other := before
	other.ID = "second"
	if approved == digest(other, update, false) {
		t.Fatal("decision did not bind the target")
	}
	other = before
	other.Revision++
	if approved == digest(other, update, false) {
		t.Fatal("decision did not bind the revision")
	}
	update.AssigneeIDs[0] = "bob"
	if approved == digest(before, update, false) {
		t.Fatal("decision did not bind the resolved assignee")
	}
	update.AssigneeIDs[0] = "alice"
	update.Values["priority"] = json.RawMessage(`"medium"`)
	if approved == digest(before, update, false) {
		t.Fatal("decision did not bind the resolved option")
	}
}
