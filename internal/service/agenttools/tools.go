package agenttools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

const (
	toolMyWork  = "my_work"
	defaultPage = 20
	maxPage     = 50
)

var (
	readTool   = mcp.Tool{Name: agentbiz.ToolReadRecord, Description: "Read one work item: status, fields with their current values and options, and the latest comments.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	searchTool = mcp.Tool{Name: agentbiz.ToolSearchRecords, Description: "Find work items of a project by words in the title or by display code.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	myWorkTool = mcp.Tool{Name: toolMyWork, Description: "List the open work items that wait for the member, the earliest due date first.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	noteTool   = mcp.Tool{Name: agentbiz.ToolAddComment, Description: "Add a comment to a work item. It cannot mention anybody."}
	patchTool  = mcp.Tool{Name: agentbiz.ToolPatchRecord, Description: "Change the title or field values of a work item. It does not change status, assignees, schedule or files. The revision must be the one of the latest record_read."}
	askTool    = mcp.Tool{Name: agentbiz.ToolAskHuman, Description: "Ask the person who started this run a question. This ends the current attempt: stop working after a success. The run continues with the answer."}
)

type pageInput struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"nextCursor of the previous page"`
	Limit  int    `json:"limit,omitempty" jsonschema:"items per page, 1 to 50, 20 by default"`
}

func (p pageInput) limit() (int, error) {
	if p.Limit < 0 || p.Limit > maxPage {
		return 0, errs.Invalid("invalid_limit", "每页数量须为 1 至 50")
	}
	if p.Limit == 0 {
		return defaultPage, nil
	}
	return p.Limit, nil
}

type searchInput struct {
	Search      string `json:"search,omitempty" jsonschema:"words in the title"`
	DisplayCode string `json:"displayCode,omitempty" jsonschema:"exact display code such as BUG-12"`
	pageInput
}

type memberSearchInput struct {
	ProjectID string `json:"projectId"`
	searchInput
}

type target struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type runReadInput struct {
	RecordID string `json:"recordId,omitempty" jsonschema:"an item of the same project. The item of this run by default"`
}

type commentInput struct {
	Body string `json:"body" jsonschema:"Markdown text, at most 16000 bytes"`
}

type memberCommentInput struct {
	target
	commentInput
}

type patchInput struct {
	Revision string                     `json:"revision" jsonschema:"revision of the latest record_read"`
	Title    *string                    `json:"title,omitempty"`
	Values   map[string]json.RawMessage `json:"values,omitempty" jsonschema:"new values by field ID. null clears a field"`
}

type memberPatchInput struct {
	target
	patchInput
}

type askInput struct {
	Question string `json:"question"`
}

type commentOutput struct {
	CommentID string `json:"commentId"`
}

type patchOutput struct {
	Revision workitembiz.WorkItemRevision `json:"revision"`
}

type askOutput struct {
	Status string `json:"status"`
	Stop   bool   `json:"stop"`
}

func (t target) check() error {
	if !validate.ConfigIdentifier(t.ProjectID) || !platformid.IsValidUUIDv7(t.RecordID) {
		return errs.Invalid("invalid_record", "请提供有效的项目和工作项标识")
	}
	return nil
}

func (h *Handler) memberTools(ctx context.Context, actor workitembiz.Actor) *mcp.Server {
	server := h.newServer()
	addTool(ctx, h, server, actor.RequestID, readTool, func(ctx context.Context, in target) (any, error) {
		if err := in.check(); err != nil {
			return nil, err
		}
		return h.readRecord(ctx, actor, in.ProjectID, in.RecordID)
	})
	addTool(ctx, h, server, actor.RequestID, searchTool, func(ctx context.Context, in memberSearchInput) (any, error) {
		return h.search(ctx, actor, in.ProjectID, in.searchInput)
	})
	addTool(ctx, h, server, actor.RequestID, myWorkTool, func(ctx context.Context, in pageInput) (any, error) {
		return h.myWork(ctx, actor, in)
	})
	addTool(ctx, h, server, actor.RequestID, noteTool, func(ctx context.Context, in memberCommentInput) (any, error) {
		if err := in.check(); err != nil {
			return nil, err
		}
		comment, err := h.items.CreateRecordComment(ctx, actor, in.ProjectID, in.RecordID, workitembiz.CreateRecordCommentInput{Body: in.Body}, "")
		return commentOutput{comment.ID}, err
	})
	addTool(ctx, h, server, actor.RequestID, patchTool, func(ctx context.Context, in memberPatchInput) (any, error) {
		if err := in.check(); err != nil {
			return nil, err
		}
		record, err := h.items.UpdateWorkItem(ctx, actor, in.ProjectID, in.RecordID, workitembiz.UpdateWorkItemInput{
			Title: in.Title, Values: in.Values, Revision: workitembiz.WorkItemRevision(in.Revision),
		})
		return patchOutput{record.WorkItemRevision}, err
	})
	return server
}

func (h *Handler) runTools(ctx context.Context, scope agentbiz.RunScope, token, requestID string) (*mcp.Server, error) {
	subject := scope.Subject
	agent, err := memberActor(subject.TenantID(), subject.MemberID(), requestID)
	if err != nil {
		return nil, err
	}
	human, err := memberActor(subject.TenantID(), subject.RepresentedMemberID(), requestID)
	if err != nil {
		return nil, err
	}
	project := subject.ProjectID()
	run := workitembiz.AgentRun{TenantID: subject.TenantID(), Token: token, RequestID: requestID}
	server := h.newServer()
	if scope.Allows(agentbiz.ToolReadRecord) {
		addTool(ctx, h, server, requestID, readTool, func(ctx context.Context, in runReadInput) (any, error) {
			if in.RecordID == "" {
				in.RecordID = scope.RecordID
			}
			if err := (target{project, in.RecordID}).check(); err != nil {
				return nil, err
			}
			mine, err := h.readRecord(ctx, agent, project, in.RecordID)
			if err != nil {
				return nil, err
			}
			theirs, err := h.readRecord(ctx, human, project, in.RecordID)
			if err != nil {
				return nil, err
			}
			return mine.sharedWith(theirs), nil
		})
	}
	if scope.Allows(agentbiz.ToolSearchRecords) {
		addTool(ctx, h, server, requestID, searchTool, func(ctx context.Context, in searchInput) (any, error) {
			page, err := h.search(ctx, agent, project, in)
			if err != nil {
				return nil, err
			}
			return h.visibleTo(ctx, human, project, page)
		})
	}
	if scope.Allows(agentbiz.ToolAddComment) {
		addTool(ctx, h, server, requestID, noteTool, func(ctx context.Context, in commentInput) (any, error) {
			comment, err := h.items.CommentAsAgent(ctx, run, in.Body, contentKey(in.Body))
			return commentOutput{comment.ID}, err
		})
	}
	if scope.Allows(agentbiz.ToolPatchRecord) {
		addTool(ctx, h, server, requestID, patchTool, func(ctx context.Context, in patchInput) (any, error) {
			revision, err := h.items.UpdateAsAgent(ctx, run, workitembiz.AgentUpdateInput{
				Title: in.Title, Values: in.Values, Revision: workitembiz.WorkItemRevision(in.Revision),
			})
			return patchOutput{revision}, err
		})
	}
	if scope.Allows(agentbiz.ToolAskHuman) {
		addTool(ctx, h, server, requestID, askTool, func(ctx context.Context, in askInput) (any, error) {
			asked, err := h.agents.Ask(ctx, subject, token, contentKey(in.Question), project, subject.RunID(), agentbiz.AskInput{Question: in.Question})
			return askOutput{asked.Status, asked.Stop}, err
		})
	}
	return server, nil
}

func memberActor(tenantID, memberID, requestID string) (workitembiz.Actor, error) {
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	return workitembiz.Actor{Subject: subject, RequestID: requestID}, err
}

// A model cannot be trusted to keep a key for a retry. Within one run the same
// text is the same command.
func contentKey(text string) string {
	digest := sha256.Sum256([]byte(text))
	return "tool-" + hex.EncodeToString(digest[:])
}

func (h *Handler) search(ctx context.Context, actor workitembiz.Actor, projectID string, in searchInput) (searchOutput, error) {
	limit, err := in.limit()
	if err != nil {
		return searchOutput{}, err
	}
	if !validate.ConfigIdentifier(projectID) {
		return searchOutput{}, errs.Invalid("invalid_project", "请提供有效的项目标识")
	}
	noFields := []string{}
	page, err := h.query.QueryRecords(ctx, workitemquery.MemberCaller(actor.Subject), projectID, workitemquery.RecordQueryInput{
		Search: in.Search, DisplayCode: in.DisplayCode, FieldIDs: &noFields, Limit: limit, Cursor: in.Cursor,
	})
	if err != nil {
		return searchOutput{}, err
	}
	out := searchOutput{Items: make([]foundRecord, 0, len(page.Items)), NextCursor: page.NextCursor}
	for _, item := range page.Items {
		out.Items = append(out.Items, foundRecord{
			ProjectID: projectID, ID: item.ID, DisplayCode: item.DisplayCode, Title: item.Title,
			Status: status{item.Status, item.StatusName, item.StatusCategory}, AssigneeIDs: item.AssigneeIDs,
		})
	}
	return out, nil
}

// visibleTo removes what the other member cannot see. A page can become
// shorter than the limit.
func (h *Handler) visibleTo(ctx context.Context, actor workitembiz.Actor, projectID string, page searchOutput) (searchOutput, error) {
	if len(page.Items) == 0 {
		return page, nil
	}
	ids := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.ID)
	}
	allowed, err := h.items.RecordCapabilities(ctx, actor, projectID, ids)
	if err != nil {
		return searchOutput{}, err
	}
	visible := make(map[string]bool, len(ids))
	for _, item := range allowed.Items {
		visible[item.ID] = item.Code == ""
	}
	kept := searchOutput{Items: make([]foundRecord, 0, len(page.Items)), NextCursor: page.NextCursor}
	for _, item := range page.Items {
		if visible[item.ID] {
			kept.Items = append(kept.Items, item)
		}
	}
	return kept, nil
}

func (h *Handler) myWork(ctx context.Context, actor workitembiz.Actor, in pageInput) (searchOutput, error) {
	limit, err := in.limit()
	if err != nil {
		return searchOutput{}, err
	}
	page, err := h.items.MyWork(ctx, actor, workitembiz.MyWorkQuery{Limit: limit, Cursor: in.Cursor, ByDueDate: true})
	if err != nil {
		return searchOutput{}, err
	}
	out := searchOutput{Items: make([]foundRecord, 0, len(page.Items)), NextCursor: page.NextCursor}
	for _, item := range page.Items {
		out.Items = append(out.Items, foundRecord{
			ProjectID: item.Project.ID, ProjectName: item.Project.Name, ID: item.Record.ID, DisplayCode: item.Record.DisplayCode,
			Title: item.Record.Title, TypeName: item.TypeName, Status: status{item.Record.Status, item.StatusName, item.StatusCategory},
			DueDate: item.DueDate, AssigneeIDs: item.Record.AssigneeIDs,
		})
	}
	return out, nil
}
