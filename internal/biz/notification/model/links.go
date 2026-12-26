package model

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

const MaxMetricDigestCellBytes = 128

func WorkItemURL(pattern, projectID, recordID string) string {
	return strings.NewReplacer("{projectId}", url.PathEscape(projectID), "{workItemId}", url.PathEscape(recordID)).Replace(pattern)
}

func TrimMetricDigestText(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	const ellipsis = "…"
	end := maxBytes - len(ellipsis)
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + ellipsis
}

func MetricDigestBaseURL(workItemPattern string) string {
	workItemURL, err := url.Parse(WorkItemURL(workItemPattern, "project", "record"))
	if err != nil || workItemURL == nil {
		return ""
	}
	if workItemURL.Scheme != "https" || workItemURL.Host == "" || len(workItemURL.Host) > 260 {
		return ""
	}
	return "https://" + workItemURL.Host
}

func CommentNotificationContent(kind, projectID, recordID, commentID string, item *NotificationWorkItem, archived bool) *Content {
	link := &NotificationLink{ProjectID: projectID, WorkItemID: recordID, Archived: archived}
	if !archived {
		link.CommentID = commentID
	}
	title := "「" + item.Title + "」中你参与的讨论有新回复"
	if kind == CommentMentionKind {
		title = "你在「" + item.Title + "」的评论中被提及"
	}
	return &Content{Title: title, Link: link, WorkItem: item}
}
