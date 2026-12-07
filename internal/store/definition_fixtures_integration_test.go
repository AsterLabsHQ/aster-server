package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

// Projects own their definitions. Integration tests still often author one definition and give it
// to several projects, or change it and publish the change to a project. A definition book keeps,
// per space, the definition a test is authoring and the versions it has published. Giving a
// version to a project saves and publishes it as that project's own definition draft, so the
// project goes through the real validation and publication path.

type definitionVersion struct {
	Revision      int64
	DraftRevision int64
	PublishedAt   time.Time
	Configuration store.ProjectDefinition
}

type definitionBook struct {
	mu        sync.Mutex
	draft     store.ProjectDefinition
	versions  []definitionVersion
	templates map[int64]store.Template // version revision -> published template carrying it
}

var (
	definitionBooks  sync.Map // tenant/space -> *definitionBook
	definitionSpaces sync.Map // tenant/project -> space
)

// bookFor returns the space's definition book. An empty definition book starts at
// draft revision 1 with empty definition collections.
func bookFor(actor store.Principal, spaceID string) *definitionBook {
	book, _ := definitionBooks.LoadOrStore(actor.TenantID+"/"+spaceID, &definitionBook{draft: store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{}, Fields: []store.ProjectField{}, Roles: []store.ProjectRoleDefinition{},
		Relations: []store.Relation{}, Workflows: []store.ProjectWorkflow{}, Forms: []store.ProjectForm{},
	}})
	return book.(*definitionBook)
}

func cloneDefinition(definition store.ProjectDefinition) store.ProjectDefinition {
	encoded, err := json.Marshal(definition)
	if err != nil {
		panic(err)
	}
	var clone store.ProjectDefinition
	if err := json.Unmarshal(encoded, &clone); err != nil {
		panic(err)
	}
	return clone
}

// definitionFixtureDraft returns the definition the test is authoring for spaceID.
func definitionFixtureDraft(_ context.Context, _ *store.Store, actor store.Principal, spaceID string) (store.ProjectDefinition, error) {
	book := bookFor(actor, spaceID)
	book.mu.Lock()
	defer book.mu.Unlock()
	return cloneDefinition(book.draft), nil
}

// saveDefinitionFixtureDraft replaces the authored definition, normalizing it like a draft save.
func saveDefinitionFixtureDraft(_ context.Context, _ *store.Store, actor store.Principal, spaceID string, draft store.ProjectDefinition) (store.ProjectDefinition, error) {
	book := bookFor(actor, spaceID)
	book.mu.Lock()
	defer book.mu.Unlock()
	if draft.Revision != book.draft.Revision {
		return store.ProjectDefinition{}, &store.Error{Code: "stale_definition_fixture_revision", Message: "stale draft", Status: 409}
	}
	draft = cloneDefinition(draft)
	if err := store.NormalizeDefinitionForTest(&draft); err != nil {
		return store.ProjectDefinition{}, err
	}
	draft.Revision = book.draft.Revision + 1
	book.draft = draft
	return cloneDefinition(draft), nil
}

// publishDefinitionFixtureDraft validates the authored definition and records it as the next version.
func publishDefinitionFixtureDraft(_ context.Context, _ *store.Store, actor store.Principal, spaceID string, draftRevision int64) (definitionVersion, error) {
	book := bookFor(actor, spaceID)
	book.mu.Lock()
	defer book.mu.Unlock()
	if draftRevision != book.draft.Revision {
		return definitionVersion{}, &store.Error{Code: "stale_definition_fixture_revision", Message: "stale draft", Status: 409}
	}
	definition := cloneDefinition(book.draft)
	if err := store.ValidateDefinitionForTest(&definition); err != nil {
		return definitionVersion{}, err
	}
	version := definitionVersion{Revision: int64(len(book.versions) + 1), DraftRevision: draftRevision,
		PublishedAt: time.Now().UTC(), Configuration: definition}
	book.versions = append(book.versions, version)
	return version, nil
}

func definitionVersionAt(actor store.Principal, spaceID string, revision int64) (definitionVersion, error) {
	book := bookFor(actor, spaceID)
	book.mu.Lock()
	defer book.mu.Unlock()
	if revision < 1 || int(revision) > len(book.versions) {
		return definitionVersion{}, fmt.Errorf("space %s has no definition version %d", spaceID, revision)
	}
	version := book.versions[revision-1]
	version.Configuration = cloneDefinition(version.Configuration)
	return version, nil
}

