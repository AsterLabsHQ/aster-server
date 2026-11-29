package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type RecordLinkCandidateQuery struct {
	ViewID   string
	SourceID string
	Search   string
	Limit    int
	Cursor   string
}

type RecordLinkCandidate struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type RecordLinkCandidatePage struct {
	Items          []RecordLinkCandidate `json:"items"`
	ConfigRevision int64                 `json:"configRevision"`
	NextCursor     string                `json:"nextCursor,omitempty"`
	SourceID       string                `json:"sourceId"`
	FormID         string                `json:"formId"`
	AnchorRevision int64                 `json:"anchorRevision"`
}

type recordLinkCandidateRow struct {
	RecordLinkCandidate
	createdAt time.Time
}

func (s *Store) ListRecordLinkCandidates(ctx context.Context, actor Principal, projectID, recordID string, input RecordLinkCandidateQuery) (RecordLinkCandidatePage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	input.Search = strings.TrimSpace(input.Search)
	if !ValidWorkItemID(recordID) || input.ViewID == "" || !validRelatedViewSource(input.ViewID, input.SourceID) ||
		!utf8.ValidString(input.Search) || utf8.RuneCountInString(input.Search) > 200 || strings.ContainsRune(input.Search, 0) {
		return RecordLinkCandidatePage{}, invalid("invalid_record_link_candidate_query", "请选择有效的工作项与关联视图，搜索词最多 200 字")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	defer tx.Rollback()
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return RecordLinkCandidatePage{}, err
		}
	}
	if revision == 0 {
		return RecordLinkCandidatePage{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	if err := access.checkRecordVisibility(ctx, recordID, true); err != nil {
		return RecordLinkCandidatePage{}, err
	}
	view, err := resolveRecordLinkView(ctx, access, recordID, revision, input.ViewID, input.SourceID)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	link := RecordLinkQueryInput{ViewID: input.ViewID, SourceID: input.SourceID, RelationID: view.source.RelationID, Direction: view.source.Direction}
	scope := recordQueryChecksum([]byte(strings.Join([]string{
		"link-candidates", recordLinkQueryScope(actor, projectID, recordID, link),
		view.formID, strconv.FormatInt(view.anchorRevision, 10), input.Search,
	}, "\x00")))
	order := recordQueryOrderFor(recordQueryCreatedDesc, SavedView{})
	position, err := decodeRecordQueryCursor(input.Cursor, scope, revision, 0, nil, order)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	rows, err := queryRecordLinkCandidates(ctx, access, recordID, view, input.Search, position, limit+1)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	page := RecordLinkCandidatePage{Items: make([]RecordLinkCandidate, 0, min(len(rows), limit)),
		ConfigRevision: revision, SourceID: input.SourceID, FormID: view.formID, AnchorRevision: view.anchorRevision}
	for _, row := range rows[:min(len(rows), limit)] {
		page.Items = append(page.Items, row.RecordLinkCandidate)
	}
	if len(rows) > limit {
		last := rows[limit-1]
		page.NextCursor, err = encodeRecordQueryCursor(scope, revision, 0, nil, order,
			recordQueryRow{RecordQueryItem: RecordQueryItem{ID: last.ID, CreatedAt: last.createdAt}})
		if err != nil {
			return RecordLinkCandidatePage{}, err
		}
	}
	return page, tx.Commit()
}

func queryRecordLinkCandidates(ctx context.Context, access recordAccess, anchorID string, view *recordLinkView, search string,
	position recordQueryPosition, limit int) ([]recordLinkCandidateRow, error) {
	peerType, classifiedRecord := "definition.target_type_id", "r"
	sourceID, targetID := "$5", "r.id"
	if view.source.Direction == recordLinkInbound {
		peerType, classifiedRecord = "definition.source_type_id", "anchor"
		sourceID, targetID = "r.id", "$5"
	}
	args := []any{access.actor.TenantID, access.projectID, access.memberID(), access.admin, anchorID, view.source.RelationID, limit}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	predicates, err := view.filterPredicate(bind)
	if err != nil {
		return nil, err
	}
	if search != "" {
		predicates += " AND strpos(lower(r.title), lower(" + bind(search) + "::text)) > 0"
	}
	if position.At != nil {
		predicates += " AND (r.created_at, r.id) < (" + bind(*position.At) + "::timestamptz, " + bind(position.ID) + "::uuid)"
	}
	return queryRows(ctx, access.tx, func(row scanner) (recordLinkCandidateRow, error) {
		var candidate recordLinkCandidateRow
		err := row.Scan(&candidate.ID, &candidate.Title, &candidate.createdAt)
		return candidate, err
	}, `SELECT r.id, r.title, r.created_at
		FROM relation_defs definition
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.id) = (definition.tenant_id, definition.project_id, $5::uuid)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id) = (definition.tenant_id, definition.project_id, `+peerType+`)
		WHERE (definition.tenant_id, definition.project_id, definition.id) = ($1, $2, $6)
		AND r.id <> $5 AND r.archived_at IS NULL AND `+recordVisibilitySQL("r", "$3", "$4")+`
		AND (definition.target_field_id IS NULL OR (
			`+classifiedRecord+`.attributes->definition.target_field_id = to_jsonb(definition.target_option_id)
			AND ($4::boolean OR EXISTS (SELECT 1 FROM field_defs selector
				WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(`+classifiedRecord+`.tenant_id, `+classifiedRecord+`.project_id, `+classifiedRecord+`.type_id, definition.target_field_id)
				AND `+recordFieldReadableSQL(classifiedRecord, "selector", "$3", "$4")+`))))
		AND NOT EXISTS (SELECT 1 FROM record_links l WHERE (l.tenant_id, l.project_id, l.relation_id, l.source_id, l.target_id) =
			(definition.tenant_id, definition.project_id, definition.id, `+sourceID+`, `+targetID+`))`+predicates+`
		ORDER BY r.created_at DESC, r.id DESC LIMIT $7`, args...)
}
