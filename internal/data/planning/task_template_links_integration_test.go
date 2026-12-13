package planning_test

import (
	"context"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTaskTemplateLinksOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	_ = testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_ = testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "内容制作工序关联")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "角色制作模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	single := 1
	definitions := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "asset", Key: "asset", Name: "资产", RoleIDs: []string{"modeler", "rigger"}},
			{ID: "model", Key: "model", Name: "建模任务", IsTask: true,
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "model-access", Name: "资产建模角色可见", Match: "always",
					RelatedParticipants: []configmodel.WorkItemRelatedParticipant{{RelationID: "asset_models", Direction: "reverse", RoleIDs: []string{"modeler"}}}}}},
			{ID: "rig", Key: "rig", Name: "绑定任务", IsTask: true,
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "rig-access", Name: "资产绑定角色或建模任务参与者可见", Match: "always",
					RelatedParticipants: []configmodel.WorkItemRelatedParticipant{{RelationID: "asset_rigs", Direction: "reverse", RoleIDs: []string{"rigger"}},
						{RelationID: "model_rigs", Direction: "reverse"}}}}},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "modeler", Key: "modeler", Name: "建模负责人"}, {ID: "rigger", Key: "rigger", Name: "绑定负责人"}},
		Relations: []configmodel.Relation{
			{ID: "asset_models", Name: "建模资产工序", ReverseName: "建模所属资产", SourceTypeID: "asset", TargetTypeID: "model"},
			{ID: "asset_rigs", Name: "绑定资产工序", ReverseName: "绑定所属资产", SourceTypeID: "asset", TargetTypeID: "rig", SourceMax: &single},
			{ID: "model_rigs", Name: "下游绑定", ReverseName: "待绑定模型", SourceTypeID: "model", TargetTypeID: "rig"},
		},
	}
	pack := []configmodel.TaskTemplate{{ID: "asset-pack", Name: "角色的建模与绑定工序", ParentTypeID: "asset", DefaultOnCreate: true,
		Items: []configmodel.TaskTemplateItem{
			{ID: "rig-step", Title: "绑定角色", TypeID: "rig", AssigneeRoleID: "rigger", DependsOn: []string{"model-step"},
				InitialLinks: []configmodel.TaskTemplateInitialLink{{RelationID: "asset_rigs", Direction: "reverse"},
					{RelationID: "model_rigs", Direction: "reverse", TargetItemID: "model-step"}}},
			{ID: "model-step", Title: "建模角色", TypeID: "model", AssigneeRoleID: "modeler",
				InitialLinks: []configmodel.TaskTemplateInitialLink{{RelationID: "asset_models", Direction: "reverse"}}},
		}},
	}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definitions, TaskTemplates: &pack,
	})
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	pack[0].Items[1].Title = "新版建模工序"
	newDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, TaskTemplates: &pack,
	})
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: newDraft.DraftRevision})
	must(t, err)
}
