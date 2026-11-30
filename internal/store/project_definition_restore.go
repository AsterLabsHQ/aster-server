package store

import "context"

type RestoreProjectDefinitionDraftInput struct {
	Revision            int64 `json:"revision"`
	BaseProjectRevision int64 `json:"baseProjectRevision"`
}

const projectDefinitionDraftRestoredEvent = "project.definition_draft_restored"

func (s *Store) RestoreProjectDefinitionDraft(ctx context.Context, actor Principal, projectID string, sourceRevision int64,
	input RestoreProjectDefinitionDraftInput) (ProjectDefinitionDraft, error) {
	if sourceRevision < 1 || input.Revision < 0 || input.BaseProjectRevision < 1 {
		return ProjectDefinitionDraft{}, invalid("invalid_revision", "请提供有效的来源版本、项目配置及草稿修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	defer tx.Rollback()
	current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	if _, err := scope.projectDefinitionDraftOriginForWrite(ctx, current, input.Revision, input.BaseProjectRevision); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	source, err := loadProjectDefinitionRelease(ctx, tx, actor.TenantID, projectID, sourceRevision, 0)
	if err != nil {
		return ProjectDefinitionDraft{}, err
	}
	draft := ProjectDefinitionDraft{ProjectID: projectID, Revision: input.Revision + 1, BaseProjectRevision: current,
		RestoredFromRevision: source.Revision, Configuration: source.Configuration}
	// An explicit restore starts a different publication and discards the
	// template content staged for the replaced draft.
	if err := scope.deleteProjectTemplateUpgradeDraft(ctx, input.Revision); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	if err := scope.persistProjectDefinitionDraft(ctx, &draft); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	if err := appendEvent(ctx, tx, actor, projectID, projectDefinitionDraftRestoredEvent,
		eventResource{Type: "project_definition_draft", ID: projectID, Revision: draft.Revision}, map[string]int64{
			"sourceDefinitionRevision": source.Revision, "draftRevision": draft.Revision, "baseProjectRevision": current,
		}); err != nil {
		return ProjectDefinitionDraft{}, err
	}
	return draft, tx.Commit()
}
