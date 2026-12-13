package identity

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

// Allow escaped JSON for 10,000 department memberships and 10,000 reporting pairs.
const maxOrganizationDirectoryJSONBody = 32 << 20

func (h *Handler) organizationDirectory(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	directory, err := h.service.OrganizationDirectory(ctx, actor)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, directory)
}

func (h *Handler) replaceOrganizationDirectory(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSONWithValidator[identitybiz.OrganizationDirectoryInput](h, ctx, maxOrganizationDirectoryJSONBody, h.validateOrganizationDirectoryJSON)
	if !ok {
		return nil
	}
	if input.Revision < 0 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_organization_directory", "supply a nonnegative directory revision")
	}
	directory, err := h.service.ReplaceOrganizationDirectory(ctx, actor, requestID, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, directory)
}

func (h *Handler) validateOrganizationDirectoryJSON(raw []byte) error {
	required := 0
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "revision":
			required++
			return nil
		case "departments":
			required++
			var departments []json.RawMessage
			if err := json.Unmarshal(value, &departments); err != nil {
				return err
			}
			for _, department := range departments {
				if err := h.validateOrganizationDepartmentJSON(department); err != nil {
					return err
				}
			}
			return nil
		case "reportingLines":
			var lines []json.RawMessage
			if err := json.Unmarshal(value, &lines); err != nil {
				return err
			}
			for _, line := range lines {
				if err := h.validateOrganizationReportingLineJSON(line); err != nil {
					return err
				}
			}
			return nil
		default:
			return errors.New("unknown organization directory property")
		}
	})
	if err == nil && required != 2 {
		return errors.New("expected revision and departments")
	}
	return err
}

func (h *Handler) validateOrganizationReportingLineJSON(raw []byte) error {
	required := 0
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		switch name {
		case "memberId", "managerId":
			required++
			return nil
		default:
			return errors.New("unknown organization reporting line property")
		}
	})
	if err == nil && required != 2 {
		return errors.New("expected reporting line memberId and managerId")
	}
	return err
}

func (h *Handler) validateOrganizationDepartmentJSON(raw []byte) error {
	required := 0
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		switch name {
		case "key", "name", "active", "memberIds":
			required++
			return nil
		case "parentKey":
			return nil
		default:
			return errors.New("unknown organization department property")
		}
	})
	if err == nil && required != 4 {
		return errors.New("expected department key, name, active and memberIds")
	}
	return err
}