func publishDefinitionFixture(t *testing.T, repo *store.Store, actor store.Principal, spaceID string, draft store.ProjectDefinition) definitionVersion {
	t.Helper()
	current, err := definitionFixtureDraft(t.Context(), repo, actor, spaceID)
	must(t, err)
	draft.Revision = current.Revision
	saved, err := saveDefinitionFixtureDraft(t.Context(), repo, actor, spaceID, draft)
	must(t, err)
	version, err := publishDefinitionFixtureDraft(t.Context(), repo, actor, spaceID, saved.Revision)
	must(t, err)
	return version
}

// reviseWorkflow changes a workflow's published flow by renaming its first status, so work items
// pinned to the earlier flow have a new flow to migrate to.
func reviseWorkflow(workflow *store.ProjectWorkflow) {
	workflow.Statuses = slices.Clone(workflow.Statuses)
	workflow.Statuses[0].Name += "（新版）"
}

// editProjectDefinition changes the project's current definition and publishes the change.
func editProjectDefinition(ctx context.Context, repo *store.Store, actor store.Principal, projectID string, edit func(*store.ProjectDefinition)) (store.ProjectConfig, error) {
	draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID)
	if err != nil {
		return store.ProjectConfig{}, err
	}
	definition := cloneDefinition(draft.Configuration)
	edit(&definition)
	return publishProjectDefinition(ctx, repo, actor, projectID, definition)
}

// publishToProject records the definition as the definition book's next version and publishes it to
// the project, returning the project's new configuration revision.
func publishToProject(t *testing.T, repo *store.Store, actor store.Principal, project store.Project, draft store.ProjectDefinition) store.ProjectConfig {
	t.Helper()
	publishDefinitionFixture(t, repo, actor, project.SpaceID, draft)
	config, err := publishProjectDefinition(t.Context(), repo, actor, project.ID, draft)
	must(t, err)
	return config
}

// publishProjectDefinition saves and publishes definition as the project's own definition, based on
// the project's current configuration revision.
func publishProjectDefinition(ctx context.Context, repo *store.Store, actor store.Principal, projectID string, definition store.ProjectDefinition) (store.ProjectConfig, error) {
	current, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID)
	if err != nil {
		return store.ProjectConfig{}, err
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), projectID)
	if err != nil {
		return store.ProjectConfig{}, err
	}
	definition = cloneDefinition(definition)
	definition.Revision = 0
	draft, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID, store.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: config.Revision, Configuration: definition})
	if err != nil {
		return store.ProjectConfig{}, err
	}
	return definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})
}

// createProjectFromDefinition creates a project in input.SpaceID from a template carrying the
// space's definition version, the way a team starts a project, so the project's first
// configuration revision already holds its own copy of the definition.
func createProjectFromDefinition(ctx context.Context, repo *store.Store, actor store.Principal, input store.CreateProjectInput, revision int64) (store.Project, error) {
	template, err := definitionTemplate(ctx, repo, actor, input.SpaceID, revision)
	if err != nil {
		return store.Project{}, err
	}
	input.TemplateID, input.TemplateRevision = template.ID, template.Revision
	project, err := createProjectInOwnSpace(repo, ctx, actor, input)
	if err != nil {
		return store.Project{}, err
	}
	definitionSpaces.Store(actor.TenantID+"/"+project.ID, input.SpaceID)
	return project, nil
}

// templateDraftRevision returns a template's current draft revision.
func templateDraftRevision(t *testing.T, repo *store.Store, actor store.Principal, templateID string) int64 {
	t.Helper()
	draft, err := definitionServiceForTest(repo).TemplateDraft(t.Context(), definitionActorForTest(actor), templateID)
	must(t, err)
	return draft.DraftRevision
}

// definitionProjectInput is the project creation input that starts a project in spaceID from the
// template carrying the space's definition version.
func definitionProjectInput(t *testing.T, repo *store.Store, actor store.Principal, name, spaceID string, revision int64) store.CreateProjectInput {
	t.Helper()
	template, err := definitionTemplate(t.Context(), repo, actor, spaceID, revision)
	must(t, err)
	return store.CreateProjectInput{Name: name, SpaceID: spaceID, TemplateID: template.ID, TemplateRevision: template.Revision}
}

