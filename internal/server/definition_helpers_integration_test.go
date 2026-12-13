package server_test

import (
	"context"
	"net/http"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func projectContent(config configmodel.ProjectConfig) configmodel.ProjectContentInput {
	return configmodel.ProjectContentInput{
		Revision: config.Revision, Modules: config.Modules, TaskTemplates: config.TaskTemplates,
		AutomationTemplates: config.AutomationTemplates, RecordNumberSeries: config.RecordNumberSeries,
	}
}

// definitionDraftHTTP edits one project's definition draft over HTTP.
type definitionDraftHTTP struct {
	h    configurationHTTP
	auth string
	path string
}

func publishAPITestTemplate(t *testing.T, world *projectfixture.World, actor testworld.Actor, spaceID string, configuration configmodel.ProjectDefinition) configmodel.Template {
	t.Helper()
	template, err := projectfixture.PublishTemplate(t.Context(), world.Definition, definitionActorForAPITest(t, actor), spaceID, configuration)
	must(t, err)
	return template
}

func createAPITestProjectFromTemplate(t *testing.T, ctx context.Context, world *projectfixture.World, actor testworld.Actor, input configmodel.CreateProjectInput, template configmodel.Template) (definitionmodel.Project, error) {
	t.Helper()
	input.TemplateID, input.TemplateRevision = template.ID, template.Revision
	return world.Definition.CreateProject(ctx, definitionActorForAPITest(t, actor), input)
}

func (h configurationHTTP) definitionDraft(auth, projectID string) definitionDraftHTTP {
	return definitionDraftHTTP{h: h, auth: auth, path: "/open/v1/projects/" + projectID + "/definition-draft"}
}

func (d definitionDraftHTTP) read() configmodel.ProjectDefinitionDraft {
	d.h.t.Helper()
	return configurationHTTPDecode[configmodel.ProjectDefinitionDraft](d.h, http.MethodGet, d.path, d.auth, nil, http.StatusOK)
}

// input addresses the given draft state with a replacement definition.
func (d definitionDraftHTTP) input(draft configmodel.ProjectDefinitionDraft, definition configmodel.ProjectDefinition) configmodel.SaveProjectDefinitionDraftInput {
	definition.Revision = 0
	return configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition}
}

// save replaces the current draft with the definition.
func (d definitionDraftHTTP) save(definition configmodel.ProjectDefinition) configmodel.ProjectDefinitionDraft {
	d.h.t.Helper()
	return configurationHTTPDecode[configmodel.ProjectDefinitionDraft](d.h, http.MethodPut, d.path, d.auth, d.input(d.read(), definition), http.StatusOK)
}

func (d definitionDraftHTTP) publish(draft configmodel.ProjectDefinitionDraft) configmodel.ProjectConfig {
	d.h.t.Helper()
	return configurationHTTPDecode[configmodel.ProjectConfig](d.h, http.MethodPost, d.path+":publish", d.auth,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}, http.StatusOK)
}

// createDefinedProject creates a blank project over HTTP and publishes the definition as its own.
func (h configurationHTTP) createDefinedProject(auth string, input configmodel.CreateProjectInput, definition configmodel.ProjectDefinition) definitionmodel.Project {
	h.t.Helper()
	project := configurationHTTPDecode[definitionmodel.Project](h, http.MethodPost, "/open/v1/projects", auth, input, http.StatusCreated)
	draft := h.definitionDraft(auth, project.ID)
	draft.publish(draft.save(definition))
	return project
}

// createDefinedProject creates a blank project in Definition and publishes the definition as its own.
func createDefinedProject(ctx context.Context, definitions *definition.Service, actor definitionbiz.Actor, input configmodel.CreateProjectInput, def configmodel.ProjectDefinition) (definitionmodel.Project, error) {
	project, err := definitions.CreateProject(ctx, actor, input)
	if err != nil {
		return definitionmodel.Project{}, err
	}
	_, err = publishAPITestDefinition(ctx, definitions, actor, project.ID, def)
	return project, err
}

func publishAPITestDefinition(ctx context.Context, definitions *definition.Service, actor definitionbiz.Actor, projectID string, def configmodel.ProjectDefinition) (configmodel.ProjectConfig, error) {
	current, err := definitions.ProjectDefinitionDraft(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	config, err := definitions.Config(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	def.Revision = 0
	draft, err := definitions.SaveProjectDefinitionDraft(ctx, actor, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: config.Revision, Configuration: def,
	})
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	return definitions.PublishProjectDefinitionDraft(ctx, actor, projectID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
}
