package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
)

type RecordLinkCandidateQuery struct {
	ViewID     string
	SourceID   string
	Search     string
	Adjustable bool
	Limit      int
	Cursor     string
}

type RecordLinkCandidate struct {
	ID                 string `json:"id"`
	Title              string `json:"title"`
	RequiresAdjustment bool   `json:"requiresAdjustment,omitempty"`
}

type RecordLinkCandidatePage struct {
	Items                     []RecordLinkCandidate `json:"items"`
	ConfigRevision            int64                 `json:"configRevision"`
	NextCursor                string                `json:"nextCursor,omitempty"`
	SourceID                  string                `json:"sourceId"`
	FormID                    string                `json:"formId"`
	AnchorRevision            WorkItemRevision      `json:"anchorRevision"`
	AdjustmentSearchAvailable bool                  `json:"adjustmentSearchAvailable"`
}

type recordLinkCandidateRow struct {
	RecordLinkCandidate
	createdAt        time.Time
	matchesView      bool
	selectorFieldID  string
	selectorOptionID string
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
	if input.Adjustable && input.Search == "" {
		return RecordLinkCandidatePage{}, invalid("invalid_search", "搜索可调整工作项时须填写搜索词")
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
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Active); err != nil {
		return RecordLinkCandidatePage{}, err
	}
	configured, err := findConfiguredDetailLinkView(ctx, access, recordID, revision, input.ViewID)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	source, err := configured.source(input.SourceID)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	view, err := projectConfiguredLocalLinkView(configured, source)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	var filter relatedViewCandidateFilter
	if hasRelatedViewWriteFilter(configured.definition) {
		record, err := loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return RecordLinkCandidatePage{}, err
		}
		anchor := crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: revision}
		filter, err = loadRelatedViewCandidateFilter(ctx, anchor, configured, input.SourceID)
		if err != nil {
			return RecordLinkCandidatePage{}, err
		}
	}
	link := RecordLinkQueryInput{ViewID: input.ViewID, SourceID: input.SourceID, RelationID: view.source.RelationID, Direction: view.source.Direction}
	scopeParts := []string{
		"link-candidates", recordLinkQueryScope(actor, projectID, recordID, link),
		view.formID, string(view.anchorRevision), input.Search,
	}
	if view.anchorOperandState != "" {
		scopeParts = append(scopeParts, view.anchorOperandState)
	}
	available := relatedViewAdjustmentSearchAvailable(view.source.Filter, nil, view.fields)
	scanLimit := limit
	if input.Adjustable {
		scopeParts = append(scopeParts, "adjustable")
		scanLimit = relatedViewAdjustableScanLimit
	}
	filterActive := filter.active()
	if filterActive && !input.Adjustable {
		scanLimit = max(limit, relatedViewAdjustableScanLimit)
	}
	scope := filter.cursorScope(recordQueryChecksum([]byte(strings.Join(scopeParts, "\x00"))))
	order := recordQueryOrderFor(recordQueryCreatedDesc, SavedView{})
	position, err := decodeRecordQueryCursor(input.Cursor, scope, revision, "", nil, order)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	if input.Adjustable && !available {
		return RecordLinkCandidatePage{}, unsupportedRelatedViewAdjustment()
	}
	rows, err := queryRecordLinkCandidates(ctx, access, recordID, view, input.Search, position, scanLimit+1, input.Adjustable)
	if err != nil {
		return RecordLinkCandidatePage{}, err
	}
	page := RecordLinkCandidatePage{Items: make([]RecordLinkCandidate, 0, min(len(rows), limit)),
		ConfigRevision: revision, SourceID: input.SourceID, FormID: view.formID, AnchorRevision: view.anchorRevision, AdjustmentSearchAvailable: available}
	var prospective []relatedViewProspectiveCandidate
	var eligibleIndexes []int
	evaluated := 0
	for i, row := range rows[:min(len(rows), scanLimit)] {
		evaluated++
		if input.Adjustable {
			err := requireDeliverableLinkPublication(ctx, access, revision, view.link(recordID, row.ID))
			if skipRelatedViewAdjustmentCandidate(err) {
				continue
			}
			if err != nil {
				return RecordLinkCandidatePage{}, err
			}
		}
		var patch []byte
		if !row.matchesView {
			item, adjustable, err := planLocalLinkCandidateAdjustment(ctx, access, revision, view, row)
			if err != nil {
				return RecordLinkCandidatePage{}, err
			}
			if !adjustable {
				continue
			}
			row.RequiresAdjustment = true
			if filterActive {
				patch, err = relatedViewAdjustmentPatch(item)
				if err != nil {
					return RecordLinkCandidatePage{}, err
				}
			}
		}
		if filterActive {
			rows[i].RequiresAdjustment = row.RequiresAdjustment
			prospective = append(prospective, relatedViewProspectiveCandidate{
				target: RelatedViewAttachTarget{ProjectID: projectID, RecordID: row.ID}, patch: patch,
			})
			eligibleIndexes = append(eligibleIndexes, i)
			continue
		}
		page.Items = append(page.Items, row.RecordLinkCandidate)
		if len(page.Items) == limit {
			break
		}
	}
	if len(prospective) != 0 {
		matches, err := filter.match(ctx, prospective)
		if err != nil {
			return RecordLinkCandidatePage{}, err
		}
		for i, candidate := range prospective {
			if !matches[candidate.target] {
				continue
			}
			index := eligibleIndexes[i]
			page.Items = append(page.Items, rows[index].RecordLinkCandidate)
			if len(page.Items) == limit {
				evaluated = index + 1
				break
			}
		}
	}
	// The last evaluated raw row can differ from the last returned candidate.
	// The lookahead row remains eligible for the next page even if this one is empty.
	if evaluated < len(rows) {
		last := rows[evaluated-1]
		page.NextCursor, err = encodeRecordQueryCursor(scope, revision, "", nil, order,
			recordQueryRow{RecordQueryItem: RecordQueryItem{ID: last.ID, CreatedAt: last.createdAt}})
		if err != nil {
			return RecordLinkCandidatePage{}, err
		}
	}
	return page, tx.Commit()
}

