package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

// ReadToolTx runs inside the transaction that authenticated the attempt and
// locked both memberships and the project. Never accept project/actor selectors
// from tool arguments. Each query projects data and applies both audiences in
// one statement, including on subsequent pages.
func (s *Service) ReadToolTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, in workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error) {
	var empty workitemkit.ToolReadResult
	if subject.Kind() != authz.AgentDelegated {
		return empty, toolReadDenied()
	}
	access := toolReadAccess{tx: tx, subject: subject}
	for _, id := range []string{subject.MemberID(), subject.RepresentedMemberID()} {
		member, err := authz.NewMemberSubject(subject.TenantID(), id)
		if err != nil {
			return empty, err
		}
		actor := Actor{Subject: member}
		reader, err := authorizeRecordRead(ctx, tx, actor, subject.ProjectID())
		if errs.HasCode(err, "project_not_found") {
			return empty, toolReadDenied()
		}
		if err != nil {
			return empty, err
		}
		if id == subject.MemberID() {
			access.agentAdmin = reader.admin
		} else {
			access.humanAdmin = reader.admin
		}
		switch in.Tool {
		case "record_read":
			// work_item_field.read is a child permission. Both actors'
			// FieldReadable predicates are part of the value projection.
		case "comment_read":
			_, err = recordAuthorizationContext(tx, actor, subject.ProjectID(), "comment.read")
		case "record_search":
			_, err = authz.NewTenantContext(tx, member, subject.TenantID(), "global_search.query")
		default:
			return empty, toolReadDenied()
		}
		if err != nil {
			return empty, err
		}
	}
	if in.Tool != "record_search" && !ValidWorkItemID(in.RecordID) {
		return empty, invalid("invalid_identifier", "工作项标识无效")
	}
	if in.Tool == "record_read" {
		item, err := access.record(ctx, in.RecordID, in.Fields)
		if err != nil {
			return empty, err
		}
		return workitemkit.ToolReadResult{Record: &item}, nil
	}

	if in.Limit < 1 || in.Limit > 50 {
		return empty, invalid("invalid_limit", "每页数量须为 1 至 50")
	}
	scope := recordQueryChecksum([]byte(strings.Join([]string{subject.TenantID(), subject.ProjectID(),
		subject.RunID(), subject.MemberID(), subject.RepresentedMemberID(), in.Tool, in.RecordID, in.Query}, "\x00")))
	pos, err := decodeRecordHistoryPosition(in.Cursor, scope)
	if err != nil {
		return empty, err
	}
	pos.Scope = scope
	if in.Tool == "record_search" {
		return access.search(ctx, in, pos)
	}
	return access.comments(ctx, in, pos)
}

func toolReadDenied() error {
	return forbidden("access_revoked", "没有权限读取请求的内容")
}

type toolReadAccess struct {
	tx                     *sql.Tx
	subject                authz.Subject
	agentAdmin, humanAdmin bool
}

const toolRecordHeader = `r.id,r.type_id,r.title,r.status,r.record_header_generation,` + recordDisplayCodeSQL

