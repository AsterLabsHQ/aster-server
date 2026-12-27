package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	workTimeDailyLimitLockNamespace = 20261128
	maxWorkTimeSummaryGroups        = 500
	workTimeSummaryGroupMember      = "member"
	workTimeSummaryGroupDate        = "work_date"
	workTimeSummaryGroupMemberDate  = "member_date"
	workTimeRecurringDigits         = 12
	maxWorkTimeScalarBytes          = 4096

	workTimeEntryColumns = `e.id::text,e.project_id,e.member_id,e.node_id,e.workflow_id,
		COALESCE(e.workflow_config_revision,0),e.workflow_epoch,COALESCE(e.node_attempt,0),to_char(e.work_date,'YYYY-MM-DD'),
		e.minutes,e.description,e.revision,e.created_at,e.updated_at,e.voided_at`
	workTimeEntryRecordMatch = `(e.tenant_id,e.project_id,e.record_id)=(r.tenant_id,r.project_id,r.id)`

	recordWorkflowEpochForRecordSQL = `COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration
		WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
		ORDER BY migration.record_revision DESC LIMIT 1),0)`

	activeRecordNodeWorkTimeAttemptSQL = `(SELECT current_attempt.attempt FROM record_node_attempts current_attempt
		WHERE (current_attempt.tenant_id,current_attempt.project_id,current_attempt.record_id)=(r.tenant_id,r.project_id,r.id)
		AND current_attempt.snapshot->>'state'='active' AND current_attempt.current_node_id=`

	myWorkTimeVisibleEntriesPrefix = ` FROM work_time_entries e
		JOIN records r ON ` + workTimeEntryRecordMatch + `
		JOIN active_projects p ON (p.tenant_id,p.id)=(e.tenant_id,e.project_id)
		JOIN project_members m ON (m.tenant_id,m.project_id,m.member_id)=(e.tenant_id,e.project_id,e.member_id)
		WHERE (e.tenant_id,e.member_id)=($1,$2) AND e.voided_at IS NULL
		AND e.work_date BETWEEN $3::text::date AND $4::text::date AND `

	workTimeSummaryWhereSQL = ` FROM records r JOIN work_time_entries e ON ` + workTimeEntryRecordMatch + `
		WHERE (r.tenant_id,r.project_id,r.id,e.node_id)=($1,$2,$3,$4) AND e.voided_at IS NULL
		AND e.work_date >= COALESCE(NULLIF($5,'')::date,'-infinity'::date)
		AND e.work_date <= COALESCE(NULLIF($6,'')::date,'infinity'::date)
		AND ($4='' OR (e.workflow_config_revision,e.workflow_type_id,e.workflow_id,e.workflow_epoch)=($7,$8,$9,$10))`
)

// MyWorkTime returns the caller member's work-time saturation overview and paginated entries.
func (s *Service) MyWorkTime(ctx context.Context, subject authz.Subject, input planningbiz.WorkTimeEntryListInput) (planningbiz.MyWorkTimeOverview, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.MyWorkTimeOverview{}, err
	}
	start, _, days, err := workCalendarPreviewRange(input.StartDate, input.EndDate)
	if err != nil {
		return planningbiz.MyWorkTimeOverview{}, errs.Invalid("invalid_my_work_time_range", "个人工时总览须提供有效的起止日期，最多包含 366 天")
	}
	if err := normalizeWorkTimeEntryList(&input); err != nil {
		return planningbiz.MyWorkTimeOverview{}, err
	}
	encoded, err := json.Marshal([]string{"my_work_time", subject.TenantID(), subject.MemberID(), input.StartDate, input.EndDate})
	if err != nil {
		return planningbiz.MyWorkTimeOverview{}, err
	}
	scope := workTimeScopeChecksum(encoded)
	position, err := decodeWorkTimeEntryCursor(input.Cursor, scope)
	if err != nil {
		return planningbiz.MyWorkTimeOverview{}, err
	}
	var result planningbiz.MyWorkTimeOverview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, subject); err != nil {
			return err
		}
		calendar, err := loadTenantWorkCalendarTx(ctx, tx, subject.TenantID())
		if err != nil {
			return err
		}
		result = planningbiz.MyWorkTimeOverview{
			StartDate:                 input.StartDate,
			EndDate:                   input.EndDate,
			CalendarRevision:          calendar.Revision,
			StandardDailyMinutes:      calendar.StandardDailyMinutes,
			DailyWorkTimeLimitMinutes: calendar.DailyWorkTimeLimitMinutes,
		}
		personal, err := loadMemberWorkTimeTx(ctx, tx, subject.TenantID(), subject.MemberID(), false)
		if err != nil {
			return err
		}
		args := []any{subject.TenantID(), subject.MemberID(), input.StartDate, input.EndDate}
		if err := loadMyWorkTimeTotalsTx(ctx, tx, args, calendar, personal, start, days, &result); err != nil {
			return err
		}
		visibleFrom := myWorkTimeVisibleEntriesPrefix +
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("m.member_id"), authzsql.Ref("m.role='admin'"), authzsql.NotDeleted)
		pageSQL := `SELECT ` + workTimeEntryColumns + `,r.id,p.space_id,p.name,r.title,` + workitemtx.RecordDisplayCodeSQL +
			visibleFrom + ` AND (NULLIF($5,'') IS NULL OR (e.work_date,e.id)<(NULLIF($5,'')::date,NULLIF($6,'')::uuid))
			ORDER BY e.work_date DESC,e.id DESC LIMIT $7`
		rows, err := tx.QueryContext(ctx, pageSQL, append(args, position.Date, position.ID, input.Limit+1)...)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, scanMyWorkTimeEntry)
		if err != nil {
			return err
		}
		result.Items = sliceOrEmpty(items)
		if len(items) > input.Limit {
			result.Items = items[:input.Limit]
			result.NextCursor, err = encodeWorkTimeEntryCursor(scope, result.Items[input.Limit-1].WorkTimeEntry)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return planningbiz.MyWorkTimeOverview{}, err
	}
	return result, nil
}

