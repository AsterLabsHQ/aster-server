package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type recordLinkCandidateRow struct {
	RecordLinkCandidate
	createdAt        time.Time
	matchesView      bool
	selectorFieldID  string
	selectorOptionID string
}

func (s *Service) ListRecordLinkCandidates(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.RecordLinkCandidateQuery) (workitembiz.RecordLinkCandidatePage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return workitembiz.RecordLinkCandidatePage{}, err
	}
	input.Search = strings.TrimSpace(input.Search)
	if !workitembiz.ValidWorkItemID(recordID) || input.ViewID == "" || !validRelatedViewSource(input.ViewID, input.SourceID) ||
		!utf8.ValidString(input.Search) || utf8.RuneCountInString(input.Search) > 200 || strings.ContainsRune(input.Search, 0) {
		return workitembiz.RecordLinkCandidatePage{}, invalid("invalid_record_link_candidate_query", "请选择有效的工作项与关联视图，搜索词最多 200 字")
	}
	if input.Adjustable && input.Search == "" {
		return workitembiz.RecordLinkCandidatePage{}, invalid("invalid_search", "搜索可调整工作项时须填写搜索词")
	}
	var page workitembiz.RecordLinkCandidatePage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
				return err
			}
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.checkRecordVisibility(ctx, recordID, authzsql.Active); err != nil {
			return err
		}
		configured, err := findConfiguredDetailLinkView(ctx, access, recordID, revision, input.ViewID, false)
		if err != nil {
			return err
		}
		source, err := configured.source(input.SourceID)
		if err != nil {
			return err
		}
		view, err := projectConfiguredLocalLinkView(configured, source)
		if err != nil {
			return err
		}
		var filter relatedViewCandidateFilter
		if hasRelatedViewWriteFilter(configured.definition) {
			record, err := loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID(), projectID, recordID, false)
			if err != nil {
				return err
			}
			anchor := crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: revision}
			filter, err = loadRelatedViewCandidateFilter(ctx, anchor, configured, input.SourceID)
			if err != nil {
				return err
			}
		}
		link := workitembiz.RecordLinkQueryInput{ViewID: input.ViewID, SourceID: input.SourceID, RelationID: view.source.RelationID, Direction: view.source.Direction}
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
		position, err := decodeRecordCandidateCursor(input.Cursor, scope, revision)
		if err != nil {
			return err
		}
		if input.Adjustable && !available {
			return unsupportedRelatedViewAdjustment()
		}
		rows, err := queryRecordLinkCandidates(ctx, access, recordID, view, input.Search, position, scanLimit+1, input.Adjustable)
		if err != nil {
			return err
		}
		page = workitembiz.RecordLinkCandidatePage{
			Items:                     make([]RecordLinkCandidate, 0, min(len(rows), limit)),
			ConfigRevision:            revision,
			SourceID:                  input.SourceID,
			FormID:                    view.formID,
			AnchorRevision:            view.anchorRevision,
			AdjustmentSearchAvailable: available,
		}
		var prospective []relatedViewProspectiveCandidate
		var eligibleIndexes []int
		evaluated := 0
		for i, row := range rows[:min(len(rows), scanLimit)] {
			evaluated++
			if input.Adjustable {
				err := s.requireDeliverableLinkPublication(ctx, access, revision, view.link(recordID, row.ID))
				if skipRelatedViewAdjustmentCandidate(err) {
					continue
				}
				if err != nil {
					return err
				}
			}
			var patch []byte
			if !row.matchesView {
				item, adjustable, err := s.planLocalLinkCandidateAdjustment(ctx, access, revision, view, row)
				if err != nil {
					return err
				}
				if !adjustable {
					continue
				}
				row.RequiresAdjustment = true
				if filterActive {
					patch, err = relatedViewAdjustmentPatch(item)
					if err != nil {
						return err
					}
				}
			}
			if filterActive {
				rows[i].RequiresAdjustment = row.RequiresAdjustment
				prospective = append(prospective, relatedViewProspectiveCandidate{
					target: workitembiz.RelatedViewAttachTarget{ProjectID: projectID, RecordID: row.ID}, patch: patch,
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
				return err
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
			page.NextCursor, err = encodeRecordCandidateCursor(scope, revision, last.ID, last.createdAt)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordLinkCandidatePage{}, err
	}
	return page, nil
}

func (s *Service) planLocalLinkCandidateAdjustment(ctx context.Context, access recordAccess, revision int64,
	view *recordLinkView, row recordLinkCandidateRow) (RelatedViewAttachPreviewItem, bool, error) {
	item, err := s.planRelatedViewFieldAdjustments(ctx, access, revision, row.ID, view.source.Filter, nil, true)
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
	filterJSON, err := compileLocalFilterNodes(view.source.Filter, view.fields)
	if err != nil {
		return nil, err
	}
	var posAt, posID any
	if position.At != nil {
		posAt, posID = *position.At, position.ID
	}
	args := []any{
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin, anchorID, view.source.RelationID, limit,
		view.source.WorkflowIDs, filterJSON, search, posAt, posID, adjustable,
	}
	rowVis := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	selReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))
	selReadAnchor := authzsql.FieldReadable(authzsql.Table("anchor"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))

	filterEval := `(` + sqlLocalFilterInlinePrefix + `$9::jsonb` + sqlLocalFilterInlineMid1 + filterRead + sqlLocalFilterInlineSuffix + `)`
	commonTail := ` AND (COALESCE(cardinality($8::text[]), 0) = 0 OR r.flow_key = ANY($8::text[]))
		AND ($13::boolean OR $9::jsonb IS NULL OR ` + filterEval + `)
		AND ($10::text = '' OR strpos(lower(r.title), lower($10::text)) > 0)
		AND ($11::timestamptz IS NULL OR (r.created_at, r.id) < ($11::timestamptz, $12::uuid))
		ORDER BY r.created_at DESC, r.id DESC LIMIT $7`
	matchesExpr := `CASE WHEN $13::boolean AND $9::jsonb IS NOT NULL THEN COALESCE(` + filterEval + `, FALSE) ELSE TRUE END`

	var (
		rows *sql.Rows
		qErr error
	)
	if view.source.Direction == recordLinkInbound {
		rows, qErr = access.tx.QueryContext(ctx, `SELECT r.id, r.title, r.created_at, `+matchesExpr+`,
				COALESCE(definition.target_field_id, ''), COALESCE(definition.target_option_id, '')
			FROM relation_defs definition
			JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.id) = (definition.tenant_id, definition.project_id, $5::uuid)
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id) = (definition.tenant_id, definition.project_id, definition.source_type_id)
			WHERE (definition.tenant_id, definition.project_id, definition.id) = ($1, $2, $6)
			AND r.id <> $5 AND r.archived_at IS NULL AND `+rowVis+`
			AND (definition.target_field_id IS NULL OR (
				anchor.attributes->definition.target_field_id = to_jsonb(definition.target_option_id)
				AND ($4::boolean OR EXISTS (SELECT 1 FROM field_defs selector
					WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
						(anchor.tenant_id, anchor.project_id, anchor.type_id, definition.target_field_id)
					AND `+selReadAnchor+`))))
			AND NOT EXISTS (SELECT 1 FROM record_links l WHERE (l.tenant_id, l.project_id, l.relation_id, l.source_id, l.target_id) =
				(definition.tenant_id, definition.project_id, definition.id, r.id, $5))`+commonTail, args...)
	} else {
		rows, qErr = access.tx.QueryContext(ctx, `SELECT r.id, r.title, r.created_at, `+matchesExpr+`,
				COALESCE(definition.target_field_id, ''), COALESCE(definition.target_option_id, '')
			FROM relation_defs definition
			JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.id) = (definition.tenant_id, definition.project_id, $5::uuid)
			JOIN records r ON (r.tenant_id, r.project_id, r.type_id) = (definition.tenant_id, definition.project_id, definition.target_type_id)
			WHERE (definition.tenant_id, definition.project_id, definition.id) = ($1, $2, $6)
			AND r.id <> $5 AND r.archived_at IS NULL AND `+rowVis+`
			AND (definition.target_field_id IS NULL OR (
				r.attributes->definition.target_field_id = to_jsonb(definition.target_option_id)
				AND ($4::boolean OR EXISTS (SELECT 1 FROM field_defs selector
					WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
						(r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
					AND `+selReadR+`))))
			AND NOT EXISTS (SELECT 1 FROM record_links l WHERE (l.tenant_id, l.project_id, l.relation_id, l.source_id, l.target_id) =
				(definition.tenant_id, definition.project_id, definition.id, $5, r.id))`+commonTail, args...)
	}
	return scanRows(rows, qErr, func(row scanner) (recordLinkCandidateRow, error) {
		var candidate recordLinkCandidateRow
		err := row.Scan(&candidate.ID, &candidate.Title, &candidate.createdAt, &candidate.matchesView,
			&candidate.selectorFieldID, &candidate.selectorOptionID)
		return candidate, err
	})
}

