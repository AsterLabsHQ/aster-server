package server_test

import (
	"context"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func fieldQueryCaller(t *testing.T, actor testworld.Actor) workitemquery.Caller {
	t.Helper()
	caller := workItemActorForAPITest(t, actor)
	return workitemquery.Caller{Subject: caller.Subject, InstallationTokenDigest: caller.Bearer.TokenDigest()}
}

func fieldTemplateDefinition(t *testing.T, world *projectfixture.World, actor testworld.Actor, template configmodel.Template) configmodel.ProjectDefinition {
	t.Helper()
	release, err := world.Definition.TemplateRelease(t.Context(), definitionActorForAPITest(t, actor), template.ID, template.Revision)
	must(t, err)
	if release.Definition == nil {
		t.Fatal("published template has no project definition")
	}
	definition := *release.Definition
	definition.Revision = 0
	return definition
}

func adoptFieldTemplate(t *testing.T, ctx context.Context, world *projectfixture.World, actor testworld.Actor,
	projectID string, projectRevision int64, template configmodel.Template,
) (configmodel.ProjectConfig, error) {
	t.Helper()
	caller := definitionActorForAPITest(t, actor)
	current, err := world.Definition.Config(ctx, caller, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	if current.Revision != projectRevision {
		return configmodel.ProjectConfig{}, errs.Conflict("stale_config_revision", "project configuration changed during test setup")
	}
	return publishAPITestDefinition(ctx, world.Definition, caller, projectID, fieldTemplateDefinition(t, world, actor, template))
}

func previewFieldTemplate(t *testing.T, ctx context.Context, world *projectfixture.World, actor testworld.Actor,
	projectID string, template configmodel.Template,
) (configmodel.ProjectDefinitionPublishPreview, error) {
	t.Helper()
	caller := definitionActorForAPITest(t, actor)
	current, err := world.Definition.ProjectDefinitionDraft(ctx, caller, projectID)
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	config, err := world.Definition.Config(ctx, caller, projectID)
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	saved, err := world.Definition.SaveProjectDefinitionDraft(ctx, caller, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: config.Revision, Configuration: fieldTemplateDefinition(t, world, actor, template),
	})
	if err != nil {
		return configmodel.ProjectDefinitionPublishPreview{}, err
	}
	return world.Definition.PreviewProjectDefinitionDraft(ctx, caller, projectID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
	})
}
