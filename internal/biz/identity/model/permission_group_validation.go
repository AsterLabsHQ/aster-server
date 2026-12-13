package model

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const maxPermissionGroupRoster = 1000

var permissionGroupRosterID = validate.ConfigIdentifierPattern

func NormalizePermissionGroupInput(name string, members []string) (string, []string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || strings.ContainsRune(name, 0) || utf8.RuneCountInString(name) > 120 {
		return "", nil, errs.Invalid("invalid_permission_group_name", "权限组名称须为 1 至 120 字")
	}
	if !validPermissionGroupIDs(members) {
		return "", nil, errs.Invalid("invalid_permission_group_members", "权限组最多包含 1000 个有效且不重复的成员标识")
	}
	return name, sortedRoster(members), nil
}

// NormalizePermissionGroupDepartments preserves the difference between an omitted
// roster (nil) and a provided empty roster (a non-nil slice).
func NormalizePermissionGroupDepartments(input *[]string) ([]string, error) {
	if input == nil {
		return nil, nil
	}
	if !validPermissionGroupIDs(*input) {
		return nil, errs.Invalid("invalid_permission_group_departments", "权限组最多包含 1000 个有效且不重复的部门标识")
	}
	for _, id := range *input {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return nil, errs.Invalid("invalid_permission_group_departments", "请选择有效的部门标识")
		}
	}
	return sortedRoster(*input), nil
}

func validPermissionGroupIDs(ids []string) bool {
	if len(ids) > maxPermissionGroupRoster {
		return false
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, exists := seen[id]; exists || !permissionGroupRosterID.MatchString(id) {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}

func sortedRoster(input []string) []string {
	roster := append(make([]string, 0, len(input)), input...)
	slices.Sort(roster)
	return roster
}
