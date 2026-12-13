package definition

import (
	"context"
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (s *Service) RestoreProjectDefinitionDraft(ctx context.Context, actor definitionbiz.Actor, projectID string, sourceRevision int64,
	input definitionbiz.RestoreProjectDefinitionDraftInput,
) (definitionbiz.ProjectDefinitionDraft, error) {
	if sourceRevision < 1 || input.Revision < 0 || input.BaseProjectRevision < 1 {
		return definitionbiz.ProjectDefinitionDraft{}, invalid("invalid_revision", "请提供有效的来源版本、项目配置及草稿修订号")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectDefinitionDraft, error) {
		current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true)
		if err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		if _, err := scope.projectDefinitionDraftOriginForWrite(ctx, current, input.Revision, input.BaseProjectRevision); err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		source, err := loadProjectDefinitionRelease(ctx, tx, actor.TenantID(), projectID, sourceRevision, 0)
		if err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		draft := definitionbiz.ProjectDefinitionDraft{
			ProjectID:            projectID,
			Revision:             input.Revision + 1,
			BaseProjectRevision:  current,
			RestoredFromRevision: source.Revision,
			Configuration:        source.Configuration,
		}
		// An explicit restore starts a different publication and discards the
		// template content staged for the replaced draft.
		if err := scope.deleteProjectTemplateUpgradeDraft(ctx, input.Revision); err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		if err := scope.persistProjectDefinitionDraft(ctx, &draft); err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		if err := s.appendProjectEvent(ctx, tx, actor, projectID, projectDefinitionDraftRestoredEvent,
			eventResource{Type: "project_definition_draft", ID: projectID, Revision: draft.Revision}, map[string]int64{
				"sourceDefinitionRevision": source.Revision,
				"draftRevision":            draft.Revision,
				"baseProjectRevision":      current,
			}); err != nil {
			return definitionbiz.ProjectDefinitionDraft{}, err
		}
		return draft, nil
	})
}
