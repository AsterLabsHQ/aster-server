package notification

import (
	"fmt"
	"strconv"

	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
)

func commentNotificationContent(kind, projectID, recordID, commentID string, item *notificationbiz.NotificationWorkItem, archived bool) *notificationbiz.NotificationContent {
	link := &NotificationLink{ProjectID: projectID, WorkItemID: recordID, Archived: archived}
	if !archived {
		link.CommentID = commentID
	}
	title := "「" + item.Title + "」中你参与的讨论有新回复"
	if kind == commentMentionNotificationKind {
		title = "你在「" + item.Title + "」的评论中被提及"
	}
	return &notificationbiz.NotificationContent{Title: title, Link: link, WorkItem: item}
}

func reviewIssueNotificationContent(projectID, recordID string, item *notificationbiz.NotificationWorkItem, archived bool) *notificationbiz.NotificationContent {
	return &notificationbiz.NotificationContent{Title: "新的评审问题「" + item.Title + "」", WorkItem: item, Link: &NotificationLink{
		ProjectID: projectID, WorkItemID: recordID, Archived: archived,
	}}
}

func recordImportNotificationContent(projectID, importID, mode, status, fileName string, totalRows, createdRows, updatedRows, unchangedRows, failedRows, skippedRows int) *notificationbiz.NotificationContent {
	title := "工作项批量导入完成"
	switch status {
	case "partially_succeeded":
		title = "工作项批量导入部分成功"
	case "failed":
		title = "工作项批量导入失败"
	case "canceled":
		title = "工作项批量导入已取消"
	}
	fields := []NotificationContentField{
		{Label: "总行数", Value: strconv.Itoa(totalRows)},
		{Label: "已创建", Value: strconv.Itoa(createdRows)},
		{Label: "失败", Value: strconv.Itoa(failedRows)},
		{Label: "跳过", Value: strconv.Itoa(skippedRows)},
	}
	if mode == "update" {
		fields = []NotificationContentField{
			{Label: "总行数", Value: strconv.Itoa(totalRows)},
			{Label: "已更新", Value: strconv.Itoa(updatedRows)},
			{Label: "未变更", Value: strconv.Itoa(unchangedRows)},
			{Label: "失败", Value: strconv.Itoa(failedRows)},
			{Label: "跳过", Value: strconv.Itoa(skippedRows)},
		}
	}
	content := &notificationbiz.NotificationContent{
		Title:  title,
		Fields: fields,
		ImportResult: &notificationbiz.NotificationImportResult{
			FileName:      fileName,
			TotalRows:     totalRows,
			CreatedRows:   createdRows,
			UpdatedRows:   updatedRows,
			UnchangedRows: unchangedRows,
			FailedRows:    failedRows,
			SkippedRows:   skippedRows,
		},
	}
	if fileName != "" {
		content.Paragraphs = []string{fileName}
	}
	if failedRows+skippedRows > 0 && projectID != "" && importID != "" {
		content.ErrorReportURL = fmt.Sprintf("/open/v1/projects/%s/record-imports/%s/errors", projectID, importID)
	}
	return content
}
