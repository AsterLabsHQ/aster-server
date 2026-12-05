package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authzsql"
)

// A related audience can depend on a group bound to another type. The project
// lock fixes the graph during writes, and matching groups are rechecked after
// locking every group that the current project's type policies can consult.
const recordAudienceGroupIDsSQL = `CASE WHEN EXISTS (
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

func (access recordAccess) lockRecordVisibilityGroups(ctx context.Context, groups []string) error {
	if len(groups) == 0 || access.actor.IsApplication() {
		return nil
	}
	_, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT g.id FROM tenant_permission_groups g WHERE g.tenant_id = $1 AND g.id = ANY($2::text[])
		AND (g.space_id IS NULL OR g.space_id = (
			SELECT p.space_id FROM projects p WHERE (p.tenant_id, p.id) = ($1, $3)
		))
		ORDER BY g.id FOR SHARE OF g`, access.actor.TenantID, groups, access.projectID)
	return err
}

// A command that makes its own result subject to an audience that excludes the
// caller is rolled back, including mutations of workflow roles and node inputs.
func (access recordAccess) requireRecordAudienceAfterWrite(ctx context.Context, recordID string) error {
	if access.admin {
		return nil
	}
	const audienceSnapshot = ` FROM records r JOIN entity_types kind ON
		(kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3) AND kind.visibility_rules <> '[]'::jsonb`
	args := []any{access.actor.TenantID, access.projectID, recordID, access.memberID()}
	if access.actor.IsApplication() {
		return access.checkRecordAudience(ctx, audienceSnapshot, args)
	}
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(`+recordAudienceGroupIDsSQL+`)`+audienceSnapshot, args[:3]...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var groups []string
	if err := json.Unmarshal(raw, &groups); err != nil {
		return err
	}
	if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
		return err
	}
	return access.checkRecordAudience(ctx, audienceSnapshot, args)
}

func (access recordAccess) checkRecordAudience(ctx context.Context, audienceSnapshot string, args []any) error {
	var denied bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+audienceSnapshot+
		` AND NOT `+authzsql.TypeAudience(authzsql.Table("r"), authzsql.Table("kind"), authzsql.Param(4))+`)`, args...).Scan(&denied)
	if err == nil && denied {
		return recordAudienceForbidden()
	}
	return err
}

func (access recordAccess) checkAutomationRecordAudience(ctx context.Context, record Record) error {
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	var recordID any
	if record.ID != "" {
		recordID = record.ID
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT project_record_audience_allows(tenant_id, project_id,
		$4::uuid, NULL, $5::jsonb, visibility_rules, NULL)
		FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID, access.projectID, record.TypeID, recordID, string(attributes)).Scan(&allowed)
	if err == nil && !allowed {
		return recordAudienceForbidden()
	}
	return err
}

func recordAudienceForbidden() error {
	return &Error{Code: "record_visibility_rule_forbidden", Message: "此操作会使工作项超出当前身份的可见范围", Status: 403}
}

func (access recordAccess) describeRecordAudienceDenial(ctx context.Context, recordID string, requiresParticipant bool) (string, error) {
	var participant, allowed bool
	err := access.tx.QueryRowContext(ctx, `SELECT (NOT $5 OR project_record_is_participant(
		r.tenant_id, r.project_id, r.id, r.created_by_member_id, $4)), `+authzsql.TypeAudience(authzsql.Table("r"), authzsql.Table("kind"), authzsql.Param(4))+`
		FROM records r JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`,
		access.actor.TenantID, access.projectID, recordID, access.memberID(), requiresParticipant).Scan(&participant, &allowed)
	if err != nil {
		return "", err
	}
	if !participant {
		return "record_participation_required", nil
	}
	if !allowed {
		return "record_visibility_rule_forbidden", nil
	}
	return "record_not_found", nil
}
