package agenttools

import (
	"context"
	"encoding/json"
	"time"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	recordComments   = 20
	maxFieldOptions  = 200
	attachmentsField = "attachment"
)

type status struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Category string `json:"category,omitempty"`
}

type foundRecord struct {
	ProjectID   string   `json:"projectId"`
	ProjectName string   `json:"projectName,omitempty"`
	ID          string   `json:"id"`
	DisplayCode string   `json:"displayCode,omitempty"`
	Title       string   `json:"title"`
	TypeName    string   `json:"typeName,omitempty"`
	Status      status   `json:"status"`
	DueDate     string   `json:"dueDate,omitempty"`
	AssigneeIDs []string `json:"assigneeIds,omitempty"`
}

type searchOutput struct {
	Items      []foundRecord `json:"items"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

type option struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Disabled bool   `json:"disabled,omitempty"`
	ParentID string `json:"parentId,omitempty"`
}

type field struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Kind     string          `json:"kind"`
	ReadOnly bool            `json:"readOnly,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
	Options  []option        `json:"options,omitempty"`
}

type comment struct {
	ID             string    `json:"id"`
	AuthorMemberID string    `json:"authorMemberId,omitempty"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"createdAt"`
}

type record struct {
	ProjectID   string                       `json:"projectId"`
	ID          string                       `json:"id"`
	DisplayCode string                       `json:"displayCode,omitempty"`
	Title       string                       `json:"title"`
	TypeID      string                       `json:"typeId"`
	Status      status                       `json:"status"`
	Revision    workitembiz.WorkItemRevision `json:"revision"`
	Archived    bool                         `json:"archived,omitempty"`
	AssigneeIDs []string                     `json:"assigneeIds,omitempty"`
	Schedule    *workitemmodel.Schedule      `json:"schedule,omitempty"`
	Fields      []field                      `json:"fields"`
	// Newest first.
	Comments     []comment `json:"comments"`
	MoreComments bool      `json:"moreComments,omitempty"`
}

func (h *Handler) readRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) (record, error) {
	item, err := h.items.Record(ctx, actor, projectID, recordID)
	if err != nil {
		return record{}, err
	}
	form, err := h.items.RecordDetailForm(ctx, actor, projectID, recordID)
	if err != nil {
		return record{}, err
	}
	for i, field := range form.Fields {
		form.Fields[i].ReadOnly = !field.Writable(form.ConditionValues)
	}
	comments, err := h.items.RecordComments(ctx, actor, projectID, recordID, workitembiz.RecordPageQuery{Limit: recordComments})
	if err != nil {
		return record{}, err
	}
	return recordOutput(projectID, item, form.Fields, comments.Items, comments.NextCursor != ""), nil
}

func recordOutput(projectID string, item workitemmodel.Record, fields []workitemmodel.RecordFormField, comments []workitemmodel.RecordComment, more bool) record {
	out := record{
		ProjectID: projectID, ID: item.ID, DisplayCode: item.DisplayCode, Title: item.Title, TypeID: item.TypeID,
		Status: status{ID: item.Status}, Revision: item.WorkItemRevision, Archived: item.ArchivedAt != nil, AssigneeIDs: item.AssigneeIDs, Schedule: item.Schedule,
		Fields: make([]field, 0, len(fields)), Comments: make([]comment, 0, len(comments)), MoreComments: more,
	}
	if item.Workflow != nil {
		for _, state := range item.Workflow.Statuses {
			if state.ID == item.Status {
				out.Status.Name, out.Status.Category = state.Name, state.Category
			}
		}
	}
	for _, definition := range fields {
		// The values of files are upload references, which no tool can use.
		shown := field{ID: definition.ID, Name: definition.Name, Kind: definition.Kind, ReadOnly: definition.ReadOnly || definition.Kind == attachmentsField, Value: item.Values[definition.ID]}
		for _, choice := range definition.Options[:min(len(definition.Options), maxFieldOptions)] {
			shown.Options = append(shown.Options, option{
				ID: choice.ID, Name: choice.Label, Disabled: choice.Disabled, ParentID: choice.ParentID,
			})
		}
		out.Fields = append(out.Fields, shown)
	}
	for _, item := range comments {
		// The flat tool response cannot represent a deleted thread root.
		if item.Deleted {
			continue
		}
		out.Comments = append(out.Comments, comment{item.ID, item.AuthorMemberID, item.Body, item.CreatedAt})
	}
	return out
}
