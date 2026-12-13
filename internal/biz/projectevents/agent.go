package projectevents

import (
	"errors"
	"slices"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// AgentChange reads the private event paired with the audit entry. Only
// direct member actions can initiate work. Removing a source always withdraws
// authority, even when an application or a background operation removed it.
func AgentChange(subject authz.Subject, input eventmodel.ProjectEventWrite, event eventmodel.ProjectEvent) (agentbiz.WorkItemEvent, error) {
	change := agentbiz.WorkItemEvent{
		TenantID: event.TenantID, ProjectID: event.ProjectID, RecordID: event.Resource.ID, EventID: event.EventID,
	}
	direct := subject.Kind() == authz.Member && subject.TenantID() == event.TenantID &&
		event.Actor == (eventmodel.ProjectEventActor{Kind: "member", MemberID: subject.MemberID()}) &&
		input.CausedByAutomationRunID == "" && input.CausedByAutomationProjectID == ""
	switch event.Type {
	case "work_item.created", eventmodel.RecordAssigneesChangedEvent:
		change.Kind = "assignment"
		var previous, current []string
		switch data := event.Data.(type) {
		case map[string]any:
			var beforeOK, afterOK bool
			previous, beforeOK = data["previousAssigneeIds"].([]string)
			current, afterOK = data["assigneeIds"].([]string)
			if !afterOK || (event.Type == eventmodel.RecordAssigneesChangedEvent && !beforeOK) {
				return agentbiz.WorkItemEvent{}, errors.New("invalid work item assignee lists")
			}
			if data["origin"] != nil || data["importId"] != nil {
				direct = false
			}
		case map[string][]string:
			// Project membership cleanup can only remove assignments.
			direct = false
			previous, current = data["previousAssigneeIds"], data["assigneeIds"]
		default:
			return agentbiz.WorkItemEvent{}, errors.New("invalid work item assignment event")
		}
		change.Removed = memberDifference(previous, current)
		if direct {
			change.Added = memberDifference(current, previous)
		}
	case eventmodel.RecordCommentMentionedEvent:
		data, ok := event.Data.(workitemmodel.RecordCommentMentionEventData)
		if !ok {
			return agentbiz.WorkItemEvent{}, errors.New("invalid work item mention event")
		}
		change.Kind, change.CommentID, change.CommentRevision = "mention", data.CommentID, data.CommentRevision
		if direct {
			change.Added = slices.Clone(data.MentionMemberIDs)
		}
	case "work_item.comment_updated", "work_item.comment_deleted":
		data, ok := event.Data.(workitemmodel.RecordCommentEventData)
		if !ok || data.CommentID != event.Resource.ID {
			return agentbiz.WorkItemEvent{}, errors.New("invalid work item comment change event")
		}
		change.Kind, change.RecordID = "mention", data.RecordID
		change.CommentID, change.CommentRevision = data.CommentID, event.Resource.Revision
		change.Removed, change.Deleted = data.RemovedMemberIDs, event.Type == "work_item.comment_deleted"
	default:
		return agentbiz.WorkItemEvent{}, nil
	}
	if direct {
		change.TriggeredBy = subject.MemberID()
	}
	return change, nil
}

func memberDifference(ids, exclude []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(exclude, id) })
}
