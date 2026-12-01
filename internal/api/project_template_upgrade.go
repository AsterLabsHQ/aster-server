package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const maxTemplateUpgradeChangeIDLength = 1024

func (s service) templateUpgradeProjects(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.TemplateUpgradeProjects(ctx, actor, ctx.Vars().Get("templateId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.ProjectTemplateUpgradeProject{}
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []store.ProjectTemplateUpgradeProject `json:"items"`
	}{Items: items})
}

func (s service) previewTemplateUpgrade(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readTemplateUpgrade(ctx, false)
	if !ok {
		return nil
	}
	result, err := s.storage.PreviewTemplateUpgrade(ctx, actor, ctx.Vars().Get("templateId"), input.ProjectTemplateUpgradeInput)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) applyTemplateUpgrade(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readTemplateUpgrade(ctx, true)
	if !ok {
		return nil
	}
	result, err := s.storage.ApplyTemplateUpgrade(ctx, actor, ctx.Vars().Get("templateId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func readTemplateUpgrade(ctx kratoshttp.Context, apply bool) (store.ApplyProjectTemplateUpgradeInput, bool) {
	input, ok := readJSONWithValidator[store.ApplyProjectTemplateUpgradeInput](ctx, maxConfigJSONBody, func(raw []byte) error {
		return validateTemplateUpgradeJSON(raw, apply)
	})
	if !ok {
		return input, false
	}
	if input.TemplateRevision < 0 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a published template revision or use the latest release")
		return input, false
	}
	if len(input.Projects) == 0 || len(input.Projects) > store.MaxProjectTemplateUpgradeProjects {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_template_upgrade_projects", "select between 1 and 100 projects")
		return input, false
	}
	seen := make(map[string]bool, len(input.Projects))
	for _, project := range input.Projects {
		if !validIdentifier(project.ProjectID) {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid project identifiers")
			return input, false
		}
		if seen[project.ProjectID] {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_template_upgrade_projects", "select each project only once")
			return input, false
		}
		seen[project.ProjectID] = true
		if len(project.Resolutions) > store.MaxProjectTemplateComponents {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_template_upgrade_resolutions",
				fmt.Sprintf("supply at most %d conflict resolutions per project", store.MaxProjectTemplateComponents))
			return input, false
		}
	}
	if apply && !validRecordPlanPreviewHash(input.PreviewHash) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_template_upgrade_preview", "supply a valid preview hash")
		return input, false
	}
	return input, true
}

func validateTemplateUpgradeJSON(raw []byte, apply bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "templateRevision":
			return nil
		case "projects":
			var projects []json.RawMessage
			if err := json.Unmarshal(value, &projects); err != nil {
				return err
			}
			for _, project := range projects {
				if err := validateTemplateUpgradeSelectionJSON(project); err != nil {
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

func validateTemplateUpgradeSelectionJSON(raw []byte) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projectId":
			return nil
		case "resolutions":
			return validateObjectMembers(value, false, func(id string, choice json.RawMessage) error {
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