func loadMyWorkTimeTotalsTx(ctx context.Context, tx *sql.Tx, args []any, calendar planningbiz.TenantWorkCalendar, personal planningbiz.MemberWorkTime,
	start time.Time, days int, result *planningbiz.MyWorkTimeOverview,
) error {
	visibleFrom := myWorkTimeVisibleEntriesPrefix +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("m.member_id"), authzsql.Ref("m.role='admin'"), authzsql.NotDeleted)
	totalsSQL := `SELECT COALESCE(to_char(e.work_date,'YYYY-MM-DD'),''),COALESCE(sum(e.minutes),0),count(*)` +
		visibleFrom + ` GROUP BY GROUPING SETS ((),(e.work_date))`
	rawRows, err := tx.QueryContext(ctx, totalsSQL, args...)
	if err != nil {
		return err
	}
	rows, err := platformdb.ScanRows(rawRows, func(row platformdb.RowScanner) (planningbiz.MyWorkTimeDay, error) {
		var day planningbiz.MyWorkTimeDay
		err := row.Scan(&day.WorkDate, &day.ActualMinutes, &day.EntryCount)
		return day, err
	})
	if err != nil {
		return err
	}
	byDate := make(map[string]planningbiz.MyWorkTimeDay, len(rows))
	for _, row := range rows {
		if row.WorkDate == "" {
			result.TotalActualMinutes, result.EntryCount = row.ActualMinutes, row.EntryCount
		} else {
			byDate[row.WorkDate] = row
		}
	}
	evaluate := newWorkCalendarEvaluator(calendar)
	result.Days = make([]planningbiz.MyWorkTimeDay, 0, days)
	for offset := 0; offset < days; offset++ {
		date := start.AddDate(0, 0, offset)
		workDate := date.Format(time.DateOnly)
		day := byDate[workDate]
		day.WorkDate, day.Working = workDate, evaluate.isWorking(date)
		if day.Working {
			day.StandardMinutes = int64(calendar.StandardDailyMinutes)
		}
		day.SaturationPercent, err = workTimeSaturationPercent(day.ActualMinutes, day.StandardMinutes)
		if err != nil {
			return err
		}
		day.AvailableMinutes = int64(planningbiz.MemberAvailableMinutes(workDate, day.Working, calendar.StandardDailyMinutes, &personal))
		day.AvailableSaturationPercent, err = workTimeSaturationPercent(day.ActualMinutes, day.AvailableMinutes)
		if err != nil {
			return err
		}
		result.TotalStandardMinutes += day.StandardMinutes
		result.TotalAvailableMinutes += day.AvailableMinutes
		result.Days = append(result.Days, day)
	}
	result.SaturationPercent, err = workTimeSaturationPercent(result.TotalActualMinutes, result.TotalStandardMinutes)
	if err != nil {
		return err
	}
	result.AvailableSaturationPercent, err = workTimeSaturationPercent(result.TotalActualMinutes, result.TotalAvailableMinutes)
	return err
}

