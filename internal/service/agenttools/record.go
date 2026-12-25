package agenttools

import (
	"context"
	"encoding/json"
	"slices"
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
	comments, err := h.items.RecordComments(ctx, actor, projectID, recordID, workitembiz.RecordPageQuery{Limit: recordComments})
	if err != nil {
		return record{}, err
	}
	out := record{
		ProjectID: projectID, ID: item.ID, DisplayCode: item.DisplayCode, Title: item.Title, TypeID: item.TypeID,
		Status: status{ID: item.Status}, Revision: item.WorkItemRevision, AssigneeIDs: item.AssigneeIDs, Schedule: item.Schedule,
		Fields: make([]field, 0, len(form.Fields)), Comments: make([]comment, 0, len(comments.Items)), MoreComments: comments.NextCursor != "",
	}
	if item.Workflow != nil {
		for _, state := range item.Workflow.Statuses {
			if state.ID == item.Status {
				out.Status.Name, out.Status.Category = state.Name, state.Category
			}
		}
	}
	for _, definition := range form.Fields {
		// The values of files are upload references, which no tool can use.
		shown := field{ID: definition.ID, Name: definition.Name, Kind: definition.Kind, ReadOnly: definition.ReadOnly || definition.Kind == attachmentsField, Value: item.Values[definition.ID]}
		for _, choice := range definition.Options[:min(len(definition.Options), maxFieldOptions)] {
			shown.Options = append(shown.Options, option{
				ID: choice.ID, Name: choice.Label, Disabled: choice.Disabled, ParentID: choice.ParentID,
			})
		}
		out.Fields = append(out.Fields, shown)
	}
	for _, item := range comments.Items {
		out.Comments = append(out.Comments, comment{item.ID, item.AuthorMemberID, item.Body, item.CreatedAt})
	}
	return out, nil
}

// sharedWith keeps what the other reader sees too. The revision stays the one
// of the first reader, who makes the change.
func (r record) sharedWith(other record) record {
	r.Fields = slices.Collect(func(yield func(field) bool) {
		for _, mine := range r.Fields {
			at := slices.IndexFunc(other.Fields, func(theirs field) bool { return theirs.ID == mine.ID })
			if at < 0 {
				continue
			}
			mine.ReadOnly = mine.ReadOnly || other.Fields[at].ReadOnly
			if other.Fields[at].Value == nil {
				mine.Value = nil
			}
			if !yield(mine) {
				return
			}
		}
	})
	r.AssigneeIDs = slices.DeleteFunc(slices.Clone(r.AssigneeIDs), func(id string) bool { return !slices.Contains(other.AssigneeIDs, id) })
	r.Comments = slices.DeleteFunc(slices.Clone(r.Comments), func(mine comment) bool {
		return !slices.ContainsFunc(other.Comments, func(theirs comment) bool { return theirs.ID == mine.ID })
	})
	if other.Schedule == nil {
		r.Schedule = nil
	}
	return r
}