func planLocalLinkCandidateAdjustment(ctx context.Context, access recordAccess, revision int64,
	view *recordLinkView, row recordLinkCandidateRow) (RelatedViewAttachPreviewItem, bool, error) {
	item, err := planRelatedViewFieldAdjustments(ctx, access, revision, row.ID, view.source.Filter, nil, true)
	if err != nil {
		if skipRelatedViewAdjustmentCandidate(err) {
			return RelatedViewAttachPreviewItem{}, false, nil
		}
		return RelatedViewAttachPreviewItem{}, false, err
	}
	if view.source.Direction == recordLinkOutbound && row.selectorFieldID != "" {
		for _, change := range item.Changes {
			if change.FieldID == row.selectorFieldID {
				var option string
				if json.Unmarshal(change.After, &option) != nil || option != row.selectorOptionID {
					return RelatedViewAttachPreviewItem{}, false, nil
				}
			}
		}
	}
	matches, err := relatedViewProspectiveFilterMatches(ctx, access, item, view, nil)
	return item, matches, err
}

func queryRecordLinkCandidates(ctx context.Context, access recordAccess, anchorID string, view *recordLinkView, search string,
	position recordQueryPosition, limit int, adjustable bool) ([]recordLinkCandidateRow, error) {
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
	predicates, err := view.fieldFilterPredicateWithReadAccess(bind, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4)))
	if err != nil {
		return nil, err
	}
	matchesView := "TRUE"
	if adjustable && predicates != "" {
		matchesView = "COALESCE((" + strings.TrimPrefix(predicates, " AND ") + "), FALSE)"
		predicates = ""
	}
	// Workflow eligibility is a base constraint. Adjustments may only change fields.
	predicates += view.workflowPredicate(bind)
	if search != "" {
		predicates += " AND strpos(lower(r.title), lower(" + bind(search) + "::text)) > 0"
	}
	if position.At != nil {
		predicates += " AND (r.created_at, r.id) < (" + bind(*position.At) + "::timestamptz, " + bind(position.ID) + "::uuid)"
	}
	return queryRows(ctx, access.tx, func(row scanner) (recordLinkCandidateRow, error) {
		var candidate recordLinkCandidateRow
		err := row.Scan(&candidate.ID, &candidate.Title, &candidate.createdAt, &candidate.matchesView,
			&candidate.selectorFieldID, &candidate.selectorOptionID)
		return candidate, err
	}, `SELECT r.id, r.title, r.created_at, `+matchesView+`,
			COALESCE(definition.target_field_id, ''), COALESCE(definition.target_option_id, '')
		FROM relation_defs definition
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.id) = (definition.tenant_id, definition.project_id, $5::uuid)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id) = (definition.tenant_id, definition.project_id, `+peerType+`)
		WHERE (definition.tenant_id, definition.project_id, definition.id) = ($1, $2, $6)
		AND r.id <> $5 AND r.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		AND (definition.target_field_id IS NULL OR (
			`+classifiedRecord+`.attributes->definition.target_field_id = to_jsonb(definition.target_option_id)
			AND ($4::boolean OR EXISTS (SELECT 1 FROM field_defs selector
				WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
					(`+classifiedRecord+`.tenant_id, `+classifiedRecord+`.project_id, `+classifiedRecord+`.type_id, definition.target_field_id)
				AND `+authzsql.FieldReadable(authzsql.Table(classifiedRecord), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))+`))))
		AND NOT EXISTS (SELECT 1 FROM record_links l WHERE (l.tenant_id, l.project_id, l.relation_id, l.source_id, l.target_id) =
			(definition.tenant_id, definition.project_id, definition.id, `+sourceID+`, `+targetID+`))`+predicates+`
		ORDER BY r.created_at DESC, r.id DESC LIMIT $7`, args...)
}