// definitionTemplate returns the space template that carries a definition version, publishing it
// on first use.
func definitionTemplate(ctx context.Context, repo *store.Store, actor store.Principal, spaceID string, revision int64) (store.Template, error) {
	book := bookFor(actor, spaceID)
	book.mu.Lock()
	template, ok := book.templates[revision]
	book.mu.Unlock()
	if ok {
		return template, nil
	}
	template, err := createTemplateFromDefinition(ctx, repo, actor, store.CreateTemplateInput{
		Name: fmt.Sprintf("定义版本 %d", revision), SpaceID: spaceID}, revision)
	if err != nil {
		return store.Template{}, err
	}
	book.mu.Lock()
	defer book.mu.Unlock()
	if book.templates == nil {
		book.templates = make(map[int64]store.Template)
	}
	book.templates[revision] = template
	return template, nil
}

// publishDefinitionFixtureToProject publishes a definition version of the project's space as the project's own.
func publishDefinitionFixtureToProject(ctx context.Context, repo *store.Store, actor store.Principal, projectID string, expectedRevision, revision int64) (store.ProjectConfig, error) {
	space, ok := definitionSpaces.Load(actor.TenantID + "/" + projectID)
	if !ok {
		return store.ProjectConfig{}, fmt.Errorf("project %s was not created from a definition version", projectID)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), projectID)
	if err != nil {
		return store.ProjectConfig{}, err
	}
	if config.Revision != expectedRevision {
		return store.ProjectConfig{}, &store.Error{Code: "stale_config_revision", Message: "stale configuration", Status: 409}
	}
	version, err := definitionVersionAt(actor, space.(string), revision)
	if err != nil {
		return store.ProjectConfig{}, err
	}
	return publishProjectDefinition(ctx, repo, actor, projectID, version.Configuration)
}

func sampleProjectDefinition() store.ProjectDefinition {
	return store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{
			{ID: "bug", Key: "bug", Name: "  缺陷  ",
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "priority", Required: true, DefaultValue: json.RawMessage(`"urgent"`)}, {FieldID: "evidence"}},
				RoleIDs:       []string{"developer", "qa"}, WorkflowIDs: []string{"regular", "hotfix"}, DefaultWorkflowID: "regular"},
			{ID: "requirement", Key: "requirement", Name: "需求",
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "priority", DefaultValue: json.RawMessage(`"normal"`)}}, RoleIDs: []string{"developer"}},
		},
		Fields: []store.ProjectField{
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []store.Option{{ID: "urgent", Label: "紧急"}, {ID: "normal", Label: "普通"}}},
			{ID: "evidence", Key: "evidence", Name: "验证意见", Kind: "text"},
		},
		Roles:     []store.ProjectRoleDefinition{{ID: "developer", Key: "developer", Name: "开发", Multiple: true}, {ID: "qa", Key: "qa", Name: "质量确认"}},
		Relations: []store.Relation{{ID: "issue_requirement", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement", TargetFieldID: "priority", TargetOptionID: "urgent"}},
		Workflows: []store.ProjectWorkflow{
			{ID: "regular", Key: "regular", Name: "常规处理", InitialStatusID: "open", Statuses: []store.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []store.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
			{ID: "hotfix", Key: "hotfix", Name: "紧急修复", InitialStatusID: "open", Statuses: []store.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已通过", Category: "done"},
			}, Transitions: []store.ProjectWorkflowTransition{{From: "open", To: "closed", RoleIDs: []string{"qa"}, FormID: "verify"}}},
		},
		Forms: []store.ProjectForm{{ID: "verify", Key: "verify", Name: "验证表单", TypeID: "bug", Context: "transition", Fields: []store.ProjectFormField{{FieldID: "evidence", Required: true}}}},
	}
}

// projectContent is the project content part of a configuration, which projects edit directly.
func projectContent(config store.ProjectConfig) store.ProjectContentInput {
	return store.ProjectContentInput{Revision: config.Revision, Modules: config.Modules, TaskTemplates: config.TaskTemplates,
		AutomationTemplates: config.AutomationTemplates, RecordNumberSeries: config.RecordNumberSeries}
}

