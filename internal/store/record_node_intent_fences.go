package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// Live checks answer whether the member may act now. These private facts also
// prevent revoked work from acquiring authority after an ABA change.
func (access recordAccess) nodeIntentMemberFence(ctx context.Context) ([sha256.Size]byte, error) {
	return access.readNodeIntentMemberFence(ctx, true)
}

func (access recordAccess) readNodeIntentMemberFence(ctx context.Context, lock bool) ([sha256.Size]byte, error) {
	if lock {
		// Config and lifecycle writes take the space after the project.
		// Space ACL writes take this row before changing members or grants.
		var spaceID string
		err := access.tx.QueryRowContext(ctx, `SELECT s.id FROM spaces s JOIN projects p
            ON (p.tenant_id,p.space_id)=(s.tenant_id,s.id)
            WHERE (p.tenant_id,p.id)=($1,$2) FOR SHARE OF s`, access.actor.TenantID, access.projectID).Scan(&spaceID)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	var facts []byte
	query := `SELECT jsonb_build_array(
            member.node_intent_grant_stamp, account.node_intent_grant_stamp, grant_entry.node_intent_grant_stamp,
            project.lifecycle_revision, space.lifecycle_revision,
            (SELECT direct.node_intent_grant_stamp FROM space_members direct
               WHERE (direct.tenant_id,direct.space_id,direct.member_id)=(space.tenant_id,space.id,member.id)),
            (SELECT revision FROM space_department_grant_revisions departments
               WHERE (departments.tenant_id,departments.space_id)=(space.tenant_id,space.id)),
            COALESCE((SELECT revision FROM tenant_organization_directories WHERE tenant_id=member.tenant_id),0))
        FROM tenant_members member
        JOIN users account ON account.id=member.user_id
        JOIN project_members grant_entry ON (grant_entry.tenant_id,grant_entry.member_id)=(member.tenant_id,member.id)
        JOIN projects project ON (project.tenant_id,project.id)=(grant_entry.tenant_id,grant_entry.project_id)
        JOIN spaces space ON (space.tenant_id,space.id)=(project.tenant_id,project.space_id)
        WHERE (member.tenant_id,grant_entry.project_id,member.id)=($1,$2,$3)
            AND member.kind='human' AND member.disabled_at IS NULL AND member.left_at IS NULL AND account.status='active'
            AND grant_entry.role IN ('admin','editor') AND project.deleted_at IS NULL AND space.deleted_at IS NULL
        `
	if lock {
		query += " FOR SHARE OF member,account"
	}
	err := access.tx.QueryRowContext(ctx, query, access.actor.TenantID, access.projectID, access.actor.MemberID).Scan(&facts)
	if errors.Is(err, sql.ErrNoRows) {
		return [sha256.Size]byte{}, missing("project_not_found", "项目不存在或无法访问")
	}
	return sha256.Sum256(facts), err
}

func (access recordAccess) nodeIntentItemFence(ctx context.Context, admitted *recordNodeActionAdmission) ([sha256.Size]byte, error) {
	var groups []string
	if !access.admin {
		var err error
		groups, err = access.nodeIntentPolicyGroups(ctx, admitted)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	if groups == nil {
		groups = []string{}
	}
	var facts []byte
	err := access.tx.QueryRowContext(ctx, `SELECT jsonb_build_array(r.type_id,r.flow_config_revision,r.flow_key,r.node_lifecycle_stamp,r.node_intent_grant_stamp,
            attempt.position,
            (SELECT jsonb_agg(jsonb_build_array(clock.field_id,clock.generation) ORDER BY clock.field_id COLLATE "C")
               FROM record_field_clocks clock WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(r.tenant_id,r.project_id,r.id)
                 AND clock.field_id IN (SELECT condition->>'fieldId'
                    FROM jsonb_array_elements(kind.visibility_rules) rules(rule)
                    CROSS JOIN LATERAL jsonb_array_elements(rules.rule->'conditions') conditions(condition))),
            (SELECT m.id FROM record_workflow_migrations m WHERE (m.tenant_id,m.project_id,m.record_id)=(r.tenant_id,r.project_id,r.id)
               ORDER BY m.record_revision DESC LIMIT 1),
            (SELECT jsonb_agg(jsonb_build_array(clock.role_id,clock.generation) ORDER BY clock.role_id COLLATE "C")
               FROM record_assignment_clocks clock WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(r.tenant_id,r.project_id,r.id)),
            (SELECT roster.stamp FROM record_node_roster_stamps roster
               WHERE (roster.tenant_id,roster.project_id,roster.record_id,roster.flow_config_revision,roster.flow_key,roster.node_id,roster.member_id)
                 =(r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,$4,$6)),
            CASE WHEN $7::boolean THEN (SELECT revision FROM space_business_line_directories directory
               WHERE (directory.tenant_id,directory.space_id)=(r.tenant_id,r.business_line_space_id)) END,
            CASE WHEN $7::boolean THEN (
                WITH RECURSIVE lineage(id,parent_id,depth) AS (
                    SELECT line.id,line.parent_id,1 FROM space_business_lines line
                    WHERE (line.tenant_id,line.space_id,line.id)=(r.tenant_id,r.business_line_space_id,r.business_line_id)
                    UNION ALL
                    SELECT line.id,line.parent_id,lineage.depth+1 FROM lineage
                    JOIN space_business_lines line
                        ON (line.tenant_id,line.space_id,line.id)=(r.tenant_id,r.business_line_space_id,lineage.parent_id)
                    WHERE lineage.depth < $9)
                SELECT jsonb_agg(jsonb_build_array(lineage.id,grant_revision.revision) ORDER BY lineage.depth)
                FROM lineage LEFT JOIN space_business_line_node_grant_revisions grant_revision
                    ON (grant_revision.tenant_id,grant_revision.space_id,grant_revision.business_line_id)
                       =(r.tenant_id,r.business_line_space_id,lineage.id)) END,
            (SELECT jsonb_agg(jsonb_build_array(chosen.id,g.revision,g.active) ORDER BY chosen.id COLLATE "C")
               FROM unnest($8::text[]) chosen(id)
               LEFT JOIN tenant_permission_groups g ON (g.tenant_id,g.id)=(r.tenant_id,chosen.id)))
        FROM records r
        JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
        JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)
            =(r.tenant_id,r.project_id,r.id,$4,$5)
        WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NULL AND r.archived_at IS NULL
            AND attempt.snapshot->>'state'='active'`,
		access.actor.TenantID, access.projectID, admitted.record.ID, admitted.node.ID, admitted.input.Attempt,
		access.actor.MemberID, admitted.delegationRole != "", groups, maxBusinessLineDepth).Scan(&facts)
	if errors.Is(err, sql.ErrNoRows) {
		return [sha256.Size]byte{}, conflict("node_not_active", "只有进行中的节点可执行此操作")
	}
	return sha256.Sum256(facts), err
}

const (
	nodeSubmissionStandard            = "standard"
	nodeSubmissionDirectAdministrator = "direct_project_administrator"
)

func (access recordAccess) nodeSubmissionProfile(ctx context.Context, typeID string) (string, error) {
	var hasExternalAuthority bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
            SELECT 1 FROM entity_types kind
            CROSS JOIN LATERAL jsonb_array_elements(kind.visibility_rules) rules(rule)
            WHERE (kind.tenant_id,kind.project_id,kind.id)=($1,$2,$3)
                AND (jsonb_array_length(COALESCE(rules.rule->'managersOf','[]'::jsonb))>0
                    OR jsonb_array_length(COALESCE(rules.rule->'relatedParticipants','[]'::jsonb))>0))`,
		access.actor.TenantID, access.projectID, typeID).Scan(&hasExternalAuthority)
	if err != nil {
		return "", err
	}
	if hasExternalAuthority {
		return nodeSubmissionDirectAdministrator, nil
	}
	return nodeSubmissionStandard, nil
}

func (access recordAccess) nodeIntentPolicyGroups(ctx context.Context, admitted *recordNodeActionAdmission) ([]string, error) {
	// Include every group selector referenced by this type's current record
	// policies regardless of which selector matched. The project lock
	// protects the policy identity while the group locks protect its facts.
	groups, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `WITH kind AS MATERIALIZED (
            SELECT read_group_ids,visibility_rules,action_policy FROM entity_types
            WHERE (tenant_id,project_id,id)=($1,$2,$3)
        )
        SELECT unnest(read_group_ids) FROM kind
        UNION
        SELECT grants.id FROM kind
            CROSS JOIN LATERAL jsonb_array_elements(visibility_rules) rules(rule)
            CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(rules.rule->'groupIds','[]'::jsonb)) grants(id)
        UNION
        SELECT grants.id FROM kind
            CROSS JOIN LATERAL jsonb_each(action_policy) rules(name,rule)
            CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(rules.rule->'groupIds','[]'::jsonb)) grants(id)
            WHERE rules.name IN ('transition','batchUpdate')`, access.actor.TenantID, access.projectID, admitted.record.TypeID)
	if err != nil {
		return nil, err
	}
	form := admitted.flow.Forms[admitted.node.FormID]
	if form != nil && len(admitted.input.Values) != 0 {
		policies, err := access.fieldPolicies(ctx, admitted.record.TypeID)
		if err != nil {
			return nil, err
		}
		for _, field := range form.Fields {
			if _, supplied := admitted.input.Values[field.ID]; !supplied {
				continue
			}
			current := policies[field.ID]
			groups = append(groups, current.read.groups...)
			groups = append(groups, current.write.groups...)
			groups = append(groups, field.ReadGroupIDs...)
			groups = append(groups, field.WriteGroupIDs...)
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups), nil
}

// A caller-provided attachment is the only staged-read proof captured during
// admission. The existing worker mutation still claims it in the apply tx.
func (access recordAccess) nodeIntentAttachments(ctx context.Context, admitted *recordNodeActionAdmission,
	reserved map[string]string,
) (sql.NullTime, error) {
	var expiry sql.NullTime
	form := admitted.flow.Forms[admitted.node.FormID]
	if form == nil || len(admitted.input.Values) == 0 {
		return expiry, nil
	}
	for _, field := range form.Fields {
		value := admitted.input.Values[field.ID]
		if field.Kind != attachmentFieldKind || value == nil || recordValueCleared(value) {
			continue
		}
		ids, err := parseAttachmentFieldIDs(value)
		if err != nil {
			return sql.NullTime{}, err
		}
		slot := admitted.record.ID + "\x00" + field.ID
		for _, id := range ids {
			if prior := reserved[id]; prior != "" && prior != slot {
				return sql.NullTime{}, invalidAttachmentReference()
			}
			reserved[id] = slot
		}
		var count int
		var fieldExpiry sql.NullTime
		err = access.tx.QueryRowContext(ctx, `SELECT count(*),min(expires_at) FILTER (WHERE record_id IS NULL)
            FROM project_attachments
            WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($5::text[])
                AND ((record_id,field_id)=($3,$4) OR (`+stagedRecordAttachmentClaimableSQL+`))`,
			access.actor.TenantID, access.projectID, admitted.record.ID, field.ID, ids, access.actor.MemberID, "").Scan(&count, &fieldExpiry)
		if err != nil {
			return sql.NullTime{}, err
		}
		if count != len(ids) {
			return sql.NullTime{}, invalidAttachmentReference()
		}
		if fieldExpiry.Valid && (!expiry.Valid || fieldExpiry.Time.Before(expiry.Time)) {
			expiry = fieldExpiry
		}
	}
	return expiry, nil
}

func encodeNodeIntentItem(input RecordNodeActionInput) ([]byte, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return raw, nil
}
