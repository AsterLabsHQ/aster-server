package store_test

import (
	"context"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestTaskTemplateLinksOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	_ = store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	_ = store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "内容制作工序关联")
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "角色制作模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	single := 1
	definitions := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "asset", Key: "asset", Name: "资产", RoleIDs: []string{"modeler", "rigger"}},
			{ID: "model", Key: "model", Name: "建模任务", IsTask: true,
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "model-access", Name: "资产建模角色可见", Match: "always",
					RelatedParticipants: []store.WorkItemRelatedParticipant{{RelationID: "asset_models", Direction: "reverse", RoleIDs: []string{"modeler"}}}}}},
			{ID: "rig", Key: "rig", Name: "绑定任务", IsTask: true,
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "rig-access", Name: "资产绑定角色或建模任务参与者可见", Match: "always",
					RelatedParticipants: []store.WorkItemRelatedParticipant{{RelationID: "asset_rigs", Direction: "reverse", RoleIDs: []string{"rigger"}},
						{RelationID: "model_rigs", Direction: "reverse"}}}}},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "modeler", Key: "modeler", Name: "建模负责人"}, {ID: "rigger", Key: "rigger", Name: "绑定负责人"}},
		Relations: []store.Relation{
			{ID: "asset_models", Name: "建模资产工序", ReverseName: "建模所属资产", SourceTypeID: "asset", TargetTypeID: "model"},
			{ID: "asset_rigs", Name: "绑定资产工序", ReverseName: "绑定所属资产", SourceTypeID: "asset", TargetTypeID: "rig", SourceMax: &single},
			{ID: "model_rigs", Name: "下游绑定", ReverseName: "待绑定模型", SourceTypeID: "model", TargetTypeID: "rig"},
		},
	}
	pack := []store.TaskTemplate{{ID: "asset-pack", Name: "角色的建模与绑定工序", ParentTypeID: "asset", DefaultOnCreate: true,
		Items: []store.TaskTemplateItem{
			{ID: "rig-step", Title: "绑定角色", TypeID: "rig", AssigneeRoleID: "rigger", DependsOn: []string{"model-step"},
				InitialLinks: []store.TaskTemplateInitialLink{{RelationID: "asset_rigs", Direction: "reverse"},
					{RelationID: "model_rigs", Direction: "reverse", TargetItemID: "model-step"}}},
			{ID: "model-step", Title: "建模角色", TypeID: "model", AssigneeRoleID: "modeler",
				InitialLinks: []store.TaskTemplateInitialLink{{RelationID: "asset_models", Direction: "reverse"}}},
		}},
	}
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions, TaskTemplates: &pack,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	pack[0].Items[1].Title = "新版建模工序"
	newDraft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, TaskTemplates: &pack,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: newDraft.DraftRevision})
	must(t, err)
}