// definitionPreview summarizes the publish preview of giving a project a definition version.
type definitionPreview struct {
	ProjectRevision  int64
	Issues           []store.ConfigurationIssue
	AddedTypeIDs     []string
	UpdatedTypeIDs   []string
	RemovedTypeIDs   []string
	DisabledTypeIDs  []string
	ReenabledTypeIDs []string
}

// previewDefinitionFixturePublication saves a definition version of the project's space as the project's draft and
// previews publishing it.
func previewDefinitionFixturePublication(ctx context.Context, repo *store.Store, actor store.Principal, projectID string, revision int64) (definitionPreview, error) {
	space, ok := definitionSpaces.Load(actor.TenantID + "/" + projectID)
	if !ok {
		return definitionPreview{}, fmt.Errorf("project %s was not created from a definition version", projectID)
	}
	version, err := definitionVersionAt(actor, space.(string), revision)
	if err != nil {
		return definitionPreview{}, err
	}
	current, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID)
	if err != nil {
		return definitionPreview{}, err
	}
	before := current.Configuration
	definition := cloneDefinition(version.Configuration)
	definition.Revision = 0
	draft, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID, store.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: definition})
	if err != nil {
		return definitionPreview{}, err
	}
	published, err := definitionServiceForTest(repo).PreviewProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID, store.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})
	if err != nil {
		return definitionPreview{}, err
	}
	preview := definitionPreview{ProjectRevision: draft.BaseProjectRevision, Issues: []store.ConfigurationIssue{}}
	for _, issue := range published.Issues {
		preview.Issues = append(preview.Issues, store.ConfigurationIssue{Code: issue.Code, Message: issue.Message})
	}
	updated := map[string]bool{}
	for _, change := range published.Changes {
		if change.Kind != "type" {
			continue
		}
		switch change.Action {
		case "added":
			preview.AddedTypeIDs = append(preview.AddedTypeIDs, change.ID)
		case "removed":
			preview.RemovedTypeIDs = append(preview.RemovedTypeIDs, change.ID)
		default:
			updated[change.ID] = true
		}
	}
	for _, impact := range published.AffectedTypes {
		if !slices.Contains(preview.AddedTypeIDs, impact.TypeID) && !slices.Contains(preview.RemovedTypeIDs, impact.TypeID) {
			updated[impact.TypeID] = true
		}
	}
	preview.UpdatedTypeIDs = slices.Sorted(maps.Keys(updated))
	previous := map[string]bool{}
	for _, kind := range before.Types {
		previous[kind.ID] = kind.Disabled
	}
	for _, kind := range version.Configuration.Types {
		if disabled, existed := previous[kind.ID]; existed && kind.Disabled && !disabled {
			preview.DisabledTypeIDs = append(preview.DisabledTypeIDs, kind.ID)
		} else if existed && !kind.Disabled && disabled {
			preview.ReenabledTypeIDs = append(preview.ReenabledTypeIDs, kind.ID)
		}
	}
	return preview, nil
}

func hasDefinitionPublicationIssue(preview definitionPreview, code string) bool {
	return slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool { return issue.Code == code })
}

// createTemplateFromDefinition creates a template in input.SpaceID whose definition is a version of
// the space's authored definition, publishing it unless input asks for a draft only.
func createTemplateFromDefinition(ctx context.Context, repo *store.Store, actor store.Principal, input store.CreateTemplateInput, revision int64) (store.Template, error) {
	version, err := definitionVersionAt(actor, input.SpaceID, revision)
	if err != nil {
		return store.Template{}, err
	}
	publish := !input.DraftOnly
	input.DraftOnly = true
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(actor), input)
	if err != nil {
		return store.Template{}, err
	}
	draft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(actor), template.ID)
	if err != nil {
		return store.Template{}, err
	}
	definition := cloneDefinition(version.Configuration)
	saved, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(actor), template.ID, store.SaveProjectTemplateDraftInput{DraftRevision: draft.DraftRevision,
		Name: draft.Name, Description: draft.Description, Definition: &definition})
	if err != nil {
		return store.Template{}, err
	}
	if !publish {
		return saved.Template, nil
	}
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(actor), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: saved.DraftRevision})
	return release.Template, err
}
