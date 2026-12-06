package authzsql

// RecordAudienceGroupIDsSQL enumerates groups consulted by a record's audience.
// A related audience can depend on a group bound to another type. The project
// lock fixes the graph during writes, and matching groups are rechecked after
// locking every group that the current project's type policies can consult.
const RecordAudienceGroupIDsSQL = `CASE WHEN EXISTS (
	SELECT 1 FROM jsonb_array_elements(kind.visibility_rules) AS rules(rule)
	WHERE jsonb_array_length(COALESCE(rule->'relatedParticipants', '[]'::jsonb)) > 0
		AND project_record_visibility_rule_matches(r.attributes, rule)
) THEN ARRAY(
	SELECT DISTINCT group_id
	FROM entity_types audience_type
	CROSS JOIN LATERAL unnest(audience_type.read_group_ids || ARRAY(
		SELECT id FROM jsonb_array_elements(audience_type.visibility_rules) AS rules(rule)
		CROSS JOIN LATERAL jsonb_array_elements_text(rule->'groupIds') AS groups(id)
	)) AS group_ids(group_id)
	WHERE (audience_type.tenant_id, audience_type.project_id) = (r.tenant_id, r.project_id)
) ELSE ARRAY(
	SELECT id FROM jsonb_array_elements(kind.visibility_rules) AS rules(rule)
	CROSS JOIN LATERAL jsonb_array_elements_text(rule->'groupIds') AS groups(id)
) END`
