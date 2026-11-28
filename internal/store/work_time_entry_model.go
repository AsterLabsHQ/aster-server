package store

import (
	"strings"
	"time"
	"unicode/utf8"
)

type WorkTimeEntry struct {
	ID                     string     `json:"id"`
	ProjectID              string     `json:"projectId"`
	RecordID               string     `json:"recordId"`
	MemberID               string     `json:"memberId"`
	NodeID                 string     `json:"nodeId,omitempty"`
	NodeAttempt            int        `json:"nodeAttempt,omitempty"`
	WorkflowID             string     `json:"workflowId,omitempty"`
	WorkflowConfigRevision int64      `json:"workflowConfigRevision,omitempty"`
	WorkflowEpoch          int64      `json:"workflowEpoch,omitempty"`
	WorkDate               string     `json:"workDate"`
	Minutes                int        `json:"minutes"`
	Description            string     `json:"description,omitempty"`
	Revision               int64      `json:"revision"`
	CreatedAt              time.Time  `json:"createdAt"`
	UpdatedAt              time.Time  `json:"updatedAt"`
	VoidedAt               *time.Time `json:"voidedAt,omitempty"`
}

type CreateWorkTimeEntryInput struct {
	NodeID      string `json:"nodeId,omitempty"`
	WorkDate    string `json:"workDate"`
	Minutes     int    `json:"minutes"`
	Description string `json:"description,omitempty"`
}

type UpdateWorkTimeEntryInput struct {
	Revision    int64  `json:"revision"`
	WorkDate    string `json:"workDate"`
	Minutes     int    `json:"minutes"`
	Description string `json:"description,omitempty"`
}

type WorkTimeEntryListInput struct {
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
}

type WorkTimeEntryPage struct {
	Items      []WorkTimeEntry `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

func normalizeCreateWorkTimeEntry(input *CreateWorkTimeEntryInput) error {
	if input.NodeID != "" && !configIdentifier.MatchString(input.NodeID) {
		return invalid("invalid_work_time_entry", "请选择有效的流程节点")
	}
	return normalizeWorkTimeEntryValues(input.WorkDate, input.Minutes, &input.Description)
}

func normalizeUpdateWorkTimeEntry(input *UpdateWorkTimeEntryInput) error {
	if input.Revision < 1 {
		return invalid("invalid_work_time_entry", "请提供有效的工时记录修订号")
	}
	return normalizeWorkTimeEntryValues(input.WorkDate, input.Minutes, &input.Description)
}

func normalizeWorkTimeEntryValues(workDate string, minutes int, description *string) error {
	if workDate == "" || !validScheduleDate(workDate) {
		return invalid("invalid_work_time_entry", "工时日期须为有效的 YYYY-MM-DD 日期")
	}
	if minutes < 1 || minutes > 1440 {
		return invalid("invalid_work_time_entry", "工时须为 1 至 1440 分钟")
	}
	value := strings.TrimSpace(*description)
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) || utf8.RuneCountInString(value) > 2000 {
		return invalid("invalid_work_time_entry", "工时说明最多 2000 字，并须使用有效文本")
	}
	*description = value
	return nil
}

func normalizeWorkTimeEntryList(input *WorkTimeEntryListInput) error {
	if !validScheduleDate(input.StartDate) || !validScheduleDate(input.EndDate) ||
		(input.StartDate != "" && input.EndDate != "" && input.StartDate > input.EndDate) {
		return invalid("invalid_work_time_entry", "工时查询日期须为有效日期且结束日期不得早于开始日期")
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return invalid("invalid_work_time_entry", "每页须查询 1 至 100 条工时记录")
	}
	return nil
}
