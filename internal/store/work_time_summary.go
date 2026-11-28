package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

func (s *Store) WorkTimeSummary(ctx context.Context, actor Principal, projectID, recordID string,
	input WorkTimeSummaryInput,
) (WorkTimeSummary, error) {
	if actor.IsApplication() {
		return WorkTimeSummary{}, applicationOperationForbidden()
	}
	if err := normalizeWorkTimeSummary(input); err != nil {
		return WorkTimeSummary{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return WorkTimeSummary{}, err
	}
	defer tx.Rollback()
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return WorkTimeSummary{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return WorkTimeSummary{}, err
	}
	record, err := findRecordIncludingArchived(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return WorkTimeSummary{}, err
	}
	if err := access.requireTeamWorkTime(ctx, record); err != nil {
		return WorkTimeSummary{}, err
	}
	result := WorkTimeSummary{ProjectID: projectID, RecordID: recordID, NodeID: input.NodeID, Groups: []WorkTimeSummaryGroup{}}
	query := &recordQueryStatement{args: []any{actor.TenantID, projectID, recordID, input.NodeID, input.StartDate, input.EndDate}}
	predicate := `(r.tenant_id,r.project_id,r.id,e.node_id)=($1,$2,$3,$4) AND e.voided_at IS NULL
		AND e.work_date >= COALESCE(NULLIF($5,'')::date,'-infinity'::date)
		AND e.work_date <= COALESCE(NULLIF($6,'')::date,'infinity'::date)`
	if input.NodeID != "" {
		if _, err := loadRecordManualNodeAccess(ctx, access, recordID, input.NodeID, true); err != nil {
			return WorkTimeSummary{}, workTimeEntryNodeError(err)
		}
		err := tx.QueryRowContext(ctx, `SELECT r.flow_key,r.flow_config_revision,`+recordWorkflowEpochForRecordSQL+`
			FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, actor.TenantID, projectID, recordID).
			Scan(&result.WorkflowID, &result.WorkflowConfigRevision, &result.WorkflowEpoch)
		if err != nil {
			return WorkTimeSummary{}, err
		}
		predicate += ` AND (e.workflow_config_revision,e.workflow_type_id,e.workflow_id,e.workflow_epoch)=(` +
			strings.Join([]string{query.bind(result.WorkflowConfigRevision), query.bind(record.TypeID),
				query.bind(result.WorkflowID), query.bind(result.WorkflowEpoch)}, ",") + `)`
	}
	if err := summarizeWorkTimeEntries(ctx, tx, input.GroupBy, predicate, query, &result); err != nil {
		return WorkTimeSummary{}, err
	}
	return result, tx.Commit()
}

// The caller must have applied the current work-item visibility check. A type
// must opt into this read, including when the caller is a project administrator.
func (access recordAccess) requireTeamWorkTime(ctx context.Context, record Record) error {
	action, err := access.loadCurrentRecordActionAccess(ctx, record.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return workTimeSummaryForbidden()
	}
	if err != nil {
		return err
	}
	allowed, err := action.allowsExplicitMemberRead(ctx, access, record, action.policy.TeamWorkTime)
	if err != nil {
		return err
	}
	if !allowed {
		return workTimeSummaryForbidden()
	}
	return nil
}

func workTimeSummaryForbidden() error {
	return &Error{Code: "work_time_summary_forbidden", Message: "当前成员没有查看团队工时的权限", Status: 403}
}

type workTimeSummaryRow struct {
	total bool
	WorkTimeSummaryGroup
}

func summarizeWorkTimeEntries(ctx context.Context, tx *sql.Tx, groupBy, predicate string,
	query *recordQueryStatement, result *WorkTimeSummary,
) error {
	member, date, total := `''::text`, `''::text`, `true`
	var dimensions []string
	if groupBy == workTimeSummaryGroupDate || groupBy == workTimeSummaryGroupMemberDate {
		dimensions = append(dimensions, "e.work_date")
		date = `COALESCE(to_char(e.work_date,'YYYY-MM-DD'),'')`
	}
	if groupBy == workTimeSummaryGroupMember || groupBy == workTimeSummaryGroupMemberDate {
		dimensions = append(dimensions, "e.member_id")
		member = `COALESCE(e.member_id,'') COLLATE "C"`
	}
	var grouping string
	if len(dimensions) > 0 {
		total = "GROUPING(" + dimensions[0] + ")<>0"
		// One total and one look-ahead group make overflow detectable without
		// returning a partial breakdown or reading raw entries into Go.
		grouping = " GROUP BY GROUPING SETS ((),(" + strings.Join(dimensions, ",") + "))" +
			" ORDER BY is_total DESC,bucket_date,bucket_member LIMIT " + query.bind(maxWorkTimeSummaryGroups+2)
	}
	statement := `SELECT ` + total + ` AS is_total,` + member + ` AS bucket_member,` + date + ` AS bucket_date,
		COALESCE(sum(e.minutes),0),count(*) FROM records r JOIN work_time_entries e ON ` + workTimeEntryRecordMatch +
		` WHERE ` + predicate + grouping
	rows, err := queryRows(ctx, tx, func(row scanner) (workTimeSummaryRow, error) {
		var item workTimeSummaryRow
		err := row.Scan(&item.total, &item.MemberID, &item.WorkDate, &item.TotalMinutes, &item.EntryCount)
		return item, err
	}, statement, query.args...)
	if err != nil {
		return err
	}
	for _, item := range rows {
		if item.total {
			result.TotalMinutes, result.EntryCount = item.TotalMinutes, item.EntryCount
		} else {
			result.Groups = append(result.Groups, item.WorkTimeSummaryGroup)
		}
	}
	if len(result.Groups) > maxWorkTimeSummaryGroups {
		return invalid("work_time_summary_group_limit", "团队工时分组超过 500 项，请缩小日期范围")
	}
	return nil
}
