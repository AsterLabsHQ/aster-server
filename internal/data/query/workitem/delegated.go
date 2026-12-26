package workitem

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type delegatedReader struct {
	tx     *platformdb.TxManager
	detail workitemtx.DetailReader
}

func NewDelegatedReader(tx *platformdb.TxManager, detail workitemtx.DetailReader) workitemquery.DelegatedReader {
	return &delegatedReader{tx: tx, detail: detail}
}

func delegatedMembers(tx *sql.Tx, caller workitemquery.DelegatedCaller, tool, permission string) (authz.Subject, authz.Subject, error) {
	subject := caller.Subject
	if _, err := authz.NewProjectContext(tx, subject, subject.TenantID(), subject.ProjectID(), permission); err != nil {
		return authz.Subject{}, authz.Subject{}, err
	}
	if !caller.Allows(tool) {
		return authz.Subject{}, authz.Subject{}, errs.Forbidden("agent_tool_forbidden", "本次执行不能使用此工具")
	}
	return caller.Members()
}

func delegatedSearchScope(subject authz.Subject, search, code string) (string, error) {
	raw, err := json.Marshal([]string{
		"agent_run.record_search", subject.TenantID(), subject.ProjectID(), subject.MemberID(),
		subject.RepresentedMemberID(), subject.RunID(), strconv.Itoa(subject.Attempt()), search, code,
	})
	if err != nil {
		return "", err
	}
	return recordQueryChecksum(raw), nil
}

func (s *delegatedReader) SearchAsAgent(ctx context.Context, caller workitemquery.DelegatedCaller, input workitemquery.DelegatedSearch) (workitemquery.RecordQueryPage, error) {
	query := workitemquery.RecordQueryInput{Search: input.Search, DisplayCode: input.DisplayCode, Cursor: input.Cursor, Limit: input.Limit}
	if err := normalizeRecordQuery(&query); err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	var page workitemquery.RecordQueryPage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		agent, human, err := delegatedMembers(tx, caller, agentbiz.ToolSearchRecords, "agent_run.record_search")
		if err != nil {
			return err
		}
		tenant, project := caller.Subject.TenantID(), caller.Subject.ProjectID()
		executor, revision, err := authorizeProjectRead(ctx, tx, workitemquery.MemberCaller(agent), project)
		if err != nil {
			return err
		}
		represented, _, err := authorizeProjectRead(ctx, tx, workitemquery.MemberCaller(human), project)
		if err != nil {
			return err
		}
		scope, err := delegatedSearchScope(caller.Subject, query.Search, query.DisplayCode)
		if err != nil {
			return err
		}
		order := recordQueryOrder{sort: workitemquery.RecordQueryCreatedDesc}
		position, err := decodeRecordQueryCursor(query.Cursor, scope, revision, "", nil, order)
		if err != nil {
			return err
		}
		prefix, number, _ := validate.ParseRecordDisplayCode(query.DisplayCode)
		// Assignments inherit the audience of the parent row.
		rows, err := tx.QueryContext(ctx, `SELECT r.id, r.title, r.status, r.created_at, `+sqlRecordDisplayCode+`, `+sqlRecordAssigneesAgg+`
			FROM records r
			WHERE (r.tenant_id,r.project_id)=($1,$2)
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`
				AND ($7::text='' OR strpos(lower(r.title),lower($7))>0)
				AND ($8::text='' OR (r.record_number=$9::bigint AND r.number_series_id=(
					SELECT series.id FROM project_record_number_series series
					WHERE (series.tenant_id,series.project_id,series.prefix)=($1,$2,$8))))
				AND ($10::timestamptz IS NULL OR (r.created_at,r.id)<($10,NULLIF($11,'')::uuid))
			ORDER BY r.created_at DESC,r.id DESC LIMIT $12`,
			tenant, project, agent.MemberID(), executor.admin, human.MemberID(), represented.admin,
			query.Search, prefix, number, position.At, position.ID, query.Limit+1)
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (workitemquery.RecordQueryItem, error) {
			var item workitemquery.RecordQueryItem
			var assignees []byte
			if err := row.Scan(&item.ID, &item.Title, &item.Status, &item.CreatedAt, &item.DisplayCode, &assignees); err != nil {
				return item, err
			}
			item.CreatedAt = item.CreatedAt.UTC()
			if err := json.Unmarshal(assignees, &item.AssigneeIDs); err != nil {
				return item, err
			}
			return item, nil
		})
		if err != nil {
			return err
		}
		page.ConfigRevision = revision
		if len(items) > query.Limit {
			items = items[:query.Limit]
			last := recordQueryRow{RecordQueryItem: items[len(items)-1]}
			page.NextCursor, err = encodeRecordQueryCursor(scope, revision, "", nil, order, last)
			if err != nil {
				return err
			}
		}
		projects, ids := make([]string, len(items)), make([]string, len(items))
		for i := range items {
			projects[i], ids[i] = project, items[i].ID
		}
		details, err := queryviews.ReadRowDetailsTx(ctx, tx, tenant, projects, ids)
		if err != nil {
			return err
		}
		for i, detail := range details {
			items[i].StatusName, items[i].StatusCategory = detail.StatusName, detail.StatusCategory
		}
		page.Items = items
		return nil
	})
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	return page, nil
}

func (s *delegatedReader) RecordAsAgent(ctx context.Context, caller workitemquery.DelegatedCaller, recordID string, commentLimit int) (workitemquery.DelegatedRecord, error) {
	if commentLimit < 1 || commentLimit > 100 {
		return workitemquery.DelegatedRecord{}, errs.Invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	var out workitemquery.DelegatedRecord
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		agent, human, err := delegatedMembers(tx, caller, agentbiz.ToolReadRecord, "agent_run.record_read")
		if err != nil {
			return err
		}
		tenant, project := caller.Subject.TenantID(), caller.Subject.ProjectID()
		mine, fields, err := s.detail(ctx, tx, agent, project, recordID)
		if err != nil {
			return err
		}
		theirs, otherFields, err := s.detail(ctx, tx, human, project, recordID)
		if err != nil {
			return err
		}
		out = sharedDetail(mine, fields, theirs, otherFields)

		// Both readers must see the parent before any comments count toward the limit.
		for _, member := range []authz.Subject{agent, human} {
			if _, err := authz.NewProjectContext(tx, member, tenant, project, "comment.read"); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id::text,COALESCE(author_member_id,''),body,created_at
			FROM record_comments WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND deleted_at IS NULL
			ORDER BY created_at DESC,record_comments.id DESC LIMIT $4`, tenant, project, recordID, commentLimit+1)
		if err != nil {
			return err
		}
		comments, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (workitemmodel.RecordComment, error) {
			var comment workitemmodel.RecordComment
			err := row.Scan(&comment.ID, &comment.AuthorMemberID, &comment.Body, &comment.CreatedAt)
			comment.CreatedAt = comment.CreatedAt.UTC()
			return comment, err
		})
		if err != nil {
			return err
		}
		out.MoreComments = len(comments) > commentLimit
		out.Comments = comments[:min(commentLimit, len(comments))]
		return nil
	})
	if err != nil {
		return workitemquery.DelegatedRecord{}, err
	}
	return out, nil
}

