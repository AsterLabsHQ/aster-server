package notification

import (
	"context"
	"crypto/rand"
	"database/sql"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

func newMemberNotificationAddresses(count int, nodeLinked bool) ([]string, [][]byte, error) {
	ids := make([]string, count)
	seeds := make([][]byte, count)
	for i := range ids {
		id, err := platformid.NewString()
		if err != nil {
			return nil, nil, err
		}
		ids[i] = id
		if nodeLinked {
			seeds[i] = make([]byte, 32)
			if _, err := rand.Read(seeds[i]); err != nil {
				return nil, nil, err
			}
		}
	}
	return ids, seeds, nil
}

// LockMemberNotificationRecipientsTx takes the same transaction locks for each project/recipient pair,
// before taking any notification-header locks. The two-integer advisory key
// space uses prefix 0x4e for notifications, with the remaining 56 bits derived
// from the scope. Sort and deduplicate the actual keys, including hash collisions.
func LockMemberNotificationRecipientsTx(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs, memberIDs []string) error {
	if len(projectIDs) == 0 || len(memberIDs) == 0 {
		return nil
	}
	// Keep acquisition in a separate statement so READ COMMITTED sees a fresh
	// snapshot when the caller evaluates the next statement after waiting.
	_, err := tx.ExecContext(ctx, `WITH hashes AS (
		SELECT hashtextextended(jsonb_build_array('member_notifications'::regclass::oid, $1::text, project.id, recipient.id)::text, 0) AS hash
		FROM unnest($2::text[]) project(id) CROSS JOIN unnest($3::text[]) recipient(id)
	), keys AS (
		SELECT DISTINCT ((hash >> 32)::integer & x'00ffffff'::integer) | x'4e000000'::integer AS high,
			hash::bit(32)::integer AS low
		FROM hashes
	)
	SELECT pg_advisory_xact_lock(high, low) FROM keys ORDER BY high, low`, tenantID, projectIDs, memberIDs)
	return err
}

// Each producer supplies one candidate per recipient and excludes duplicate
// source receipts. The project/recipient transaction locks protect both merge
// matches and first heads, even when there is no header row to lock.
const memberNotificationMergeCTEs = `
merge_candidates AS MATERIALIZED (
	SELECT candidate.*, previous.id AS merge_into
	FROM candidates candidate
	LEFT JOIN LATERAL (
		SELECT prior.id
		FROM member_notifications prior
		LEFT JOIN member_automation_notifications automatic
			ON (automatic.tenant_id,automatic.notification_id,automatic.run_id)=
				(prior.tenant_id,prior.id,prior.latest_source_id) AND prior.kind='automation_work_item'
		LEFT JOIN automation_runs run ON (run.tenant_id,run.project_id,run.id)=
			(automatic.tenant_id,automatic.project_id,automatic.run_id)
		LEFT JOIN member_follower_notifications followed
			ON (followed.tenant_id,followed.notification_id,followed.event_id)=
				(prior.tenant_id,prior.id,prior.latest_source_id) AND prior.kind='followed_work_item'
		LEFT JOIN member_personal_notifications personal
			ON (personal.tenant_id,personal.notification_id,personal.source_id)=
				(prior.tenant_id,prior.id,prior.latest_source_id)
				AND prior.kind IN ('work_item_assigned','work_item_node_assigned','work_item_due')
		WHERE (prior.tenant_id,prior.recipient_member_id,prior.kind)=
			(candidate.tenant_id,candidate.member_id,candidate.kind)
			AND prior.read_at IS NULL AND prior.latest_at BETWEEN
				candidate.source_at - interval '10 minutes' AND candidate.source_at + interval '10 minutes'
			AND (COALESCE(run.project_id,followed.project_id,personal.project_id),
				COALESCE(run.source_record_id,followed.record_id,personal.record_id))=
				(candidate.project_id,candidate.record_id)
			AND (run.rule_id,COALESCE(automatic.source_flow_key,followed.source_flow_key,personal.source_flow_key),
				COALESCE(automatic.source_node_id,followed.source_node_id,personal.source_node_id)) IS NOT DISTINCT FROM
				(candidate.rule_id,candidate.source_flow_key,candidate.source_node_id)
		ORDER BY prior.latest_at DESC,prior.id DESC LIMIT 1
	) previous ON true
), merged_headers AS (
	UPDATE member_notifications prior
	SET latest_at=GREATEST(prior.latest_at,candidate.source_at),
		latest_source_id=CASE WHEN candidate.source_at>=prior.latest_at THEN candidate.source_id ELSE prior.latest_source_id END,
		merge_count=prior.merge_count+1
	FROM merge_candidates candidate
	WHERE (prior.tenant_id,prior.id)=(candidate.tenant_id,candidate.merge_into) AND prior.read_at IS NULL
	RETURNING prior.tenant_id,prior.id,prior.recipient_member_id,prior.kind
), new_headers AS (
	INSERT INTO member_notifications (tenant_id,id,recipient_member_id,kind,created_at,latest_at,latest_source_id,action_seed)
	SELECT candidate.tenant_id,candidate.notification_id,candidate.member_id,candidate.kind,
		candidate.source_at,candidate.source_at,candidate.source_id,candidate.action_seed
	FROM merge_candidates candidate
	WHERE NOT EXISTS (SELECT 1 FROM merged_headers prior
		WHERE (prior.tenant_id,prior.id)=(candidate.tenant_id,candidate.merge_into))
	RETURNING tenant_id,id,recipient_member_id,kind
), delivered_headers AS (
	SELECT tenant_id,id,recipient_member_id,kind FROM merged_headers
	UNION ALL
	SELECT tenant_id,id,recipient_member_id,kind FROM new_headers
)`
