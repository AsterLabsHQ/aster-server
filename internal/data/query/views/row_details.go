package views

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
)

// RowDetails are the parts of a listed item that do not depend on the selected
// columns: its own plan, lifecycle state, and its status in the workflow version that it uses.
type RowDetails struct {
	SprintID                                string
	Schedule                                *viewsquery.Schedule
	Termination                             *viewsquery.RecordTermination
	Freeze                                  *viewsquery.RecordFreeze
	StatusName, StatusCategory, StatusColor string
}

// ReadRowDetailsTx reads the details of items that the caller may read, in the
// order of their projects and IDs.
func ReadRowDetailsTx(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs, ids []string) ([]RowDetails, error) {
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(to_char(r.planned_start_date, 'YYYY-MM-DD'), ''),
			COALESCE(to_char(r.planned_due_date, 'YYYY-MM-DD'), ''), r.estimate_minutes,
			r.terminated_at, COALESCE(r.terminated_by_member_id, ''), COALESCE(r.termination_reason_id, ''), COALESCE(r.termination_note, ''),
			r.frozen_at, COALESCE(r.frozen_by_member_id, ''), COALESCE(r.freeze_note, ''),
			COALESCE(status.definition->>'name', ''), COALESCE(status.definition->>'category', ''),
			`+statussql.Color+`
		FROM unnest($2::text[], $3::uuid[]) WITH ORDINALITY AS listed(project_id, id, place)
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, listed.project_id, listed.id)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT definition FROM jsonb_array_elements(flow.snapshot->'statuses') AS definition WHERE definition->>'id' = r.status LIMIT 1
		) status ON true
		ORDER BY listed.place`, tenantID, projectIDs, ids)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (RowDetails, error) {
		var item RowDetails
		var schedule viewsquery.Schedule
		var terminatedAt, frozenAt sql.NullTime
		var terminatedBy, terminationReasonID, terminationNote string
		var frozenBy, freezeNote string
		err := row.Scan(
			&schedule.StartDate, &schedule.DueDate, &schedule.EstimateMinutes,
			&terminatedAt, &terminatedBy, &terminationReasonID, &terminationNote,
			&frozenAt, &frozenBy, &freezeNote,
			&item.StatusName, &item.StatusCategory, &item.StatusColor,
		)
		if schedule != (viewsquery.Schedule{}) {
			item.Schedule = &schedule
		}
		if terminatedAt.Valid {
			item.Termination = &viewsquery.RecordTermination{
				At:       terminatedAt.Time.UTC(),
				MemberID: terminatedBy,
				ReasonID: terminationReasonID,
				Note:     terminationNote,
			}
		}
		if frozenAt.Valid {
			item.Freeze = &viewsquery.RecordFreeze{
				At:       frozenAt.Time.UTC(),
				MemberID: frozenBy,
				Note:     freezeNote,
			}
		}
		return item, err
	})
}

// ReadRowSprintIDsTx reads the caller-visible sprint ID of each listed item in
// one batched query, returning empty strings when an item has no visible sprint.
func ReadRowSprintIDsTx(ctx context.Context, tx *sql.Tx, tenantID, memberID string, projectIDs, ids []string, admins []bool) ([]string, error) {
	result := make([]string, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	distinctProjects := make([]string, 0, len(projectIDs))
	seen := make(map[string]bool, len(projectIDs))
	for _, projectID := range projectIDs {
		if !seen[projectID] {
			seen[projectID] = true
			distinctProjects = append(distinctProjects, projectID)
		}
	}
	configs, err := loadProjectSprintFilterConfigsTx(ctx, tx, tenantID, distinctProjects)
	if err != nil {
		return nil, err
	}
	type projectSprintRelations struct {
		Src []string `json:"src,omitempty"`
		Tgt []string `json:"tgt,omitempty"`
	}
	relMap := make(map[string]projectSprintRelations, len(configs))
	for projectID, cfg := range configs {
		if cfg.hasRelations() {
			relMap[projectID] = projectSprintRelations{Src: cfg.srcRelIDs, Tgt: cfg.tgtRelIDs}
		}
	}
	if len(relMap) == 0 {
		return result, nil
	}
	relJSON, err := json.Marshal(relMap)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(found.sprint_id::text, '')
		FROM unnest($2::text[], $3::uuid[], $4::boolean[]) WITH ORDINALITY AS listed(project_id, id, admin, place)
		LEFT JOIN LATERAL (
			SELECT sprint.id AS sprint_id
			FROM (
				SELECT l.source_id AS sprint_id
				FROM jsonb_array_elements_text(COALESCE(($5::jsonb)->listed.project_id->'src', '[]'::jsonb)) AS rel(id)
				JOIN record_links l
					ON (l.tenant_id, l.project_id, l.target_id) = ($1, listed.project_id, listed.id)
					AND l.relation_id COLLATE "C" = rel.id COLLATE "C"
				UNION ALL
				SELECT l.target_id AS sprint_id
				FROM jsonb_array_elements_text(COALESCE(($5::jsonb)->listed.project_id->'tgt', '[]'::jsonb)) AS rel(id)
				JOIN record_links l
					ON (l.tenant_id, l.project_id, l.source_id) = ($1, listed.project_id, listed.id)
					AND l.relation_id COLLATE "C" = rel.id COLLATE "C"
			) link
			JOIN records sprint
				ON (sprint.tenant_id, sprint.project_id, sprint.id) = ($1, listed.project_id, link.sprint_id)
			WHERE `+authzsql.RowVisible(authzsql.Table("sprint"), authzsql.Param(6), authzsql.Ref("listed.admin"), authzsql.Active)+`
			LIMIT 1
		) found ON true
		ORDER BY listed.place`, tenantID, projectIDs, ids, admins, string(relJSON), memberID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var sprintID string
		return sprintID, row.Scan(&sprintID)
	})
}

func (access readAccess) completeRows(ctx context.Context, rows []viewsquery.TreeRow) error {
	if len(rows) == 0 {
		return nil
	}
	projectIDs, ids, admins := make([]string, len(rows)), make([]string, len(rows)), make([]bool, len(rows))
	for i, row := range rows {
		projectIDs[i], ids[i], admins[i] = access.projectID, row.Record.ID, access.admin
	}
	details, err := ReadRowDetailsTx(ctx, access.tx, access.caller.Subject.TenantID(), projectIDs, ids)
	if err != nil {
		return err
	}
	memberID := ""
	if access.caller.Subject.Kind() == authz.Member {
		memberID = access.caller.Subject.MemberID()
	}
	sprintIDs, err := ReadRowSprintIDsTx(ctx, access.tx, access.caller.Subject.TenantID(), memberID, projectIDs, ids, admins)
	if err != nil {
		return err
	}
	for i, found := range details {
		record := &rows[i].Record
		record.SprintID = sprintIDs[i]
		record.Schedule, record.Termination, record.Freeze = found.Schedule, found.Termination, found.Freeze
		record.StatusName, record.StatusCategory, record.StatusColor = found.StatusName, found.StatusCategory, found.StatusColor
		if found.Termination != nil || found.Freeze != nil {
			record.CanEdit = false
		}
	}
	return nil
}