func workTimeSaturationPercent(actual, standard int64) (*string, error) {
	if standard == 0 {
		return nil, nil
	}
	percent := new(big.Rat).SetFrac64(actual, standard)
	percent.Mul(percent, big.NewRat(100, 1))
	value, err := formatWorkTimeRational(percent)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func formatWorkTimeRational(number *big.Rat) (string, error) {
	digits, exact := number.FloatPrec()
	if !exact {
		digits = workTimeRecurringDigits
	}
	if digits >= maxWorkTimeScalarBytes {
		return "", errs.Invalid("panorama_metric_value_limit", "全景指标的数值超过计算上限，请缩小查询范围或调整指标")
	}
	text := number.FloatString(digits)
	if !exact {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
		if text == "-0" {
			text = "0"
		}
	}
	if len(text) > maxWorkTimeScalarBytes {
		return "", errs.Invalid("panorama_metric_value_limit", "全景指标的数值超过计算上限，请缩小查询范围或调整指标")
	}
	return text, nil
}

// ListWorkTimeEntries returns the caller member's active work-time entries on one work item.
func (s *Service) ListWorkTimeEntries(ctx context.Context, subject authz.Subject, projectID, recordID string, input planningbiz.WorkTimeEntryListInput) (planningbiz.WorkTimeEntryPage, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.WorkTimeEntryPage{}, err
	}
	if err := normalizeWorkTimeEntryList(&input); err != nil {
		return planningbiz.WorkTimeEntryPage{}, err
	}
	scopeRaw, err := json.Marshal([]string{"work_time_entries", subject.TenantID(), subject.MemberID(), projectID, recordID, input.StartDate, input.EndDate})
	if err != nil {
		return planningbiz.WorkTimeEntryPage{}, err
	}
	scope := workTimeScopeChecksum(scopeRaw)
	position, err := decodeWorkTimeEntryCursor(input.Cursor, scope)
	if err != nil {
		return planningbiz.WorkTimeEntryPage{}, err
	}
	if s.workTime.AuthorizeRecordRead == nil {
		return planningbiz.WorkTimeEntryPage{}, errors.New("planning: AuthorizeRecordRead collaborator is not configured")
	}
	var page planningbiz.WorkTimeEntryPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := s.workTime.AuthorizeRecordRead(ctx, tx, subject, projectID, recordID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+workTimeEntryColumns+` FROM records r JOIN work_time_entries e ON `+workTimeEntryRecordMatch+`
			WHERE (r.tenant_id,r.project_id,r.id,e.member_id)=($1,$2,$3,$4) AND e.voided_at IS NULL
			AND e.work_date >= COALESCE(NULLIF($5,'')::date,'-infinity'::date)
			AND e.work_date <= COALESCE(NULLIF($6,'')::date,'infinity'::date)
			AND (NULLIF($7,'') IS NULL OR (e.work_date,e.id)<(NULLIF($7,'')::date,NULLIF($8,'')::uuid))
			ORDER BY e.work_date DESC,e.id DESC LIMIT $9`,
			subject.TenantID(), projectID, recordID, subject.MemberID(), input.StartDate, input.EndDate, position.Date, position.ID, input.Limit+1)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (planningbiz.WorkTimeEntry, error) {
			return scanWorkTimeEntry(row, recordID)
		})
		if err != nil {
			return err
		}
		page = planningbiz.WorkTimeEntryPage{Items: sliceOrEmpty(items)}
		if len(items) > input.Limit {
			page.Items = items[:input.Limit]
			page.NextCursor, err = encodeWorkTimeEntryCursor(scope, page.Items[input.Limit-1])
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return planningbiz.WorkTimeEntryPage{}, err
	}
	return page, nil
}

