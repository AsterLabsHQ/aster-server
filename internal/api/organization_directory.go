package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

// Allow escaped JSON for 10,000 department memberships and 10,000 reporting pairs.
const maxOrganizationDirectoryJSONBody = 32 << 20

func (s service) organizationDirectory(ctx kratoshttp.Context, actor store.Principal) error {
	directory, err := s.storage.OrganizationDirectory(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, directory)
}

func (s service) replaceOrganizationDirectory(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.OrganizationDirectoryInput](ctx, maxOrganizationDirectoryJSONBody, validateOrganizationDirectoryJSON)
	if !ok {
		return nil
	}
	if input.Revision < 0 {
		return writeError(ctx, http.StatusBadRequest, "invalid_organization_directory", "supply a nonnegative directory revision")
	}
	directory, err := s.storage.ReplaceOrganizationDirectory(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, directory)
}

func validateOrganizationDirectoryJSON(raw []byte) error {
	required := 0
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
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
				if err := validateOrganizationDepartmentJSON(department); err != nil {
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
				if err := validateOrganizationReportingLineJSON(line); err != nil {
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

func validateOrganizationReportingLineJSON(raw []byte) error {
	required := 0
	err := validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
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

func validateOrganizationDepartmentJSON(raw []byte) error {
	required := 0
	err := validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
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

func (s service) searchSpacePermissionGroupDepartments(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	names := query["name"]
	if err != nil || len(query) != 1 || len(names) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_organization_department_name", "supply exactly one department name")
	}
	name := strings.TrimSpace(names[0])
	if name == "" || strings.ContainsRune(name, 0) || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 120 {
		return writeError(ctx, http.StatusBadRequest, "invalid_organization_department_name", "department names must contain 1 to 120 characters")
	}
	items, err := s.storage.SearchSpacePermissionGroupDepartments(ctx, actor, ctx.Vars().Get("spaceId"), name)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}
