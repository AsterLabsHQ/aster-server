package planning_test

import (
	"context"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPlanningTaskTemplateScenariosOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	conn := pgfixture.Open(t, ctx)
	store := attachmentfixture.Open(t, nil)
	world := projectfixture.New(conn, store.WorkItemOption())
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}

	t.Run("task template inheritance and atomic application", func(t *testing.T) {
		exerciseTaskTemplates(t, conn, world, actor)
	})
	t.Run("task template defaults and runtime inputs", func(t *testing.T) {
		exerciseTaskTemplateDefaults(t, conn, world, store, actor)
	})
	t.Run("conditional task template selection and authorization", func(t *testing.T) {
		exerciseTaskTemplateCreateConditions(t, conn, world, actor)
	})
	t.Run("task template availability redacts protected required inputs", func(t *testing.T) {
		exerciseTaskTemplateAvailability(t, world, actor)
	})
	t.Run("task templates inherit parent roles and select workflows", func(t *testing.T) {
		exerciseTaskTemplateRoleWorkflows(t, world, actor)
	})
}

func createTaskTemplateProject(t *testing.T, world *projectfixture.World, owner testworld.Actor, name, templateID string) definitionmodel.Project {
	t.Helper()
	ctx := t.Context()
	actor := definitionActorForTest(owner)
	space, err := world.Definition.CreateSpace(ctx, actor, name)
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, actor, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: templateID})
	must(t, err)
	return project
}

func projectContent(config configmodel.ProjectConfig) configmodel.ProjectContentInput {
	return configmodel.ProjectContentInput{Revision: config.Revision, Modules: config.Modules, TaskTemplates: config.TaskTemplates,
		AutomationTemplates: config.AutomationTemplates, RecordNumberSeries: config.RecordNumberSeries}
}

func previewPlannedDefinition(ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string,
	configuration configmodel.ProjectDefinition,
) (configmodel.ProjectDefinitionPublishPreview, error) {
	actor := definitionActorForTest(owner)
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	draft, err = world.Definition.SaveProjectDefinitionDraft(ctx, actor, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: configuration,
	})
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	return world.Definition.PreviewProjectDefinitionDraft(ctx, actor, projectID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
}