// WorkTimeSummary aggregates team work-time entries for an authorized work item or workflow node.
func (s *Service) WorkTimeSummary(ctx context.Context, subject authz.Subject, projectID, recordID string, input planningbiz.WorkTimeSummaryInput) (planningbiz.WorkTimeSummary, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.WorkTimeSummary{}, err
	}
	if err := normalizeWorkTimeSummary(input); err != nil {
		return planningbiz.WorkTimeSummary{}, err
	}
	if s.workTime.AuthorizeSummaryRead == nil {
		return planningbiz.WorkTimeSummary{}, errors.New("planning: AuthorizeSummaryRead collaborator is not configured")
	}
	var result planningbiz.WorkTimeSummary
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		recordTypeID, err := s.workTime.AuthorizeSummaryRead(ctx, tx, subject, projectID, recordID, input.NodeID)
		if err != nil {
			return err
		}
		result = planningbiz.WorkTimeSummary{
			ProjectID: projectID,
			RecordID:  recordID,
			NodeID:    input.NodeID,
			Groups:    []planningbiz.WorkTimeSummaryGroup{},
		}
		if input.NodeID != "" {
			if err := tx.QueryRowContext(ctx, `SELECT r.flow_key,r.flow_config_revision,`+recordWorkflowEpochForRecordSQL+`
				FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
				subject.TenantID(), projectID, recordID).
				Scan(&result.WorkflowID, &result.WorkflowConfigRevision, &result.WorkflowEpoch); err != nil {
				return err
			}
		}
		if err := summarizeWorkTimeEntriesTx(ctx, tx, subject.TenantID(), projectID, recordID, recordTypeID, input, &result); err != nil || input.NodeID != "" {
			return err
		}
		return s.addNodeWorkTimeTx(ctx, tx, subject, projectID, recordID, input, &result)
	})
	if err != nil {
		return planningbiz.WorkTimeSummary{}, err
	}
	return result, nil
}

// addNodeWorkTimeTx adds the time on every node that the caller can read, also on nodes of earlier workflows.
func (s *Service) addNodeWorkTimeTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string, input planningbiz.WorkTimeSummaryInput, result *planningbiz.WorkTimeSummary) error {
	if s.workTime.ReadableSummaryNodes == nil {
		return errors.New("planning: ReadableSummaryNodes collaborator is not configured")
	}
	rawRows, err := tx.QueryContext(ctx, `SELECT e.workflow_type_id,e.workflow_id,e.workflow_config_revision,
			e.workflow_epoch=`+recordWorkflowEpochForRecordSQL+`,e.node_id,sum(e.minutes),count(*)
		FROM records r JOIN work_time_entries e ON `+workTimeEntryRecordMatch+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND e.node_id<>'' AND e.voided_at IS NULL
		AND e.work_date >= COALESCE(NULLIF($4,'')::date,'-infinity'::date)
		AND e.work_date <= COALESCE(NULLIF($5,'')::date,'infinity'::date)
		GROUP BY 1,2,3,4,5`, subject.TenantID(), projectID, recordID, input.StartDate, input.EndDate)
	if err != nil {
		return err
	}
	nodes, err := platformdb.ScanRows(rawRows, func(row platformdb.RowScanner) (planningmodel.WorkTimeNode, error) {
		var node planningmodel.WorkTimeNode
		err := row.Scan(&node.TypeID, &node.WorkflowID, &node.ConfigRevision, &node.Current, &node.NodeID, &node.Minutes, &node.EntryCount)
		return node, err
	})
	if err != nil {
		return err
	}
	readable, err := s.workTime.ReadableSummaryNodes(ctx, tx, subject, projectID, recordID, nodes)
	if err != nil {
		return err
	}
	var minutes, entries int64
	for i, node := range nodes {
		if readable[i] {
			minutes += node.Minutes
			entries += node.EntryCount
		}
	}
	result.NodeMinutes, result.NodeEntryCount = &minutes, &entries
	return nil
}

type workTimeSummaryRow struct {
	total bool
	planningbiz.WorkTimeSummaryGroup
}

func summarizeWorkTimeEntriesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, recordTypeID string, input planningbiz.WorkTimeSummaryInput, result *planningbiz.WorkTimeSummary) error {
	baseArgs := []any{
		tenantID, projectID, recordID, input.NodeID, input.StartDate, input.EndDate,
		result.WorkflowConfigRevision, recordTypeID, result.WorkflowID, result.WorkflowEpoch,
	}
	var rawRows *sql.Rows
	var err error
	switch input.GroupBy {
	case "":
		rawRows, err = tx.QueryContext(ctx, `SELECT true AS is_total,''::text AS bucket_member,''::text AS bucket_date,
			COALESCE(sum(e.minutes),0),count(*)`+workTimeSummaryWhereSQL, baseArgs...)
	case workTimeSummaryGroupMember:
		rawRows, err = tx.QueryContext(ctx, `SELECT GROUPING(e.member_id)<>0 AS is_total,COALESCE(e.member_id,'') COLLATE "C" AS bucket_member,''::text AS bucket_date,
			COALESCE(sum(e.minutes),0),count(*)`+workTimeSummaryWhereSQL+`
			GROUP BY GROUPING SETS ((),(e.member_id))
			ORDER BY is_total DESC,bucket_date,bucket_member LIMIT $11`,
			append(baseArgs, maxWorkTimeSummaryGroups+2)...)
	case workTimeSummaryGroupDate:
		rawRows, err = tx.QueryContext(ctx, `SELECT GROUPING(e.work_date)<>0 AS is_total,''::text AS bucket_member,COALESCE(to_char(e.work_date,'YYYY-MM-DD'),'') AS bucket_date,
			COALESCE(sum(e.minutes),0),count(*)`+workTimeSummaryWhereSQL+`
			GROUP BY GROUPING SETS ((),(e.work_date))
			ORDER BY is_total DESC,bucket_date,bucket_member LIMIT $11`,
			append(baseArgs, maxWorkTimeSummaryGroups+2)...)
	case workTimeSummaryGroupMemberDate:
		rawRows, err = tx.QueryContext(ctx, `SELECT GROUPING(e.work_date)<>0 AS is_total,COALESCE(e.member_id,'') COLLATE "C" AS bucket_member,COALESCE(to_char(e.work_date,'YYYY-MM-DD'),'') AS bucket_date,
			COALESCE(sum(e.minutes),0),count(*)`+workTimeSummaryWhereSQL+`
			GROUP BY GROUPING SETS ((),(e.work_date,e.member_id))
			ORDER BY is_total DESC,bucket_date,bucket_member LIMIT $11`,
			append(baseArgs, maxWorkTimeSummaryGroups+2)...)
	default:
		return errs.Invalid("invalid_work_time_summary", "请选择按成员、日期或成员与日期汇总")
	}
	if err != nil {
		return err
	}
	rows, err := platformdb.ScanRows(rawRows, func(row platformdb.RowScanner) (workTimeSummaryRow, error) {
		var item workTimeSummaryRow
		err := row.Scan(&item.total, &item.MemberID, &item.WorkDate, &item.TotalMinutes, &item.EntryCount)
		return item, err
	})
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
		return errs.Invalid("work_time_summary_group_limit", "团队工时分组超过 500 项，请缩小日期范围")
	}
	return nil
}

// CreateWorkTimeEntry records an idempotent work-time entry, enforcing daily limits and emitting outbox events.
func (s *Service) CreateWorkTimeEntry(ctx context.Context, subject authz.Subject, requestID, projectID, recordID string, input planningbiz.CreateWorkTimeEntryInput, idempotencyKey string) (planningbiz.WorkTimeEntry, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	if !configIdentifier.MatchString(idempotencyKey) {
		return planningbiz.WorkTimeEntry{}, errs.Invalid("invalid_idempotency_key", "请提供 1 至 128 个有效字符的幂等键")
	}
	if err := normalizeCreateWorkTimeEntry(&input); err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	command, err := json.Marshal(struct {
		RecordID string
		Input    planningbiz.CreateWorkTimeEntryInput
	}{recordID, input})
	if err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	digest := sha256.Sum256(command)
	if s.workTime.AuthorizeWrite == nil || s.workTime.LookupIdempotency == nil ||
		s.workTime.SaveIdempotency == nil || s.workTime.AppendWorkTimeEntryOutbox == nil {
		return planningbiz.WorkTimeEntry{}, errors.New("planning: work-time write collaborators are not configured")
	}
	var result planningbiz.WorkTimeEntry
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		validateCreateNode, err := s.workTime.AuthorizeWrite(ctx, tx, subject, projectID, recordID)
		if err != nil {
			return err
		}
		// Recognize accepted commands before applying today's registration policy.
		receiptBytes, found, err := s.workTime.LookupIdempotency(ctx, tx, subject, projectID, idempotencyKey, digest)
		if err != nil {
			return err
		}
		if found {
			return json.Unmarshal(receiptBytes, &result)
		}
		if err := validateCreateNode(ctx, input.NodeID); err != nil {
			return err
		}
		limit, err := lockWorkTimeDailyLimitTx(ctx, tx, subject)
		if err != nil {
			return err
		}
		if err := requireWorkTimeDailyCapacityTx(ctx, tx, subject, limit, input.WorkDate, input.Minutes); err != nil {
			return err
		}
		result, err = insertWorkTimeEntryTx(ctx, tx, subject, projectID, recordID, input)
		if err != nil {
			return err
		}
		if err := s.workTime.AppendWorkTimeEntryOutbox(ctx, tx, subject, requestID, projectID, recordID, result.ID, result.Revision, "work_time_entry.created"); err != nil {
			return err
		}
		return s.workTime.SaveIdempotency(ctx, tx, subject, projectID, idempotencyKey, digest, result)
	})
	if err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	return result, nil
}

// UpdateWorkTimeEntry updates an existing own work-time entry at an expected optimistic revision.
func (s *Service) UpdateWorkTimeEntry(ctx context.Context, subject authz.Subject, requestID, projectID, recordID, entryID string, input planningbiz.UpdateWorkTimeEntryInput) (planningbiz.WorkTimeEntry, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	if err := normalizeUpdateWorkTimeEntry(&input); err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	return s.changeWorkTimeEntry(ctx, subject, requestID, projectID, recordID, entryID, input.Revision, &input)
}

