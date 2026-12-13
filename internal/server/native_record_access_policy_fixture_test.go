package server_test

import (
	"context"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func previewViewFixtureTemplateForProject(t *testing.T, ctx context.Context, world *projectfixture.World, owner testworld.Actor,
	projectID string, template configmodel.Template,
) (configmodel.ProjectDefinitionPublishPreview, error) {
	t.Helper()
	actor := definitionActorForAPITest(t, owner)
	release, err := world.Definition.TemplateRelease(ctx, actor, template.ID, template.Revision)
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	if release.Definition == nil {
		t.Fatal("template did not have a project definition")
	}
	current, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	definition := *release.Definition
	definition.Revision = 0
	draft, err := world.Definition.SaveProjectDefinitionDraft(ctx, actor, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: definition,
	})
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	return world.Definition.PreviewProjectDefinitionDraft(ctx, actor, projectID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
}
