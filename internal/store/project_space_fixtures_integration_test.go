package store_test

import (
	"context"
	"strings"
	"sync"

	"ones.local/backend/internal/store"
)

// A project is created inside a space. Tests about a single project do not care which space it
// is in, so they create each project in a space of the same name, administered by the creator.
// A replayed or repeated creation with the same name reuses that space.
var projectTestSpaces sync.Map

type projectTestSpaceKey struct {
	repo                     *store.Store
	tenantID, memberID, name string
}

func projectTestSpace(ctx context.Context, repo *store.Store, actor store.Principal, name string) (string, error) {
	key := projectTestSpaceKey{repo: repo, tenantID: actor.TenantID, memberID: actor.MemberID, name: name}
	if spaceID, ok := projectTestSpaces.Load(key); ok {
		return spaceID.(string), nil
	}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), name)
	if err != nil {
		return "", err
	}
	spaceID, _ := projectTestSpaces.LoadOrStore(key, space.ID)
	return spaceID.(string), nil
}

// inProjectSpace sets the input's space to the project's own test space unless it names one.
func inProjectSpace(ctx context.Context, repo *store.Store, actor store.Principal, input store.CreateProjectInput) (store.CreateProjectInput, error) {
	if input.SpaceID != "" {
		return input, nil
	}
	spaceID, err := projectTestSpace(ctx, repo, actor, strings.TrimSpace(input.Name))
	input.SpaceID = spaceID
	return input, err
}

// createProjectInOwnSpace creates the project in its own test space unless the input names one.
func createProjectInOwnSpace(repo *store.Store, ctx context.Context, actor store.Principal, input store.CreateProjectInput) (store.Project, error) {
	input, err := inProjectSpace(ctx, repo, actor, input)
	if err != nil {
		return store.Project{}, err
	}
	return definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(actor), input)
}

// previewProjectInOwnSpace previews creation in the project's own test space unless the input names one.
func previewProjectInOwnSpace(repo *store.Store, ctx context.Context, actor store.Principal, input store.CreateProjectInput) (store.ProjectCreationPreview, error) {
	input, err := inProjectSpace(ctx, repo, actor, input)
	if err != nil {
		return store.ProjectCreationPreview{}, err
	}
	return definitionServiceForTest(repo).PreviewProjectCreation(ctx, definitionActorForTest(actor), input)
}
