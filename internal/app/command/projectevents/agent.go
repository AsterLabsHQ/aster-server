package projectevents

import (
	"errors"
	"slices"

	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/events"
)

// agentChange reads the private event paired with the audit entry. Only
// direct member actions can initiate work. Removing a source always withdraws
// authority, even when an application or a background operation removed it.
func agentChange(subject authz.Subject, input events.ProjectEventWrite, event events.ProjectEvent) (agent.WorkItemEvent, error) {
	change := agent.WorkItemEvent{
		TenantID: event.TenantID, ProjectID: event.ProjectID, RecordID: event.Resource.ID, EventID: event.EventID,
	}
	direct := subject.Kind() == authz.Member && subject.TenantID() == event.TenantID &&
		event.Actor == (events.ProjectEventActor{Kind: "member", MemberID: subject.MemberID()}) &&
		input.CausedByAutomationRunID == "" && input.CausedByAutomationProjectID == ""
	switch event.Type {
	case "work_item.created", events.RecordAssigneesChangedEvent:
		change.Kind = "assignment"
		var previous, current []string
		switch data := event.Data.(type) {
		case map[string]any:
			var beforeOK, afterOK bool
			previous, beforeOK = data["previousAssigneeIds"].([]string)
			current, afterOK = data["assigneeIds"].([]string)
			if !afterOK || (event.Type == events.RecordAssigneesChangedEvent && !beforeOK) {
				return agent.WorkItemEvent{}, errors.New("invalid work item assignee lists")
			}
			if data["origin"] != nil || data["importId"] != nil {
				direct = false
			}
		case map[string][]string:
			// Project membership cleanup can only remove assignments.
			direct = false
			previous, current = data["previousAssigneeIds"], data["assigneeIds"]
		default:
			return agent.WorkItemEvent{}, errors.New("invalid work item assignment event")
		}
		change.Removed = memberDifference(previous, current)
		if direct {
			change.Added = memberDifference(current, previous)
		}
	case events.RecordCommentMentionedEvent:
		data, ok := event.Data.(workitemcontract.RecordCommentMentionEventData)
		if !ok {
			return agent.WorkItemEvent{}, errors.New("invalid work item mention event")
		}
		change.Kind, change.CommentID, change.CommentRevision = "mention", data.CommentID, data.CommentRevision
		if direct {
			change.Added = slices.Clone(data.MentionMemberIDs)
		}
	case "work_item.comment_updated", "work_item.comment_deleted":
		data, ok := event.Data.(workitemcontract.RecordCommentEventData)
		if !ok || data.CommentID != event.Resource.ID {
			return agent.WorkItemEvent{}, errors.New("invalid work item comment change event")
		}
		change.Kind, change.RecordID = "mention", data.RecordID
		change.CommentID, change.CommentRevision = data.CommentID, event.Resource.Revision
		change.Removed, change.Deleted = data.RemovedMemberIDs, event.Type == "work_item.comment_deleted"
	default:
		return agent.WorkItemEvent{}, nil
	}
	if direct {
		change.TriggeredBy = subject.MemberID()
	}
	return change, nil
}

func memberDifference(ids, exclude []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(exclude, id) })
}
