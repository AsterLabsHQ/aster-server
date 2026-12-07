package definition

import (
	"context"
	"database/sql"
)

func (s *Service) SimulateTemplateDraft(ctx context.Context, actor Actor, templateID string, input TemplateSimulationInput) (TemplateSimulationResult, error) {
	runtime, err := s.requireConfigRuntime()
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	if err := runtime.ValidateTemplateSimulationInput(input); err != nil {
		return TemplateSimulationResult{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (TemplateSimulationResult, error) {
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, false)
		if err != nil {
			return TemplateSimulationResult{}, err
		}
		_, contents, err := loadProjectTemplatePublicationDraft(ctx, runtime, tx, actor.TenantID(), root, input.DraftRevision)
		if err != nil {
			return TemplateSimulationResult{}, err
		}
		return runtime.SimulateTemplateDraft(ctx, tx, actor.TenantID(), root.SpaceID, contents.bundle(), input)
	})
}
