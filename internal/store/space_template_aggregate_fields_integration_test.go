package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestAggregateFieldTemplatePersistenceOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	source, err := repo.CreateSpace(ctx, owner, "聚合字段模板来源")
	must(t, err)
	target, err := repo.CreateSpace(ctx, owner, "聚合字段同步目标")
	must(t, err)
	aggregate := store.SpaceAggregateField{ID: "delivery-summary", Key: "delivery-summary", Name: "交付摘要", FieldKind: "text",
		Mappings: []store.SpaceAggregateFieldMapping{{TypeID: "artifact", FieldID: "evidence"},
			{AnchorTypeID: "delivery", CrossSpaceFieldID: "supplier-output", FieldKey: "verification"}},
	}
	defaults := store.RecordRelatedViewOperations{
		Filter:       &store.RecordQueryFilter{FieldID: aggregate.ID, Operator: "is_set"},
		SortColumnID: aggregate.ID, SortDirection: "asc", GroupColumnID: "title",
	}
	definitions := store.SpaceConfiguration{
		Revision: 1,
		Types: []store.SpaceType{
			{ID: "delivery", Key: "delivery", Name: "交付", DetailFormID: "delivery-detail",
				FieldBindings:    []store.SpaceFieldBinding{{FieldID: "evidence"}},
				CrossSpaceFields: []store.SpaceCrossSpaceField{{ID: "supplier-output", Name: "供应方交付", Contexts: []string{"detail"}}}},
			{ID: "artifact", Key: "artifact", Name: "交付物", FieldBindings: []store.SpaceFieldBinding{{FieldID: "evidence"}}},
		},
		Fields:          []store.SpaceField{{ID: "evidence", Key: "evidence", Name: "证据", Kind: "text"}},
		AggregateFields: []store.SpaceAggregateField{aggregate},
		Relations:       []store.Relation{{ID: "artifacts", Name: "交付物", ReverseName: "来源交付", SourceTypeID: "delivery", TargetTypeID: "artifact"}},
		Forms: []store.SpaceForm{{ID: "delivery-detail", Key: "delivery-detail", Name: "交付详情", Context: "detail", TypeID: "delivery",
			Fields: []store.SpaceFormField{{FieldID: "evidence"}},
			DetailLayout: &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{{ID: "overview", Name: "概况",
				Groups: []store.SpaceDetailGroup{{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}}}, RelatedViews: []store.SpaceDetailRelatedView{{
					ID: "outputs", Name: "关联交付物",
					Sources: []store.SpaceDetailRelatedViewSource{{ID: "local", Name: "本项目", RelationID: "artifacts", Direction: "outbound"},
						{ID: "remote", Name: "供应方项目", CrossSpaceFieldID: "supplier-output"}},
					Columns:           []store.SpaceRelatedViewColumn{{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: aggregate.ID}},
					DefaultOperations: &defaults,
				}}}}},
		}},
	}
	assertConfig := func(config *store.SpaceConfiguration, expected store.SpaceAggregateField) {
		t.Helper()
		if config == nil || !reflect.DeepEqual(config.AggregateFields, []store.SpaceAggregateField{expected}) || len(config.Forms) != 1 {
			t.Fatalf("aggregate field configuration was lost or changed: %+v", config)
		}
		view := config.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
		if !slices.ContainsFunc(view.Columns, func(column store.SpaceRelatedViewColumn) bool { return column.AggregateFieldID == expected.ID }) {
			t.Fatalf("form lost its aggregate field reference: %+v", view.Columns)
		}
		if !reflect.DeepEqual(view.DefaultOperations, &defaults) {
			t.Fatalf("form lost or changed its default operations: %+v, want %+v", view.DefaultOperations, defaults)
		}
	}
	sourceRelease := publishAccessPolicyRelease(t, repo, owner, source.ID, definitions)
	assertConfig(&sourceRelease.Configuration, aggregate)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "聚合字段来源项目", SpaceID: source.ID, SpaceReleaseRevision: sourceRelease.Revision})
	must(t, err)
	capture, err := repo.PreviewProjectTemplateCapture(ctx, owner, project.ID, true)
	must(t, err)
	assertConfig(capture.SpaceConfiguration, aggregate)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{ProjectID: project.ID, Name: "聚合字段采集模板",
		IndependentDefinitions: true, DraftOnly: true, CapturePreviewHash: capture.PreviewHash})
	must(t, err)
	v1, err := repo.PublishTemplateDraft(ctx, owner, template.ID, 1)
	must(t, err)
	assertConfig(v1.SpaceConfiguration, aggregate)

	copyInput := store.TemplateSpaceCopyInput{Name: "聚合字段空间副本"}
	preview, err := repo.PreviewTemplateSpaceCopy(ctx, owner, template.ID, v1.Revision, copyInput)
	must(t, err)
	if preview.AggregateFields != 1 {
		t.Fatalf("space copy preview did not count the aggregate: %+v", preview)
	}
	copy, err := repo.CopyTemplateToSpace(ctx, owner, template.ID, v1.Revision, copyInput, "")
	must(t, err)
	copyRelease, err := repo.SpaceRelease(ctx, owner, copy.Space.ID, copy.Template.SpaceReleaseRevision)
	must(t, err)
	assertConfig(&copyRelease.Configuration, aggregate)

	input := store.SpaceTemplateImportInput{SourceTemplateID: template.ID, SourceTemplateRevision: v1.Revision, ExpectedDraftRevision: 1,
		FollowSource: true, Selections: []store.SpaceDefinitionRef{{Kind: "form", ID: "delivery-detail"}},
	}
	importPreview, err := repo.PreviewSpaceTemplateImport(ctx, owner, target.ID, input)
	must(t, err)
	if !importPreview.CanImport {
		t.Fatalf("aggregate dependency blocked linked import: %+v", importPreview)
	}
	imported, err := repo.ImportSpaceTemplate(ctx, owner, target.ID, input, importPreview.PreviewHash)
	must(t, err)
	assertConfig(&imported, aggregate)
	imported.AggregateFields[0].Name = "本地修改"
	_, err = repo.SaveSpaceDraft(ctx, owner, target.ID, imported)
	requireDomainError(t, err, http.StatusConflict, "space_template_sync_definition_locked")

	draft, err := repo.TemplateDraft(ctx, owner, template.ID)
	must(t, err)
	aggregate.Name = "新版交付摘要"
	draft.SpaceConfiguration.AggregateFields[0].Name = aggregate.Name
	defaults.SortDirection = "desc"
	draft.SpaceConfiguration.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.SortDirection = defaults.SortDirection
	saved, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, SpaceConfiguration: draft.SpaceConfiguration,
	})
	must(t, err)
	v2, err := repo.PublishTemplateDraft(ctx, owner, template.ID, saved.DraftRevision)
	must(t, err)
	assertConfig(v2.SpaceConfiguration, aggregate)
	instantiated, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "聚合字段模板项目", SpaceID: source.ID, TemplateID: template.ID, TemplateRevision: v1.Revision,
	})
	must(t, err)
	projectConfig, err := repo.Config(ctx, owner, instantiated.ID)
	must(t, err)
	upgrade := store.ProjectTemplateUpgradeInput{TemplateRevision: v2.Revision, ExpectedRevision: projectConfig.Revision, Sections: []string{"spaceConfiguration"}}
	upgradePreview, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, instantiated.ID, upgrade)
	must(t, err)
	requireTemplateUpgradeReady(t, upgradePreview)
	upgraded, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, instantiated.ID, upgrade, upgradePreview.PreviewHash)
	must(t, err)
	if upgraded.DefinitionSource == nil || upgraded.DefinitionSource.TemplateRevision != v2.Revision {
		t.Fatalf("the upgraded project did not adopt the selected template version: %+v", upgraded.DefinitionSource)
	}
	upgradedCapture, err := repo.PreviewProjectTemplateCapture(ctx, owner, instantiated.ID, true)
	must(t, err)
	assertConfig(upgradedCapture.SpaceConfiguration, aggregate)

	runSpaceTemplateSync(t, repo, true)
	checkSpaceTemplateSyncLink(t, repo, owner, target.ID, "current", v2.Revision, v2.Revision)
	synced, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	assertConfig(&synced, aggregate)
}