// VoidWorkTimeEntry voids an existing own work-time entry at an expected optimistic revision.
func (s *Service) VoidWorkTimeEntry(ctx context.Context, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64) (planningbiz.WorkTimeEntry, error) {
	if err := requireMemberIdentity(subject); err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	return s.changeWorkTimeEntry(ctx, subject, requestID, projectID, recordID, entryID, revision, nil)
}

func (s *Service) changeWorkTimeEntry(ctx context.Context, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64, correction *planningbiz.UpdateWorkTimeEntryInput) (planningbiz.WorkTimeEntry, error) {
	if revision < 1 || !validWorkTimeEntryID(entryID) {
		return planningbiz.WorkTimeEntry{}, errs.Invalid("invalid_work_time_entry", "请提供有效的工时记录标识和修订号")
	}
	if s.workTime.AuthorizeWrite == nil || s.workTime.AppendWorkTimeEntryOutbox == nil {
		return planningbiz.WorkTimeEntry{}, errors.New("planning: work-time write collaborators are not configured")
	}
	var result planningbiz.WorkTimeEntry
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := s.workTime.AuthorizeWrite(ctx, tx, subject, projectID, recordID); err != nil {
			return err
		}
		current, err := findOwnWorkTimeEntryTx(ctx, tx, subject, projectID, recordID, entryID)
		if err != nil {
			return err
		}
		if current.Revision != revision {
			return staleWorkTimeEntryRevision()
		}
		if current.VoidedAt != nil {
			return errs.Conflict("work_time_entry_voided", "已作废的工时记录不能修改")
		}
		if correction != nil && current.WorkDate == correction.WorkDate &&
			current.Minutes == correction.Minutes && current.Description == correction.Description {
			result = current
			return nil
		}
		limit, err := lockWorkTimeDailyLimitTx(ctx, tx, subject)
		if err != nil {
			return err
		}
		if correction != nil {
			added := correction.Minutes
			if current.WorkDate == correction.WorkDate {
				added -= current.Minutes
			}
			if err := requireWorkTimeDailyCapacityTx(ctx, tx, subject, limit, correction.WorkDate, added); err != nil {
				return err
			}
		}
		result, err = applyWorkTimeEntryChangeTx(ctx, tx, subject, projectID, recordID, entryID, revision, correction)
		if err != nil {
			return err
		}
		eventType := "work_time_entry.updated"
		if correction == nil {
			eventType = "work_time_entry.voided"
		}
		return s.workTime.AppendWorkTimeEntryOutbox(ctx, tx, subject, requestID, projectID, recordID, result.ID, result.Revision, eventType)
	})
	if err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	return result, nil
}

func lockWorkTimeDailyLimitTx(ctx context.Context, tx *sql.Tx, subject authz.Subject) (*int, error) {
	calendar, err := loadTenantWorkCalendarTx(ctx, tx, subject.TenantID())
	if err != nil || calendar.DailyWorkTimeLimitMinutes == nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1::integer,
		hashtext(jsonb_build_array($2::text,$3::text)::text))`,
		workTimeDailyLimitLockNamespace, subject.TenantID(), subject.MemberID())
	if err != nil {
		return nil, err
	}
	return calendar.DailyWorkTimeLimitMinutes, nil
}

func requireWorkTimeDailyCapacityTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, limit *int, workDate string, added int) error {
	if limit == nil || added <= 0 {
		return nil
	}
	var exceeded bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(minutes),0) > $4::integer
		FROM work_time_entries WHERE (tenant_id,member_id,work_date)=($1,$2,$3::text::date)
		AND voided_at IS NULL`,
		subject.TenantID(), subject.MemberID(), workDate, *limit-added).Scan(&exceeded)
	if err != nil {
		return err
	}
	if exceeded {
		return errs.Conflict("work_time_daily_limit_exceeded", "本次操作会超过每日工时登记上限")
	}
	return nil
}

func insertWorkTimeEntryTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string, input planningbiz.CreateWorkTimeEntryInput) (planningbiz.WorkTimeEntry, error) {
	entryID, err := platformid.NewString()
	if err != nil {
		return planningbiz.WorkTimeEntry{}, err
	}
	return scanWorkTimeEntry(tx.QueryRowContext(ctx, `INSERT INTO work_time_entries AS e
		(tenant_id,project_id,record_id,id,member_id,node_id,workflow_id,workflow_type_id,workflow_config_revision,workflow_epoch,
		 node_attempt,work_date,minutes,description)
		SELECT r.tenant_id,r.project_id,r.id,$4::uuid,$5,$6,
			CASE WHEN $6='' THEN '' ELSE r.flow_key END,
			CASE WHEN $6='' THEN '' ELSE r.type_id END,
			CASE WHEN $6='' THEN NULL ELSE r.flow_config_revision END,
			CASE WHEN $6='' THEN 0 ELSE `+recordWorkflowEpochForRecordSQL+` END,
			CASE WHEN $6='' THEN NULL ELSE `+activeRecordNodeWorkTimeAttemptSQL+`$6) END,$7::text::date,$8,$9
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		RETURNING `+workTimeEntryColumns,
		subject.TenantID(), projectID, recordID, entryID, subject.MemberID(),
		input.NodeID, input.WorkDate, input.Minutes, input.Description), recordID)
}

func findOwnWorkTimeEntryTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, entryID string) (planningbiz.WorkTimeEntry, error) {
	entry, err := scanWorkTimeEntry(tx.QueryRowContext(ctx, `SELECT `+workTimeEntryColumns+`
		FROM records r JOIN work_time_entries e ON `+workTimeEntryRecordMatch+`
		WHERE (r.tenant_id,r.project_id,r.id,e.member_id,e.id)=($1,$2,$3,$4,$5::uuid)`,
		subject.TenantID(), projectID, recordID, subject.MemberID(), entryID), recordID)
	if errors.Is(err, sql.ErrNoRows) {
		return planningbiz.WorkTimeEntry{}, errs.NotFound("work_time_entry_not_found", "工时记录不存在或无法访问")
	}
	return entry, err
}

func applyWorkTimeEntryChangeTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, entryID string, revision int64, correction *planningbiz.UpdateWorkTimeEntryInput) (planningbiz.WorkTimeEntry, error) {
	var row *sql.Row
	if correction != nil {
		row = tx.QueryRowContext(ctx, `UPDATE work_time_entries AS e
			SET work_date=$7::text::date,minutes=$8,description=$9,
				revision=e.revision+1,updated_at=statement_timestamp()
			FROM records r
			WHERE `+workTimeEntryRecordMatch+`
			AND (r.tenant_id,r.project_id,r.id,e.member_id,e.id,e.revision)=($1,$2,$3,$4,$5::uuid,$6)
			AND e.voided_at IS NULL RETURNING `+workTimeEntryColumns,
			subject.TenantID(), projectID, recordID, subject.MemberID(), entryID, revision,
			correction.WorkDate, correction.Minutes, correction.Description)
	} else {
		row = tx.QueryRowContext(ctx, `UPDATE work_time_entries AS e
			SET voided_at=statement_timestamp(),
				revision=e.revision+1,updated_at=statement_timestamp()
			FROM records r
			WHERE `+workTimeEntryRecordMatch+`
			AND (r.tenant_id,r.project_id,r.id,e.member_id,e.id,e.revision)=($1,$2,$3,$4,$5::uuid,$6)
			AND e.voided_at IS NULL RETURNING `+workTimeEntryColumns,
			subject.TenantID(), projectID, recordID, subject.MemberID(), entryID, revision)
	}
	entry, err := scanWorkTimeEntry(row, recordID)
	if errors.Is(err, sql.ErrNoRows) {
		return planningbiz.WorkTimeEntry{}, staleWorkTimeEntryRevision()
	}
	return entry, err
}

func staleWorkTimeEntryRevision() error {
	return errs.Conflict("stale_work_time_entry_revision", "工时记录已变更，请刷新后重试")
}

func scanWorkTimeEntry(row platformdb.RowScanner, recordID string) (planningbiz.WorkTimeEntry, error) {
	entry := planningbiz.WorkTimeEntry{RecordID: recordID}
	err := scanWorkTimeEntryFields(row, &entry)
	return entry, err
}

func scanMyWorkTimeEntry(row platformdb.RowScanner) (planningbiz.MyWorkTimeEntry, error) {
	var item planningbiz.MyWorkTimeEntry
	err := scanWorkTimeEntryFields(row, &item.WorkTimeEntry, &item.RecordID, &item.SpaceID, &item.ProjectName, &item.RecordTitle, &item.DisplayCode)
	return item, err
}