type relatedViewProspectiveCandidate struct {
	target workitembiz.RelatedViewAttachTarget
	patch  []byte
}

type relatedViewCandidateFilter struct {
	anchor     crossSpaceLinkReadAnchor
	view       configuredDetailLinkView
	sourceID   string
	operations *RecordRelatedViewOperations
	sources    []detailRelatedSource
	stamp      string
}

func loadRelatedViewCandidateFilter(ctx context.Context, anchor crossSpaceLinkReadAnchor, view configuredDetailLinkView, sourceID string) (relatedViewCandidateFilter, error) {
	if !hasRelatedViewWriteFilter(view.definition) {
		return relatedViewCandidateFilter{}, nil
	}
	settings, err := readRecordRelatedViewSettings(ctx, anchor, view)
	if err != nil {
		return relatedViewCandidateFilter{}, err
	}
	filter := relatedViewCandidateFilter{anchor: anchor, view: view, sourceID: sourceID, stamp: strconv.FormatInt(settings.Revision, 10)}
	operations := effectiveRecordRelatedViewOperations(settings, view.definition)
	if operations == nil || operations.Filter == nil {
		return filter, nil
	}
	filter.operations = operations
	sources, graph, err := resolveDetailRelatedSources(ctx, anchor, view)
	if err != nil {
		return relatedViewCandidateFilter{}, err
	}
	filter.sources = sources
	filter.stamp += "\x00" + graph
	return filter, nil
}

func (filter relatedViewCandidateFilter) active() bool {
	return filter.operations != nil
}

func (filter relatedViewCandidateFilter) cursorScope(base string) string {
	if filter.stamp == "" {
		return base
	}
	return recordQueryChecksum([]byte(base + "\x00shared-filter\x00" + filter.stamp))
}

func (filter relatedViewCandidateFilter) match(ctx context.Context, items []relatedViewProspectiveCandidate) (map[workitembiz.RelatedViewAttachTarget]bool, error) {
	matched := make(map[workitembiz.RelatedViewAttachTarget]bool, len(items))
	if len(items) == 0 {
		return matched, nil
	}
	if !filter.active() {
		for _, item := range items {
			matched[item.target] = true
		}
		return matched, nil
	}
	index := slices.IndexFunc(filter.sources, func(source detailRelatedSource) bool { return source.id == filter.sourceID })
	if index == -1 {
		return matched, nil
	}
	rows, err := matchProspectiveRelatedViewCandidatesStatic(ctx, filter.anchor, filter.sources, filter.sources[index],
		filter.view.definition.Columns, *filter.operations, items)
	if err != nil {
		return nil, err
	}
	for _, key := range rows {
		matched[key] = true
	}
	return matched, nil
}