func sharedDetail(mine workitemmodel.Record, fields []workitemmodel.RecordFormField, theirs workitemmodel.Record, otherFields []workitemmodel.RecordFormField) workitemquery.DelegatedRecord {
	// The write command checks the agent's revision.
	out := workitemquery.DelegatedRecord{Item: workitemmodel.Record{
		ID: mine.ID, DisplayCode: mine.DisplayCode, Title: mine.Title, TypeID: mine.TypeID,
		Status: mine.Status, Workflow: mine.Workflow, WorkItemRevision: mine.WorkItemRevision,
		Values: make(map[string]json.RawMessage),
	}}
	if theirs.Schedule != nil {
		out.Item.Schedule = mine.Schedule
	}
	for _, id := range mine.AssigneeIDs {
		if slices.Contains(theirs.AssigneeIDs, id) {
			out.Item.AssigneeIDs = append(out.Item.AssigneeIDs, id)
		}
	}
	other := indexBy(otherFields, func(field workitemmodel.RecordFormField) string { return field.ID })
	for _, field := range fields {
		match, ok := other[field.ID]
		if !ok {
			continue
		}
		// Each member can have a different detail form and off-form conditions.
		field.ReadOnly = !field.Writable(mine.Values) || !match.Writable(theirs.Values)
		out.Fields = append(out.Fields, field)
		// Rollups may differ when only one reader can see a contributing row.
		if value := mine.Values[field.ID]; value != nil && bytes.Equal(value, theirs.Values[field.ID]) {
			out.Item.Values[field.ID] = value
		}
	}
	return out
}