func scanWorkTimeEntryFields(row platformdb.RowScanner, entry *planningbiz.WorkTimeEntry, extra ...any) error {
	fields := []any{
		&entry.ID, &entry.ProjectID, &entry.MemberID, &entry.NodeID, &entry.WorkflowID,
		&entry.WorkflowConfigRevision, &entry.WorkflowEpoch, &entry.NodeAttempt, &entry.WorkDate,
		&entry.Minutes, &entry.Description, &entry.Revision, &entry.CreatedAt, &entry.UpdatedAt, &entry.VoidedAt,
	}
	err := row.Scan(append(fields, extra...)...)
	if err == nil {
		entry.CreatedAt, entry.UpdatedAt = entry.CreatedAt.UTC(), entry.UpdatedAt.UTC()
		if entry.VoidedAt != nil {
			when := entry.VoidedAt.UTC()
			entry.VoidedAt = &when
		}
	}
	return err
}

type workTimeEntryCursor struct {
	Scope string `json:"scope"`
	Date  string `json:"date"`
	ID    string `json:"id"`
}

func workTimeScopeChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

func encodeWorkTimeEntryCursor(scope string, last planningbiz.WorkTimeEntry) (string, error) {
	raw, err := json.Marshal(workTimeEntryCursor{Scope: scope, Date: last.WorkDate, ID: last.ID})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeWorkTimeEntryCursor(raw, scope string) (workTimeEntryCursor, error) {
	if raw == "" {
		return workTimeEntryCursor{}, nil
	}
	bad := errs.Invalid("invalid_cursor", "工时记录的分页标识无效或不属于此查询")
	var position workTimeEntryCursor
	if !validate.DecodeCursor(raw, 512, &position) || position.Scope != scope ||
		position.Date == "" || !planningbiz.ValidScheduleDate(position.Date) || !validWorkTimeEntryID(position.ID) {
		return workTimeEntryCursor{}, bad
	}
	return position, nil
}

func validWorkTimeEntryID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func normalizeCreateWorkTimeEntry(input *planningbiz.CreateWorkTimeEntryInput) error {
	if input.NodeID != "" && !configIdentifier.MatchString(input.NodeID) {
		return errs.Invalid("invalid_work_time_entry", "请选择有效的流程节点")
	}
	return normalizeWorkTimeEntryValues(input.WorkDate, input.Minutes, &input.Description)
}

func normalizeUpdateWorkTimeEntry(input *planningbiz.UpdateWorkTimeEntryInput) error {
	if input.Revision < 1 {
		return errs.Invalid("invalid_work_time_entry", "请提供有效的工时记录修订号")
	}
	return normalizeWorkTimeEntryValues(input.WorkDate, input.Minutes, &input.Description)
}

func normalizeWorkTimeEntryValues(workDate string, minutes int, description *string) error {
	if workDate == "" || !planningbiz.ValidScheduleDate(workDate) {
		return errs.Invalid("invalid_work_time_entry", "工时日期须为有效的 YYYY-MM-DD 日期")
	}
	if minutes < 1 || minutes > 1440 {
		return errs.Invalid("invalid_work_time_entry", "工时须为 1 至 1440 分钟")
	}
	value := strings.TrimSpace(*description)
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) || utf8.RuneCountInString(value) > 2000 {
		return errs.Invalid("invalid_work_time_entry", "工时说明最多 2000 字，并须使用有效文本")
	}
	*description = value
	return nil
}

func normalizeWorkTimeEntryList(input *planningbiz.WorkTimeEntryListInput) error {
	if !planningbiz.ValidScheduleDate(input.StartDate) || !planningbiz.ValidScheduleDate(input.EndDate) ||
		(input.StartDate != "" && input.EndDate != "" && input.StartDate > input.EndDate) {
		return errs.Invalid("invalid_work_time_entry", "工时查询日期须为有效日期且结束日期不得早于开始日期")
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return errs.Invalid("invalid_work_time_entry", "每页须查询 1 至 100 条工时记录")
	}
	return nil
}

func normalizeWorkTimeSummary(input planningbiz.WorkTimeSummaryInput) error {
	if input.NodeID != "" && !configIdentifier.MatchString(input.NodeID) {
		return errs.Invalid("invalid_work_time_summary", "请选择有效的流程节点")
	}
	if !planningbiz.ValidScheduleDate(input.StartDate) || !planningbiz.ValidScheduleDate(input.EndDate) ||
		(input.StartDate != "" && input.EndDate != "" && input.StartDate > input.EndDate) {
		return errs.Invalid("invalid_work_time_summary", "汇总日期须为有效日期且结束日期不得早于开始日期")
	}
	switch input.GroupBy {
	case "", workTimeSummaryGroupMember, workTimeSummaryGroupDate, workTimeSummaryGroupMemberDate:
		return nil
	default:
		return errs.Invalid("invalid_work_time_summary", "请选择按成员、日期或成员与日期汇总")
	}
}
