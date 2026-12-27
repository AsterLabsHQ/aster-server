package workitem_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordFormConditionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	owner, err := authz.NewMemberSubject(schema.DemoTenantID, schema.DemoMemberID)
	mustWI(t, err)
	admin := configmodel.Actor{Subject: owner}
	actor := workitemmodel.Actor{Subject: owner}
	space, err := world.Definition.CreateSpace(ctx, admin, "表单条件")
	mustWI(t, err)
	def := projectfixture.SampleDefinition()
	def.Fields = append(def.Fields, configmodel.ProjectField{ID: "locked", Key: "locked", Name: "锁定", Kind: "boolean"})
	kind := &def.Types[0]
	kind.FieldBindings = append(kind.FieldBindings, configmodel.ProjectFieldBinding{FieldID: "locked"})
	kind.FieldBindings[1].ReadRoleIDs = []string{"qa"}
	kind.FieldBindings[1].WriteRoleIDs = []string{"qa"}
	kind.CreateFormID, kind.DetailFormID = "bug-create", "bug-detail"
	def.Workflows[0].Transitions[0].FormID = "verify"
	for _, scope := range []string{"create", "detail"} {
		def.Forms = append(def.Forms, configmodel.ProjectForm{
			ID: "bug-" + scope, Key: "bug-" + scope, Name: "缺陷" + scope, TypeID: "bug", Context: scope,
			Fields: []configmodel.ProjectFormField{{FieldID: "priority"}, {FieldID: "locked"}, {
				FieldID: "evidence", Required: true,
				VisibleWhen:  &configmodel.ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"normal"`)},
				ReadOnlyWhen: &configmodel.ProjectFormCondition{FieldID: "locked", Equals: json.RawMessage("true")},
			}},
		})
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, admin,
		configmodel.CreateProjectInput{SpaceID: space.ID, Name: "缺陷验证"}, def)
	mustWI(t, err)
	editor, err := authz.NewMemberSubject(schema.DemoTenantID, "zhou")
	mustWI(t, err)
	_, err = world.Definition.SetProjectMember(ctx, admin, project.ID, editor.MemberID(), "editor")
	mustWI(t, err)
	config, err := world.Definition.Config(ctx, admin, project.ID)
	mustWI(t, err)
	normal, urgent := json.RawMessage(`"normal"`), json.RawMessage(`"urgent"`)
	original, changed := json.RawMessage(`"original"`), json.RawMessage(`"changed"`)
	locked := json.RawMessage("true")
	create := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "验证意见", ExpectedConfigRevision: &config.Revision}
	create.Values = map[string]json.RawMessage{"evidence": original}
	_, err = world.WorkItems.CreateWorkItem(ctx, actor, project.ID, create, "form-create")
	requireWIErr(t, err, http.StatusBadRequest, "form_field_hidden")
	create.Values = map[string]json.RawMessage{"priority": normal, "locked": locked, "evidence": original}
	_, err = world.WorkItems.CreateWorkItem(ctx, actor, project.ID, create, "form-create")
	requireWIErr(t, err, http.StatusBadRequest, "form_field_read_only")
	// A rejected create must leave the idempotency key available.
	create.Values = nil
	item, err := world.WorkItems.CreateWorkItem(ctx, actor, project.ID, create, "form-create")
	mustWI(t, err)
	if string(item.Values["priority"]) != string(urgent) || item.Values["evidence"] != nil {
		t.Fatalf("hidden required field with a default controller: %s", item.Values)
	}
	other := workitemmodel.Actor{Subject: editor}
	// While evidence is empty and hidden, a non-QA editor can transition without filling it.
	targets, err := world.WorkItems.RecordTransitionTargets(ctx, other, project.ID, []string{item.ID})
	mustWI(t, err)
	if len(targets.Items) != 1 || len(targets.Items[0].Targets) != 1 || !targets.Items[0].Targets[0].Allowed || targets.Items[0].Targets[0].RequiresForm {
		t.Fatalf("transition target ignored hidden required field: %+v", targets)
	}
	update := func(input workitemmodel.UpdateWorkItemInput) error {
		input.Revision, input.ExpectedConfigRevision = item.WorkItemRevision, &config.Revision
		next, err := world.WorkItems.UpdateWorkItem(ctx, actor, project.ID, item.ID, input)
		if err == nil {
			item = next
		}
		return err
	}
	edit := func(values map[string]json.RawMessage) error {
		return update(workitemmodel.UpdateWorkItemInput{Values: values})
	}
	requireWIErr(t, edit(map[string]json.RawMessage{"priority": normal}), http.StatusBadRequest, "detail_form_required_field")
	mustWI(t, edit(map[string]json.RawMessage{"priority": normal, "evidence": original}))
	preview, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, actor, project.ID, workitemmodel.RecordBatchUpdateInput{
		ExpectedConfigRevision: config.Revision,
		Items:                  []workitemmodel.RecordBatchUpdateItem{{ID: item.ID, Revision: item.WorkItemRevision}},
		Values:                 map[string]workitemmodel.RecordBatchFieldChange{"locked": {Set: locked}, "evidence": {Set: changed}},
	})
	mustWI(t, err)
	if preview.CanApply || len(preview.Items) != 1 || preview.Items[0].Code != "form_field_read_only" ||
		len(preview.Items[0].FieldErrors) != 1 || preview.Items[0].FieldErrors[0].FieldID != "evidence" {
		t.Fatalf("batch preview ignored the new lock: %+v", preview)
	}
	mustWI(t, edit(map[string]json.RawMessage{"locked": locked, "evidence": json.RawMessage(`"\u006friginal"`)}))
	closed := "closed"
	err = update(workitemmodel.UpdateWorkItemInput{Status: &closed, TransitionValues: map[string]json.RawMessage{"evidence": changed}})
	requireWIErr(t, err, http.StatusBadRequest, "form_field_read_only")
	mustWI(t, edit(map[string]json.RawMessage{"priority": urgent}))
	requireWIErr(t, edit(map[string]json.RawMessage{"evidence": json.RawMessage("null")}), http.StatusBadRequest, "form_field_hidden")
	current, err := world.WorkItems.Record(ctx, actor, project.ID, item.ID)
	mustWI(t, err)
	if current.Status != "open" || current.WorkItemRevision != item.WorkItemRevision || string(current.Values["evidence"]) != string(original) {
		t.Fatalf("rejected edits changed the record or hid its stored value: %+v", current)
	}
	restricted, err := world.WorkItems.Record(ctx, other, project.ID, item.ID)
	mustWI(t, err)
	if restricted.Values["evidence"] != nil {
		t.Fatal("the form exposed a role-restricted value")
	}
	// Echoing the actual value still needs field access.
	_, err = world.WorkItems.UpdateWorkItem(ctx, other, project.ID, item.ID, workitemmodel.UpdateWorkItemInput{
		Revision: restricted.WorkItemRevision, Values: map[string]json.RawMessage{"evidence": original},
	})
	requireWIErr(t, err, http.StatusForbidden, "field_write_forbidden")
	// Batch preview reports both a locked field and an invalid title on the same row.
	emptyTitle := ""
	multiPreview, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, actor, project.ID, workitemmodel.RecordBatchUpdateInput{
		ExpectedConfigRevision: config.Revision,
		Items: []workitemmodel.RecordBatchUpdateItem{{
			ID: item.ID, Revision: item.WorkItemRevision, Title: &emptyTitle,
			Values: map[string]workitemmodel.RecordBatchFieldChange{"priority": {Set: normal}, "locked": {Set: locked}, "evidence": {Set: changed}},
		}},
	})
	mustWI(t, err)
	if multiPreview.CanApply || len(multiPreview.Items) != 1 || len(multiPreview.Items[0].FieldErrors) != 2 {
		t.Fatalf("batch preview missed combined field errors: %+v", multiPreview)
	}
	// Preset values carried into a hidden field stay allowed unless overridden.
	preset, err := world.WorkItems.CreateRecordPreset(ctx, actor, project.ID, workitemmodel.CreateRecordPresetInput{
		TypeID: "bug", Name: "隐藏预设", Title: "来自预设",
		Values: map[string]json.RawMessage{"evidence": original},
	})
	mustWI(t, err)
	fromPreset, err := world.WorkItems.CreateWorkItem(ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", PresetID: preset.ID, ExpectedConfigRevision: &config.Revision,
	}, "form-preset-ok")
	mustWI(t, err)
	if string(fromPreset.Values["evidence"]) != string(original) {
		t.Fatalf("preset hidden value lost: %s", fromPreset.Values)
	}
	_, err = world.WorkItems.CreateWorkItem(ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", PresetID: preset.ID, ExpectedConfigRevision: &config.Revision,
		Values: map[string]json.RawMessage{"evidence": changed},
	}, "form-preset-override")
	requireWIErr(t, err, http.StatusBadRequest, "form_field_hidden")
	mustWI(t, edit(map[string]json.RawMessage{"priority": normal, "locked": json.RawMessage("false")}))
	if string(item.Values["evidence"]) != string(original) {
		t.Fatalf("reappearing field lost its value: %s", item.Values)
	}
}
