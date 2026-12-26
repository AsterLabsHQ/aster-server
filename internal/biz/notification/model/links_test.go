package model

import (
	"strings"
	"testing"
)

func TestCommentNotificationContent(t *testing.T) {
	workItem := &NotificationWorkItem{Title: "需求讨论", DisplayCode: "R-2"}
	for _, test := range []struct {
		kind     string
		archived bool
		target   string
		title    string
	}{
		{CommentMentionKind, false, "comment", "提及"},
		{CommentMentionKind, true, "", "提及"},
		{CommentReplyKind, false, "comment", "新回复"},
		{CommentReplyKind, true, "", "新回复"},
	} {
		content := CommentNotificationContent(test.kind, "project", "item", "comment", workItem, test.archived)
		want := NotificationLink{ProjectID: "project", WorkItemID: "item", CommentID: test.target, Archived: test.archived}
		if content.Link == nil || *content.Link != want || content.WorkItem != workItem ||
			!strings.Contains(content.Title, test.title) || content.Node != nil || len(content.Actions) != 0 {
			t.Errorf("%s archived=%t: %+v", test.kind, test.archived, content)
		}
	}
}
