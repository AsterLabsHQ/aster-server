package notification

import (
	"fmt"
	"strconv"

	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
)

func commentMentionNotificationContent(projectID, recordID, commentID, title string, archived bool) *notificationbiz.NotificationContent {
	link := &NotificationLink{ProjectID: projectID, WorkItemID: recordID, Archived: archived}
	if !archived {
		link.CommentID = commentID
	}
	return &notificationbiz.NotificationContent{Title: "你在「" + title + "」的评论中被提及", Link: link}
}

func reviewIssueNotificationContent(projectID, recordID, title string, archived bool) *notificationbiz.NotificationContent {
	return &notificationbiz.NotificationContent{Title: "新的评审问题「" + title + "」", Link: &NotificationLink{
		ProjectID: projectID, WorkItemID: recordID, Archived: archived,
	}}
}

func recordImportNotificationContent(projectID, importID, status, fileName string, totalRows, createdRows, failedRows, skippedRows int) *notificationbiz.NotificationContent {
	title := "工作项批量导入完成"
	switch status {
	case "partially_succeeded":
		title = "工作项批量导入部分成功"
	case "failed":
		title = "工作项批量导入失败"
	case "canceled":
		title = "工作项批量导入已取消"
	}
	content := &notificationbiz.NotificationContent{
		Title: title,
		Fields: []NotificationContentField{
			{Label: "总行数", Value: strconv.Itoa(totalRows)},
			{Label: "已创建", Value: strconv.Itoa(createdRows)},
			{Label: "失败", Value: strconv.Itoa(failedRows)},
			{Label: "跳过", Value: strconv.Itoa(skippedRows)},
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