func (a toolReadAccess) record(ctx context.Context, recordID string, fields []string) (workitemkit.ToolRecord, error) {
	var item workitemkit.ToolRecord
	var values, clocks []byte
	var allowed bool
	// Only current, plain fields may leave the service. Never project raw
	// attributes, retired fields, file bindings or computed/related content.
	s := a.subject
	err := a.tx.QueryRowContext(ctx, `SELECT `+toolRecordHeader+`,visible.vals,visible.clocks,visible.allowed
		FROM records r CROSS JOIN LATERAL (
			SELECT COALESCE(jsonb_object_agg(f.id,r.attributes->f.id)
				FILTER (WHERE r.attributes ? f.id AND (COALESCE(cardinality($8::text[]),0)=0 OR f.id=ANY($8))), '{}') AS vals,
				COALESCE(jsonb_object_agg(f.id,COALESCE(c.generation,0)), '{}') AS clocks,
				count(*) FILTER (WHERE f.id=ANY($8))=COALESCE(cardinality($8),0) AS allowed
			FROM field_defs f
			LEFT JOIN record_field_clocks c ON (c.tenant_id,c.project_id,c.record_id,c.field_id)
				=(r.tenant_id,r.project_id,r.id,f.id)
			WHERE (f.tenant_id,f.project_id,f.type_id)=(r.tenant_id,r.project_id,r.type_id)
				AND f.kind IN ('text','rich_text','number','boolean','date','date_range','percentage','tags','select','multi_select')
				AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("f"), authzsql.Param(3), authzsql.Param(4))+`
				AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("f"), authzsql.Param(5), authzsql.Param(6))+`
		) visible
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$7) AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active),
		s.TenantID(), s.ProjectID(), s.MemberID(), a.agentAdmin, s.RepresentedMemberID(), a.humanAdmin, recordID, fields).
		Scan(&item.RecordID, &item.TypeID, &item.Title, &item.Status, &item.HeaderRevision, &item.DisplayCode, &values, &clocks, &allowed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !allowed {
		return workitemkit.ToolRecord{}, toolReadDenied()
	}
	if err != nil {
		return workitemkit.ToolRecord{}, err
	}
	if err := json.Unmarshal(values, &item.Values); err != nil {
		return workitemkit.ToolRecord{}, err
	}
	// Do not hash either actor's standalone revision. It can change when a
	// field invisible to the other actor changes. Bind the shared clocks to
	// this delegation, independent of the requested subset of ordinary fields.
	raw, err := json.Marshal(struct {
		Domain, Tenant, Project, Record, Run, Agent, Human string
		Header                                             int64
		Fields                                             json.RawMessage
	}{"agent-work-item-v1", s.TenantID(), s.ProjectID(), recordID, s.RunID(), s.MemberID(), s.RepresentedMemberID(),
		item.HeaderRevision, clocks})
	if err != nil {
		return workitemkit.ToolRecord{}, err
	}
	digest := sha256.Sum256(raw)
	item.WorkItemRevision = hex.EncodeToString(digest[:])
	return item, nil
}

// Search the visible header only. A hit, page boundary or next cursor must
// never depend on values or snippets from an inaccessible document.
func (a toolReadAccess) search(ctx context.Context, in workitemkit.ToolReadInput, pos recordHistoryPosition) (workitemkit.ToolReadResult, error) {
	var result workitemkit.ToolReadResult
	if pos.ID != "" && !ValidWorkItemID(pos.ID) {
		return result, invalid("invalid_cursor", "检索分页标识无效")
	}
	s := a.subject
	rows, err := a.tx.QueryContext(ctx, `SELECT `+toolRecordHeader+`,r.created_at
		FROM records r WHERE (r.tenant_id,r.project_id)=($1,$2)
			AND ($7::timestamptz IS NULL OR (r.created_at,r.id)<($7,NULLIF($8,'')::uuid))
			AND (strpos(lower(r.title),lower($9))>0 OR strpos(lower(`+recordDisplayCodeSQL+`),lower($9))>0)
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`
		ORDER BY r.created_at DESC,r.id DESC LIMIT $10`,
		s.TenantID(), s.ProjectID(), s.MemberID(), a.agentAdmin, s.RepresentedMemberID(), a.humanAdmin,
		pos.At, pos.ID, in.Query, in.Limit+1)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Records) == in.Limit {
			result.NextCursor, err = toolPageCursor(pos)
			if err != nil {
				return workitemkit.ToolReadResult{}, err
			}
			break
		}
		var item workitemkit.ToolRecord
		var created time.Time
		if err := rows.Scan(&item.RecordID, &item.TypeID, &item.Title, &item.Status,
			&item.HeaderRevision, &item.DisplayCode, &created); err != nil {
			return workitemkit.ToolReadResult{}, err
		}
		result.Records = append(result.Records, item)
		pos.At, pos.ID = &created, item.RecordID
	}
	return result, rows.Err()
}

func (a toolReadAccess) comments(ctx context.Context, in workitemkit.ToolReadInput, pos recordHistoryPosition) (workitemkit.ToolReadResult, error) {
	var result workitemkit.ToolReadResult
	if pos.ID != "" && !ValidRecordCommentID(pos.ID) {
		return result, invalid("invalid_cursor", "评论分页标识无效")
	}
	s := a.subject
	// The left join distinguishes an empty page on a readable parent from
	// loss of access. Never return author identities, mention lists or tombstones.
	rows, err := a.tx.QueryContext(ctx, `SELECT c.id::text,c.body,c.revision,c.created_at
		FROM records r LEFT JOIN LATERAL (
			SELECT id,body,revision,created_at FROM record_comments
			WHERE (tenant_id,project_id,record_id)=(r.tenant_id,r.project_id,r.id)
				AND deleted_at IS NULL
				AND ($8::timestamptz IS NULL OR (created_at,id)<($8,NULLIF($9,'')::uuid))
			ORDER BY created_at DESC,id DESC LIMIT $10
		) c ON true
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$7) AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`
		ORDER BY c.created_at DESC,c.id DESC`,
		s.TenantID(), s.ProjectID(), s.MemberID(), a.agentAdmin, s.RepresentedMemberID(), a.humanAdmin,
		in.RecordID, pos.At, pos.ID, in.Limit+1)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	visible := false
	for rows.Next() {
		visible = true
		if len(result.Comments) == in.Limit {
			result.NextCursor, err = toolPageCursor(pos)
			if err != nil {
				return workitemkit.ToolReadResult{}, err
			}
			break
		}
		var id, body sql.NullString
		var revision sql.NullInt64
		var created sql.NullTime
		if err := rows.Scan(&id, &body, &revision, &created); err != nil {
			return workitemkit.ToolReadResult{}, err
		}
		if id.Valid {
			result.Comments = append(result.Comments, workitemkit.ToolComment{
				CommentID: id.String, Body: body.String, Revision: revision.Int64,
			})
			pos.At, pos.ID = &created.Time, id.String
		}
	}
	if err := rows.Err(); err != nil {
		return workitemkit.ToolReadResult{}, err
	}
	if !visible {
		return workitemkit.ToolReadResult{}, toolReadDenied()
	}
	return result, nil
}

func toolPageCursor(pos recordHistoryPosition) (string, error) {
	raw, err := json.Marshal(pos)
	return base64.RawURLEncoding.EncodeToString(raw), err
}
