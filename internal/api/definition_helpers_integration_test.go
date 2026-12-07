package api_test

import (
	"context"
	"net/http"

	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/store"
)

// definitionDraftHTTP edits one project's definition draft over HTTP.
type definitionDraftHTTP struct {
	h    configurationHTTP
	auth string
	path string
}

func (h configurationHTTP) definitionDraft(auth, projectID string) definitionDraftHTTP {
	return definitionDraftHTTP{h: h, auth: auth, path: "/open/v1/projects/" + projectID + "/definition-draft"}
}

func (d definitionDraftHTTP) read() store.ProjectDefinitionDraft {
	d.h.t.Helper()
	return configurationHTTPDecode[store.ProjectDefinitionDraft](d.h, http.MethodGet, d.path, d.auth, nil, http.StatusOK)
}

// input addresses the given draft state with a replacement definition.
func (d definitionDraftHTTP) input(draft store.ProjectDefinitionDraft, definition store.ProjectDefinition) store.SaveProjectDefinitionDraftInput {
	definition.Revision = 0
	return store.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition}
}

// save replaces the current draft with the definition.
func (d definitionDraftHTTP) save(definition store.ProjectDefinition) store.ProjectDefinitionDraft {
	d.h.t.Helper()
	return configurationHTTPDecode[store.ProjectDefinitionDraft](d.h, http.MethodPut, d.path, d.auth, d.input(d.read(), definition), http.StatusOK)
}

func (d definitionDraftHTTP) publish(draft store.ProjectDefinitionDraft) store.ProjectConfig {
	d.h.t.Helper()
	return configurationHTTPDecode[store.ProjectConfig](d.h, http.MethodPost, d.path+":publish", d.auth,
		store.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}, http.StatusOK)
}

// createDefinedProject creates a blank project over HTTP and publishes the definition as its own.
func (h configurationHTTP) createDefinedProject(auth string, input store.CreateProjectInput, definition store.ProjectDefinition) store.Project {
	h.t.Helper()
	project := configurationHTTPDecode[store.Project](h, http.MethodPost, "/open/v1/projects", auth, input, http.StatusCreated)
	draft := h.definitionDraft(auth, project.ID)
	draft.publish(draft.save(definition))
	return project
}

// createDefinedProject creates a blank project in Definition and publishes the definition as its own.
func createDefinedProject(ctx context.Context, definitions *definition.Service, actor definition.Actor, input store.CreateProjectInput, def store.ProjectDefinition) (store.Project, error) {
	project, err := definitions.CreateProject(ctx, actor, input)
	if err != nil {
		return store.Project{}, err
	}
	current, err := definitions.ProjectDefinitionDraft(ctx, actor, project.ID)
	if err != nil {
		return store.Project{}, err
	}
	def.Revision = 0
	draft, err := definitions.SaveProjectDefinitionDraft(ctx, actor, project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: def,
	})
	if err != nil {
		return store.Project{}, err
	}
	_, err = definitions.PublishProjectDefinitionDraft(ctx, actor, project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	return project, err
}
