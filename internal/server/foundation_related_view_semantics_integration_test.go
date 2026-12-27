package server_test

import (
	"encoding/json"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestFoundationRelatedViewFieldSemanticsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	project := func(name string, d configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		actor := definitionActorForAPITest(t, admin)
		space, err := repo.Definition.CreateSpace(ctx, actor, name+"空间")
		must(t, err)
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, d)
		p, err := createViewFixtureProjectFromTemplate(ctx, repo, actor, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		return p
	}
	const slot = "deliveries"
	view := func(id, column, kind, key string) configmodel.ProjectDetailRelatedView {
		return configmodel.ProjectDetailRelatedView{ID: id, Name: id,
			Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: "peer", Name: "交付件", CrossSpaceFieldID: slot}},
			Columns: []configmodel.ProjectRelatedViewColumn{
				{Kind: "title"},
				{Kind: "field", ID: column, Name: column, FieldKind: kind,
					Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "peer", FieldKey: key}}},
			},
		}
	}
	priority := func(label string) *viewsmodel.RecordQueryFilter {
		value, err := json.Marshal(label)
		must(t, err)
		return &viewsmodel.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: value}
	}
	defaults := view("defaults", "priority", "select", "peer-priority")
	defaults.DefaultOperations = &viewsmodel.RecordRelatedViewOperations{Filter: priority("加急")}
	saved := view("saved", "priority", "select", "peer-priority")
	saved.Collaborators = &configmodel.ProjectRelatedViewCollaborators{AnyMember: true}
	effort := view("labor", "effort", "number", "hours")
	// These predicates live on the source itself. No mapped column or
	// inherited operation can supply the peer field or its option IDs.
	source := func(id, key, kind, operator, value string) configmodel.ProjectDetailRelatedView {
		return configmodel.ProjectDetailRelatedView{ID: id, Name: id,
			Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: "peer", Name: "交付件", CrossSpaceFieldID: slot,
				CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{
					FieldKey: key, FieldKind: kind, Operator: operator, Value: json.RawMessage(value),
				}}},
		}
	}
	urgent := source("urgent", "peer-priority", "select", "eq", `"加急"`)
	overtime := source("overtime", "hours", "number", "gt", "8")
	tagged := source("tagged", "peer-tags", "multi_select", "contains", `"质量"`)
	exact := source("exact", "peer-tags", "multi_select", "eq", `["复核","公共"]`)
	local := project("需求", configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求", DetailFormID: "details",
			CrossSpaceFields: []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: slot, Name: "交付字段", Contexts: []string{"detail"}}}}},
		Forms: []configmodel.ProjectForm{{ID: "details", Key: "details", Name: "详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "tab", Name: "关系",
				RelatedViews: []configmodel.ProjectDetailRelatedView{defaults, saved, effort, urgent, overtime, tagged, exact}}}}}},
	})
	peer := project("交付", configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付件",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "level"}, {FieldID: "time"}, {FieldID: "tags"}}}},
		Fields: []configmodel.ProjectField{
			{ID: "level", Key: "peer-priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "high", Label: "加急"}, {ID: "low", Label: "普通"}}},
			{ID: "time", Key: "hours", Name: "工时", Kind: "number"},
			{ID: "tags", Key: "peer-tags", Name: "标记", Kind: "multi_select", Options: []configmodel.Option{
				{ID: "review", Label: "复核"}, {ID: "quality", Label: "质量"}, {ID: "shared", Label: "公共"},
			}},
		},
	})
	actor := workItemActorForAPITest(t, admin)
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, local.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	cross := notificationCrossSpaceActor(admin)
	invitation, err := repo.CrossSpace.CreateCrossSpaceRelation(ctx, cross, local.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "需求", Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: local.SpaceID, ProjectID: local.ID, TypeID: "request"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "delivery"},
	})
	must(t, err)
	relation, err := repo.CrossSpace.AcceptCrossSpaceRelation(ctx, cross, peer.SpaceID, invitation.ID, invitation.Revision)
	must(t, err)
	binding := []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: slot, RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}}
	var bindingRevision int64
	replace := func(bindings []crossspacemodel.ProjectCrossSpaceFieldBinding) {
		t.Helper()
		next, err := repo.CrossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, cross, local.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: bindingRevision, Bindings: bindings,
		})
		must(t, err)
		if len(next.Bindings) != len(bindings) {
			t.Fatalf("unexpected slot bindings: %+v", next.Bindings)
		}
		bindingRevision = next.Revision
	}
	replace(binding)
	link := func(title, fields string) string {
		t.Helper()
		var values map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(fields), &values))
		r, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, peer.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付" + title, Values: values}, "")
		must(t, err)
		_, err = repo.CrossSpace.CreateCrossSpaceRecordLink(ctx, cross, local.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: peer.ID, TargetRecordID: r.ID,
		})
		must(t, err)
		return r.ID
	}
	high := link("甲", `{"level":"high","time":7,"tags":["review","shared"]}`)
	low := link("乙", `{"level":"low","time":9,"tags":["quality","shared"]}`)
	settings, err := repo.Views.GetRecordRelatedViewSettings(ctx, viewFixtureActor(t, admin), local.ID, anchor.ID, saved.ID)
	must(t, err)
	put := func(operations *viewsmodel.RecordRelatedViewOperations) {
		t.Helper()
		next, err := repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, admin), local.ID, anchor.ID, saved.ID, viewsmodel.RecordRelatedViewSettingsInput{
			ExpectedConfigRevision: settings.ConfigRevision, ExpectedFormID: settings.FormID, ExpectedRevision: settings.Revision,
			Operations: operations, ResetToDefaults: operations == nil,
		})
		must(t, err)
		if next.HasOverride != (operations != nil) || next.Revision <= settings.Revision {
			t.Fatalf("unexpected settings after save or reset: %+v", next)
		}
		settings = next
	}
	put(&viewsmodel.RecordRelatedViewOperations{Filter: priority("普通")})
	check := func(id string, filter *viewsmodel.RecordQueryFilter, recordID, optionID, label string) {
		t.Helper()
		page, err := repo.WorkItems.QueryRecordRelatedView(ctx, actor, local.ID, anchor.ID, id, workitemmodel.RecordRelatedViewQuery{Filter: filter})
		must(t, err)
		if page.DefaultsApplied != (id == defaults.ID && filter == nil) || page.SettingsApplied != (id == saved.ID && filter == nil) ||
			len(page.Items) != 1 || page.Items[0].RecordID != recordID || string(page.Items[0].Values["priority"]) != `"`+optionID+`"` ||
			page.Items[0].DisplayValues["priority"] != label || page.NextCursor != "" {
			t.Errorf("%s (temporary=%t) expected %s/%s/%s, got %+v", id, filter != nil, recordID, optionID, label, page)
		}
	}
	check(defaults.ID, nil, high, "high", "加急")
	check(saved.ID, nil, low, "low", "普通")
	checkSource := func(id string, want ...string) {
		t.Helper()
		page, err := repo.WorkItems.ReadRecordRelatedView(ctx, actor, local.ID, anchor.ID, id, workitemmodel.RecordPageQuery{})
		must(t, err)
		var got []string
		for _, row := range page.Items {
			got = append(got, row.RecordID)
		}
		if !slices.Equal(got, want) || page.NextCursor != "" || page.DefaultsApplied || page.SettingsApplied {
			t.Errorf("source filter %s returned %v, want %v", id, got, want)
		}
	}
	checkSource(urgent.ID, high)
	checkSource(overtime.ID, low)
	checkSource(tagged.ID, low)
	checkSource(exact.ID, high)
	readHours := func() workitemmodel.RecordRelatedViewPage {
		t.Helper()
		page, err := repo.WorkItems.QueryRecordRelatedView(ctx, actor, local.ID, anchor.ID, effort.ID, workitemmodel.RecordRelatedViewQuery{})
		must(t, err)
		return page
	}
	initial := readHours()
	want := map[string]string{high: "7", low: "9"}
	for _, row := range initial.Items {
		if got := string(row.Values["effort"]); got != want[row.RecordID] || got == "" {
			t.Fatalf("v1 effort for %s = %s, want %s", row.RecordID, got, want[row.RecordID])
		}
		delete(want, row.RecordID)
	}
	if len(want) != 0 {
		t.Fatalf("missing v1 rows %v", want)
	}
	publish := func(change func(*configmodel.ProjectDefinition)) {
		t.Helper()
		_, err := editViewFixtureDefinition(t, ctx, repo, admin, peer.ID, change)
		must(t, err)
	}
	// A second option taking the same name must not broaden an existing filter.
	publish(func(d *configmodel.ProjectDefinition) {
		for _, f := range d.Fields {
			if f.ID == "level" {
				f.Options[1].Label = "加急"
			}
		}
	})
	checkSource(urgent.ID, high)
	check(defaults.ID, nil, high, "high", "加急")
	check(saved.ID, nil, low, "low", "加急")
	// Swapping labels makes an accidental lookup by name select a different record.
	publish(func(d *configmodel.ProjectDefinition) {
		for _, f := range d.Fields {
			switch f.ID {
			case "level":
				f.Options[0].Label = "普通"
			case "tags":
				f.Options[0].Label, f.Options[1].Label = f.Options[1].Label, f.Options[0].Label
			}
		}
	})
	checkSource(tagged.ID, low)
	checkSource(exact.ID, high)
	check(defaults.ID, nil, high, "high", "普通")
	check(saved.ID, nil, low, "low", "加急")
	checkSource(urgent.ID, high)
	// Explicit filters use today's labels, even if the operand is identical
	// to the one stored in the definition or instance settings.
	check(defaults.ID, priority("普通"), high, "high", "普通")
	check(defaults.ID, priority("加急"), low, "low", "加急")
	check(saved.ID, priority("加急"), low, "low", "加急")
	check(saved.ID, priority("普通"), high, "high", "普通")

	// Replacing the list or updating the link picker leaves the binding intact.
	withScope := slices.Clone(binding)
	withScope[0].CandidateScope = &crossspacemodel.CrossSpaceCandidateScope{TitleContains: "交付"}
	replace(binding)
	check(defaults.ID, nil, high, "high", "普通")
	check(saved.ID, nil, low, "low", "加急")
	replace(withScope)
	check(defaults.ID, nil, high, "high", "普通")
	check(saved.ID, nil, low, "low", "加急")
	checkSource(urgent.ID, high)

	// Only a reset followed by a new save interprets the same operand afresh.
	put(&viewsmodel.RecordRelatedViewOperations{Filter: priority("普通")})
	check(saved.ID, nil, low, "low", "加急")
	put(&viewsmodel.RecordRelatedViewOperations{Filter: priority("普通"), SortColumnID: "title", SortDirection: "desc"})
	check(saved.ID, nil, low, "low", "加急")
	put(nil)
	put(&viewsmodel.RecordRelatedViewOperations{Filter: priority("普通"), SortColumnID: "title", SortDirection: "desc"})
	check(saved.ID, nil, high, "high", "普通")

	// Retire the time field before reusing its key. The links stay valid,
	// but no values or operation capabilities may survive for this column.
	publish(func(d *configmodel.ProjectDefinition) {
		d.Fields = slices.DeleteFunc(d.Fields, func(f configmodel.ProjectField) bool { return f.ID == "time" })
		d.Types[0].FieldBindings = slices.DeleteFunc(d.Types[0].FieldBindings, func(b configmodel.ProjectFieldBinding) bool { return b.FieldID == "time" })
	})
	checkRetired := func(ids ...string) {
		t.Helper()
		checkSource(overtime.ID)
		page := readHours()
		var got []string
		for _, row := range page.Items {
			got = append(got, row.RecordID)
			if row.Values["effort"] != nil || row.DisplayValues["effort"] != "" {
				t.Errorf("retired hours on %s returned %s / %q", row.RecordID, row.Values["effort"], row.DisplayValues["effort"])
			}
		}
		slices.Sort(got)
		slices.Sort(ids)
		if !slices.Equal(got, ids) {
			t.Errorf("remaining rows %v, want %v", got, ids)
		}
		for _, col := range append(slices.Clone(page.Columns), page.OperationColumns...) {
			if col.ID == "effort" {
				t.Errorf("retired column still available: %+v", col)
			}
		}
	}
	checkRetired(high, low)
	publish(func(d *configmodel.ProjectDefinition) {
		d.Fields = append(d.Fields, configmodel.ProjectField{ID: "cost", Key: "hours", Name: "费用", Kind: "number"})
		d.Types[0].FieldBindings = append(d.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "cost"})
	})
	expense := link("费用", `{"cost":999}`)
	checkRetired(high, low, expense)
	replace(withScope)
	checkRetired(high, low, expense)
	replace(binding)
	checkRetired(high, low, expense)
	check(defaults.ID, nil, high, "high", "普通")
	checkSource(urgent.ID, high)

	// Explicitly removing the slot and attaching the same relation captures
	// the current field ID for the key, without recreating the view or links.
	replace([]crossspacemodel.ProjectCrossSpaceFieldBinding{})
	replace(binding)
	check(defaults.ID, nil, low, "low", "加急")
	checkSource(urgent.ID, low)
	checkSource(overtime.ID, expense)
	checkSource(tagged.ID, high)
	checkSource(exact.ID, low)
	rebound := readHours()
	if len(rebound.Items) != 3 || !slices.ContainsFunc(rebound.Items, func(row workitemmodel.RecordRelatedViewItem) bool {
		return row.RecordID == expense && string(row.Values["effort"]) == "999" && row.DisplayValues["effort"] == "999"
	}) {
		t.Fatalf("newly bound column did not resolve cost: %+v", rebound)
	}
}
