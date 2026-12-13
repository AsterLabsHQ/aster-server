package definition

import (
	"context"
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

func (s *Service) SimulateTemplateDraft(ctx context.Context, actor definitionbiz.Actor, templateID string, input definitionbiz.TemplateSimulationInput) (definitionbiz.TemplateSimulationResult, error) {
	if err := configengine.ValidateTemplateSimulationInput(input); err != nil {
		return definitionbiz.TemplateSimulationResult{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.TemplateSimulationResult, error) {
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, false)
		if err != nil {
			return definitionbiz.TemplateSimulationResult{}, err
		}
		_, contents, err := loadProjectTemplatePublicationDraft(ctx, tx, actor.TenantID(), root, input.DraftRevision)
		if err != nil {
			return definitionbiz.TemplateSimulationResult{}, err
		}
		return simulateTemplateDraft(ctx, tx, actor.TenantID(), root.SpaceID, contents.bundle(), input)
	})
}
