package definition

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

const maxTemplateUpgradeChangeIDLength = 1024

func (h *Handler) TemplateUpgradeProjects(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.TemplateUpgradeProjects(ctx, actor, ctx.Vars().Get("templateId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) PreviewTemplateUpgrade(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.readTemplateUpgrade(ctx, false)
	if !ok {
		return nil
	}
	result, err := h.service.PreviewTemplateUpgrade(ctx, actor, ctx.Vars().Get("templateId"), input.ProjectTemplateUpgradeInput)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) ApplyTemplateUpgrade(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.readTemplateUpgrade(ctx, true)
	if !ok {
		return nil
	}
	result, err := h.service.ApplyTemplateUpgrade(ctx, actor, ctx.Vars().Get("templateId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) readTemplateUpgrade(ctx kratoshttp.Context, apply bool) (definitionbiz.ApplyProjectTemplateUpgradeInput, bool) {
	input, ok := readJSONWithValidator[definitionbiz.ApplyProjectTemplateUpgradeInput](h, ctx, h.hooks.ConfigJSONBodyLimit, func(raw []byte) error {
		return h.validateTemplateUpgradeJSON(raw, apply)
	})
	if !ok {
		return input, false
	}
	if input.TemplateRevision < 0 {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a published template revision or use the latest release")
		return input, false
	}
	if len(input.Projects) == 0 || len(input.Projects) > definitionbiz.MaxProjectTemplateUpgradeProjects {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_template_upgrade_projects", "select between 1 and 100 projects")
		return input, false
	}
	seen := make(map[string]bool, len(input.Projects))
	for _, project := range input.Projects {
		if !h.hooks.ValidIdentifier(project.ProjectID) {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid project identifiers")
			return input, false
		}
		if seen[project.ProjectID] {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_template_upgrade_projects", "select each project only once")
			return input, false
		}
		seen[project.ProjectID] = true
		if len(project.Resolutions) > definitionbiz.MaxProjectTemplateComponents {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_template_upgrade_resolutions",
				fmt.Sprintf("supply at most %d conflict resolutions per project", definitionbiz.MaxProjectTemplateComponents))
			return input, false
		}
	}
	if apply && !h.hooks.ValidRecordPlanPreviewHash(input.PreviewHash) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_template_upgrade_preview", "supply a valid preview hash")
		return input, false
	}
	return input, true
}

func (h *Handler) validateTemplateUpgradeJSON(raw []byte, apply bool) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "templateRevision":
			return nil
		case "projects":
			var projects []json.RawMessage
			if err := json.Unmarshal(value, &projects); err != nil {
				return err
			}
			for _, project := range projects {
				if err := h.validateTemplateUpgradeSelectionJSON(project); err != nil {
					return err
				}
			}
			return nil
		case "previewHash", "publishConflictFree":
			if apply {
				return nil
			}
		}
		return errors.New("unknown template upgrade property")
	})
}

func (h *Handler) validateTemplateUpgradeSelectionJSON(raw []byte) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projectId":
			return nil
		case "resolutions":
			return h.hooks.ValidateObjectMembers(value, false, func(id string, choice json.RawMessage) error {
				if id == "" || len(id) > maxTemplateUpgradeChangeIDLength || strings.ContainsFunc(id, unicode.IsControl) {
					return errors.New("invalid template upgrade change identifier")
				}
				var resolution string
				if json.Unmarshal(choice, &resolution) != nil || (resolution != "project" && resolution != "template") {
					return errors.New("invalid template upgrade resolution")
				}
				return nil
			})
		default:
			return errors.New("unknown template upgrade project property")
		}
	})
}
