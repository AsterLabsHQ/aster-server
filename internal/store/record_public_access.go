package store

import "fmt"

// The joined type must belong to this record in the same tenant and project.
func publicRecordAudienceSQL(recordAlias, typeAlias string) string {
	return fmt.Sprintf(`project_public_record_allows(
		%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, %[1]s.created_by_member_id,
		%[1]s.attributes, %[2]s.visibility, %[2]s.read_group_ids, %[2]s.visibility_rules)`, recordAlias, typeAlias)
}

func publicRecordVisibilitySQL(recordAlias string, lifecycle recordRowLifecycle) string {
	return fmt.Sprintf(`(%s AND EXISTS (
		SELECT 1 FROM entity_types public_kind
		WHERE (public_kind.tenant_id, public_kind.project_id, public_kind.id) =
			(%s.tenant_id, %s.project_id, %s.type_id)
		AND %s))`, recordLifecycleSQL(recordAlias, lifecycle),
		recordAlias, recordAlias, recordAlias, publicRecordAudienceSQL(recordAlias, "public_kind"))
}
