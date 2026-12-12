package configengine

import (
	"slices"
	"strings"
)

const (
	MediaFieldID   = "sys_media_versions"
	MediaFieldName = "媒体版本"
	MediaFieldKind = "media_versions"
)

// The system column is generated only while materializing the published
// catalog. Ordinary form, automation and default bindings cannot address it.
func mediaField(kind ProjectWorkItemType) Field {
	field := Field{ID: MediaFieldID, Key: MediaFieldID, Name: MediaFieldName, Kind: MediaFieldKind}
	if p := kind.MediaFieldPolicy; p != nil {
		field.ReadRoleIDs = slices.Clone(p.ReadRoleIDs)
		field.WriteRoleIDs = slices.Clone(p.WriteRoleIDs)
		field.ReadGroupIDs = slices.Clone(p.ReadGroupIDs)
		field.WriteGroupIDs = slices.Clone(p.WriteGroupIDs)
	}
	return field
}

func reservedMediaField() error {
	return invalid("reserved_media_field", "媒体版本字段由类型能力生成，不能手工配置或绑定同名字段")
}

func normalizeMediaPolicy(kind *ProjectWorkItemType, fields map[string]ProjectField) error {
	for _, binding := range kind.FieldBindings {
		if binding.FieldID == MediaFieldID || (kind.VersionedMedia && strings.TrimSpace(fields[binding.FieldID].Name) == MediaFieldName) {
			return reservedMediaField()
		}
	}
	if kind.MediaFieldPolicy == nil {
		return nil
	}
	if !kind.VersionedMedia {
		return invalid("invalid_media_policy", "未开启版本化媒体的类型不能配置版本权限")
	}
	p := *kind.MediaFieldPolicy
	var err error
	p.ReadRoleIDs, p.WriteRoleIDs, err = NormalizeFieldAccessRoles(p.ReadRoleIDs, p.WriteRoleIDs)
	if err != nil {
		return err
	}
	p.ReadGroupIDs, p.WriteGroupIDs, err = NormalizeFieldAccessGroups(p.ReadGroupIDs, p.WriteGroupIDs)
	if err != nil {
		return err
	}
	kind.MediaFieldPolicy = &p
	return nil
}
