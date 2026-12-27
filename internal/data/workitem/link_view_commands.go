package workitem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const relatedViewAdjustableScanLimit = 50

var errLocalRelatedViewAttachPreviewComplete = errors.New("local related view attach preview complete")

func (s *Service) CreateRecordLinkFromView(ctx context.Context, actor workitembiz.Actor, projectID, anchorID string, input workitembiz.CreateRecordLinkFromViewInput) (workitembiz.Link, error) {
	guard := workitembiz.RecordLinkViewAttachGuard{ViewID: input.ViewID, SourceID: input.SourceID, ExpectedConfigRevision: input.ExpectedConfigRevision,
		ExpectedFormID: input.ExpectedFormID, ExpectedAnchorRevision: input.ExpectedAnchorRevision}
	links, err := s.BatchCreateRecordLinksFromView(ctx, actor, projectID, anchorID, guard, []string{input.RecordID})
	if err != nil {
		return workitembiz.Link{}, err
	}
	return links[0], nil
}

func (s *Service) BatchCreateRecordLinksFromView(ctx context.Context, actor workitembiz.Actor, projectID, anchorID string,
	guard workitembiz.RecordLinkViewAttachGuard, recordIDs []string) ([]workitembiz.Link, error) {
	if err := validateRecordLinkViewAttachRequest(anchorID, guard, recordIDs); err != nil {
		return nil, err
	}
	links := make([]workitembiz.Link, len(recordIDs))
	err := s.writeProject(ctx, actor, projectID, applicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, view, err := loadRecordLinkViewAttach(ctx, tx, actor, projectID, anchorID, revision, guard)
		if err != nil {
			return err
		}
		// All targets use the selected relation. Check permissions before any new
		// link can change record visibility for another target in the selection.
		checked := make([]workitemmodel.LinkEvent, len(links))
		for i, recordID := range recordIDs {
			if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
				return err
			}
			link := view.link(anchorID, recordID)
			checked[i], err = validateLinkDefinition(ctx, access, link, true)
			if err != nil {
				return err
			}
			if err := requireRecordLinkViewMatch(ctx, access, view, recordID); err != nil {
				return err
			}
			if err := s.requireDeliverableLinkPublication(ctx, access, revision, link); err != nil {
				return err
			}
			links[i] = link
		}
		for _, link := range checked {
			if err := s.insertRecordLinkWithEvent(ctx, access, link); err != nil {
				return err
			}
		}
		return requireLocalRelatedViewWriteFilter(ctx, access, anchorID, revision, guard.ViewID, recordIDs)
	})
	if err != nil {
		return nil, err
	}
	return links, nil
}

func (s *Service) LocalRelatedViewCreateOptions(ctx context.Context, actor workitembiz.Actor, projectID, recordID, viewID, sourceID string) (workitembiz.RecordLinkViewCreateOptions, error) {
	if !workitembiz.ValidWorkItemID(recordID) || viewID == "" || !validRelatedViewSource(viewID, sourceID) {
		return workitembiz.RecordLinkViewCreateOptions{}, invalid("invalid_record_link_view", "请选择有效的工作项和关联视图来源")
	}
	var options workitembiz.RecordLinkViewCreateOptions
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if actor.IsApplication() {
			if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
				return err
			}
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.checkRecordVisibility(ctx, recordID, authzsql.Active); err != nil {
			return err
		}
		view, err := resolveRecordLinkView(ctx, access, recordID, revision, viewID, sourceID, false)
		if err != nil {
			return err
		}
		if err := access.loadCreatableRecordType(ctx, view.counterpartTypeID, false); err != nil {
			return err
		}
		kind, err := configuredProjectType(view.config, view.counterpartTypeID)
		if err != nil {
			return err
		}
		workflowsByID := indexBy(view.config.Workflows, func(workflow configmodel.ProjectWorkflow) string { return workflow.ID })
		direction := "forward"
		if view.source.Direction == recordLinkOutbound {
			direction = "reverse"
		}
		options = workitembiz.RecordLinkViewCreateOptions{
			TypeID:                 kind.ID,
			Workflows:              make([]RecordFormWorkflow, 0, len(kind.WorkflowIDs)),
			ExpectedConfigRevision: revision,
			InitialLink: CreateRecordInitialLink{
				RelationID: view.source.RelationID, Direction: direction, RecordID: recordID,
				ViewID: viewID, SourceID: sourceID, ExpectedFormID: view.formID, ExpectedAnchorRevision: view.anchorRevision,
			},
		}
		allowed := view.source.WorkflowIDs
		for _, id := range kind.WorkflowIDs {
			workflow := workflowsByID[id]
			if len(allowed) > 0 && !slices.Contains(allowed, workflow.ID) {
				continue
			}
			options.Workflows = append(options.Workflows, RecordFormWorkflow{ID: workflow.ID, Name: workflow.Name})
			if workflow.ID == kind.DefaultWorkflowID {
				options.DefaultWorkflowID = workflow.ID
			}
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordLinkViewCreateOptions{}, err
	}
	return options, nil
}

func (s *Service) PreviewLocalRelatedViewAttach(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	guard workitembiz.RecordLinkViewAttachGuard, recordIDs []string) (workitembiz.RelatedViewAttachPreview, error) {
	preview, _, err := s.runLocalRelatedViewAttach(ctx, actor, projectID, recordID, guard, recordIDs, "")
	return preview, err
}

func (s *Service) ConfirmLocalRelatedViewAttach(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	guard workitembiz.RecordLinkViewAttachGuard, recordIDs []string, previewHash string) ([]workitembiz.Link, error) {
	if len(previewHash) != sha256.Size*2 {
		return nil, staleRelatedViewAttachPreview()
	}
	_, links, err := s.runLocalRelatedViewAttach(ctx, actor, projectID, recordID, guard, recordIDs, previewHash)
	return links, err
}

func (s *Service) runLocalRelatedViewAttach(ctx context.Context, actor workitembiz.Actor, projectID, anchorID string,
	guard workitembiz.RecordLinkViewAttachGuard, recordIDs []string, previewHash string) (workitembiz.RelatedViewAttachPreview, []workitembiz.Link, error) {
	if err := validateRecordLinkViewAttachRequest(anchorID, guard, recordIDs); err != nil {
		return workitembiz.RelatedViewAttachPreview{}, nil, err
	}
	preview := workitembiz.RelatedViewAttachPreview{Items: make([]RelatedViewAttachPreviewItem, len(recordIDs))}
	links := make([]workitembiz.Link, len(recordIDs))
	err := s.writeProject(ctx, actor, projectID, applicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, view, err := loadRecordLinkViewAttach(ctx, tx, actor, projectID, anchorID, revision, guard)
		if err != nil {
			return err
		}
		// Resolve the plan against the original records so a prior edit or link
		// cannot grant a later target's permissions in the same command.
		for i, recordID := range recordIDs {
			links[i] = view.link(anchorID, recordID)
			if _, err := s.authorizeLocalRelatedViewAttach(ctx, access, revision, recordID, links[i]); err != nil {
				return err
			}
			matches, err := recordLinkViewMatches(ctx, access, view, recordID)
			if err != nil {
				return err
			}
			preview.Items[i], err = s.planRelatedViewFieldAdjustments(ctx, access, revision, recordID, view.source.Filter, nil, !matches)
			if err != nil {
				return err
			}
		}
		preview.PreviewHash = relatedViewAttachPreviewHash(actor, projectID, anchorID, guard, preview.Items)
		if previewHash != "" && previewHash != preview.PreviewHash {
			return staleRelatedViewAttachPreview()
		}
		for _, item := range preview.Items {
			if err := s.writeRelatedViewFieldAdjustments(ctx, access, item, false); err != nil {
				return err
			}
		}
		checked := make([]workitemmodel.LinkEvent, len(links))
		for i, recordID := range recordIDs {
			checked[i], err = s.authorizeLocalRelatedViewAttach(ctx, access, revision, recordID, links[i])
			if err != nil {
				return err
			}
			if err := requireRecordLinkViewMatch(ctx, access, view, recordID); err != nil {
				return err
			}
		}
		for _, link := range checked {
			if err := s.insertRecordLinkWithEvent(ctx, access, link); err != nil {
				return err
			}
		}
		if err := requireLocalRelatedViewWriteFilter(ctx, access, anchorID, revision, guard.ViewID, recordIDs); err != nil {
			return err
		}
		if previewHash == "" {
			return errLocalRelatedViewAttachPreviewComplete
		}
		return nil
	})
	if errors.Is(err, errLocalRelatedViewAttachPreviewComplete) {
		return preview, nil, nil
	}
	if err != nil {
		return workitembiz.RelatedViewAttachPreview{}, nil, err
	}
	return preview, links, nil
}

func (s *Service) authorizeLocalRelatedViewAttach(ctx context.Context, access recordAccess, revision int64, recordID string, link workitembiz.Link) (workitemmodel.LinkEvent, error) {
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return workitemmodel.LinkEvent{}, err
	}
	checked, err := validateLinkDefinition(ctx, access, link, true)
	if err != nil {
		return workitemmodel.LinkEvent{}, err
	}
	if err := s.requireDeliverableLinkPublication(ctx, access, revision, link); err != nil {
		return workitemmodel.LinkEvent{}, err
	}
	return checked, nil
}

func validateRecordLinkViewAttachRequest(anchorID string, guard workitembiz.RecordLinkViewAttachGuard, recordIDs []string) error {
	if !workitembiz.ValidWorkItemID(anchorID) || len(recordIDs) == 0 || !validRecordIDs(recordIDs, workitembiz.MaxRelatedViewAttachTargets) ||
		slices.Contains(recordIDs, anchorID) || guard.ViewID == "" || !validRelatedViewSource(guard.ViewID, guard.SourceID) ||
		!validRecordLinkAnchorGuard(guard.ExpectedFormID, guard.ExpectedAnchorRevision) {
		return invalid("invalid_record_link_view", "请选择关联视图和另一条工作项")
	}
	if guard.ExpectedConfigRevision < 1 {
		return invalid("invalid_revision", "预期配置修订号须为正整数")
	}
	return nil
}

func loadRecordLinkViewAttach(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, anchorID string,
	revision int64, guard workitembiz.RecordLinkViewAttachGuard) (recordAccess, *recordLinkView, error) {
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
			return recordAccess{}, nil, err
		}
	}
	if guard.ExpectedConfigRevision != revision {
		return recordAccess{}, nil, conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
	}
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return recordAccess{}, nil, err
	}
	if err := access.requireRecordVisibility(ctx, anchorID, true); err != nil {
		return recordAccess{}, nil, err
	}
	view, err := resolveRecordLinkView(ctx, access, anchorID, revision, guard.ViewID, guard.SourceID, false)
	if err != nil {
		return recordAccess{}, nil, err
	}
	if err := view.checkAnchorGuard(guard.ExpectedFormID, guard.ExpectedAnchorRevision); err != nil {
		return recordAccess{}, nil, err
	}
	return access, view, nil
}

func (view *recordLinkView) link(anchorID, recordID string) workitembiz.Link {
	direction := "forward"
	if view.source.Direction == recordLinkInbound {
		direction = "reverse"
	}
	return directedInitialLink(view.source.RelationID, direction, anchorID, recordID)
}

func validRecordLinkAnchorGuard(formID string, anchorRevision workitembiz.WorkItemRevision) bool {
	return workitembiz.ConfigIdentifier.MatchString(formID) && anchorRevision.Valid()
}

func (view *recordLinkView) checkAnchorGuard(formID string, anchorRevision workitembiz.WorkItemRevision) error {
	if view.formID != formID || view.anchorRevision != anchorRevision {
		return conflict("stale_record_link_view", "工作项或详情表单已更新，请重新打开关联视图")
	}
	return nil
}

func requireRecordLinkViewMatch(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) error {
	matches, err := recordLinkViewMatches(ctx, access, view, recordID)
	if err == nil && !matches {
		return conflict("record_link_view_filter_mismatch", "工作项不符合此关联视图的筛选条件，或当前身份无权读取筛选字段")
	}
	return err
}

func recordLinkViewMatches(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) (bool, error) {
	if err := requireRecordLinkViewWorkflow(ctx, access, view, recordID); err != nil {
		return false, err
	}
	if view.source.Filter == nil {
		return true, nil
	}
	filterJSON, err := compileLocalFilterNodes(view.source.Filter, view.fields)
	if err != nil {
		return false, err
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5::uuid)
		AND $3::text IS NOT NULL AND $4::boolean IS NOT NULL
		AND (`+sqlLocalFilterInlinePrefix+`$6::jsonb`+sqlLocalFilterInlineMid1+
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))+
		sqlLocalFilterInlineSuffix+`))`,
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin, recordID, filterJSON).Scan(&matches)
	return matches, err
}

func requireRecordLinkViewWorkflow(ctx context.Context, access recordAccess, view *recordLinkView, recordID string) error {
	if len(view.source.WorkflowIDs) == 0 {
		return nil
	}
	var matches bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3::uuid)
		AND r.flow_key = ANY($4::text[]))`,
		access.actor.TenantID(), access.projectID, recordID, view.source.WorkflowIDs).Scan(&matches)
	if err == nil && !matches {
		return conflict("record_link_view_workflow_mismatch", "工作项的工作流不属于此关联来源的范围")
	}
	return err
}

func staleRelatedViewAttachPreview() error {
	return conflict("stale_related_view_attach_preview", "工作项、配置或字段变更预览已更新，请重新预览")
}

func unsupportedRelatedViewAdjustment() error {
	return conflict("related_view_adjustment_unsupported", "当前条件无法自动调整，请先手动编辑工作项后再关联")
}

func crossSpaceActorFor(actor workitembiz.Actor) crossspacemodel.Actor {
	return crossspacemodel.Actor{
		TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID,
		AppID: actor.ApplicationID(), InstallationID: actor.InstallationID(), TokenDigest: actor.Bearer.TokenDigest(),
	}
}

func relatedViewAttachPreviewHash(actor workitembiz.Actor, projectID, recordID string, guard any, items []RelatedViewAttachPreviewItem) string {
	return crossspacemodel.RelatedViewAttachPreviewHash(crossSpaceActorFor(actor), projectID, recordID, guard, items)
}

type relatedViewAdjustmentLeaf struct {
	field, kind, operator string
	value                 json.RawMessage
	labels                map[string]string
}

func localAdjustmentLeaves(filter *RecordQueryFilter, leaves *[]relatedViewAdjustmentLeaf) bool {
	if filter == nil {
		return true
	}
	if filter.Any != nil || filter.AnchorFieldID != "" {
		return false
	}
	if filter.All == nil {
		*leaves = append(*leaves, relatedViewAdjustmentLeaf{field: filter.FieldID, operator: filter.Operator, value: filter.Value})
	}
	for i := range filter.All {
		if !localAdjustmentLeaves(&filter.All[i], leaves) {
			return false
		}
	}
	return true
}

func portableAdjustmentLeaves(filter *crossspacemodel.CrossSpaceRelatedViewFilter, leaves *[]relatedViewAdjustmentLeaf) bool {
	if filter == nil {
		return true
	}
	if filter.Any != nil || filter.AnchorFieldID != "" {
		return false
	}
	if filter.All == nil {
		*leaves = append(*leaves, relatedViewAdjustmentLeaf{field: filter.BoundFieldID, labels: filter.BoundLabels, kind: filter.FieldKind, operator: filter.Operator, value: filter.Value})
	}
	for i := range filter.All {
		if !portableAdjustmentLeaves(&filter.All[i], leaves) {
			return false
		}
	}
	return true
}

func relatedViewAdjustmentSearchAvailable(local *RecordQueryFilter, portable *crossspacemodel.CrossSpaceRelatedViewFilter, localFields map[string]configmodel.Field) bool {
	var leaves []relatedViewAdjustmentLeaf
	if !localAdjustmentLeaves(local, &leaves) || !portableAdjustmentLeaves(portable, &leaves) {
		return false
	}
	for _, leaf := range leaves {
		switch leaf.operator {
		case "eq", "is_empty":
			return true
		case "contains":
			kind := leaf.kind
			if local != nil {
				kind = localFields[leaf.field].Kind
			}
			if kind == "multi_select" || kind == "tags" {
				return true
			}
		}
	}
	return false
}

func skipRelatedViewAdjustmentCandidate(err error) bool {
	var issue *errs.Error
	if !errors.As(err, &issue) {
		return false
	}
	switch issue.Status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict:
		return true
	default:
		return false
	}
}

func relatedViewAdjustmentPatch(item RelatedViewAttachPreviewItem) ([]byte, error) {
	values := make(map[string]json.RawMessage, len(item.Changes))
	for _, change := range item.Changes {
		values[change.FieldID] = change.After
	}
	return json.Marshal(values)
}

func relatedViewProspectiveFilterMatches(ctx context.Context, access recordAccess, item RelatedViewAttachPreviewItem,
	local *recordLinkView, portable *crossspacemodel.CrossSpaceRelatedViewFilter) (bool, error) {
	if (local == nil || local.source.Filter == nil) && portable == nil {
		return true, nil
	}
	patch, err := relatedViewAdjustmentPatch(item)
	if err != nil {
		return false, err
	}
	var workflowIDs []string
	var filterJSON any
	if local != nil {
		workflowIDs = local.source.WorkflowIDs
		filterJSON, err = compileLocalFilterNodes(local.source.Filter, local.fields)
		if err != nil {
			return false, err
		}
	}
	var portableJSON any
	if portable != nil {
		portableJSON, err = compilePortableFilterNodes(portable)
		if err != nil {
			return false, err
		}
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (
		SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.flow_key, `+
		`COALESCE((SELECT jsonb_object_agg(entry.key, entry.value)
		FROM jsonb_each(COALESCE(r.attributes, '{}'::jsonb) || $6::jsonb) AS entry(key, value)
		WHERE entry.value <> 'null'::jsonb), '{}'::jsonb)`+` AS attributes
		FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5::uuid)
			AND $3::text IS NOT NULL AND $4::boolean IS NOT NULL
			AND r.archived_at IS NULL AND r.deleted_at IS NULL
		) r WHERE TRUE
		AND (COALESCE(cardinality($7::text[]), 0) = 0 OR r.flow_key = ANY($7::text[]))
		AND ($8::jsonb IS NULL OR (`+sqlLocalFilterInlinePrefix+`$8::jsonb`+sqlLocalFilterInlineMid1+
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))+
		sqlLocalFilterInlineSuffix+`))
		AND ($9::jsonb IS NULL OR (`+sqlPortableFilterInlinePrefix+`$9::jsonb`+sqlPortableFilterInlineMid1+
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))+
		sqlPortableFilterInlineSuffix+`)))`,
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin, item.RecordID, string(patch),
		workflowIDs, filterJSON, portableJSON).Scan(&matches)
	return matches, err
}

func (s *Service) planRelatedViewFieldAdjustments(ctx context.Context, access recordAccess, revision int64, recordID string,
	local *RecordQueryFilter, portable *crossspacemodel.CrossSpaceRelatedViewFilter, needsAdjustment bool) (RelatedViewAttachPreviewItem, error) {
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	record, err := findRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	workItemRevision, err := access.workItemRevision(ctx, record.ID, authzsql.Active)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	item := RelatedViewAttachPreviewItem{
		RelatedViewAttachTarget: workitembiz.RelatedViewAttachTarget{ProjectID: access.projectID, RecordID: record.ID},
		Title:                   record.Title,
		Revision:                string(workItemRevision),
		InternalRevision:        record.Revision,
		ConfigRevision:          revision,
		Changes:                 []RelatedViewFieldAdjustment{},
	}
	if !needsAdjustment {
		return item, nil
	}
	var leaves []relatedViewAdjustmentLeaf
	if !localAdjustmentLeaves(local, &leaves) || !portableAdjustmentLeaves(portable, &leaves) {
		return RelatedViewAttachPreviewItem{}, unsupportedRelatedViewAdjustment()
	}
	fields, err := loadTypeOrderedFields(ctx, access.tx, access.actor.TenantID(), access.projectID, record.TypeID)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	readable, err := access.readableFieldIDs(ctx, record)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	changes, err := relatedViewAdjustmentChanges(fields, record.Values, readable, leaves, portable != nil)
	if err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	if len(changes) == 0 {
		return RelatedViewAttachPreviewItem{}, unsupportedRelatedViewAdjustment()
	}
	item.Changes = changes
	if err := s.writeRelatedViewFieldAdjustments(ctx, access, item, true); err != nil {
		return RelatedViewAttachPreviewItem{}, err
	}
	return item, nil
}

func relatedViewAdjustmentChanges(fields []configmodel.Field, values map[string]json.RawMessage, readable map[string]bool,
	leaves []relatedViewAdjustmentLeaf, portable bool) ([]RelatedViewFieldAdjustment, error) {
	lookup := indexBy(fields, func(field configmodel.Field) string { return field.ID })
	planned := make(map[string]json.RawMessage)
	for _, leaf := range leaves {
		field, ok := lookup[leaf.field]
		if !ok || (portable && field.Kind != leaf.kind) || !fieldReadableByID(readable, field.ID) {
			return nil, fieldWriteForbidden()
		}
		// Resolve the original operand only among still-available IDs.
		// Display values below retain the current authorized option names.
		if portable && len(field.Options) > 0 {
			field.Options = slices.Clone(field.Options)
			for i, option := range field.Options {
				field.Options[i].Label = leaf.labels[option.ID]
			}
		}
		current, ok := planned[field.ID]
		if !ok {
			current = values[field.ID]
		}
		next, err := relatedViewAdjustmentValue(field, current, leaf, portable)
		if err != nil {
			return nil, err
		}
		if next != nil {
			planned[field.ID] = next
		}
	}
	changes := make([]RelatedViewFieldAdjustment, 0, len(planned))
	for _, field := range fields {
		after, changed := planned[field.ID]
		if !changed {
			continue
		}
		before := values[field.ID]
		if len(before) == 0 {
			before = json.RawMessage(`null`)
		}
		if sameRelatedViewAdjustmentValue(before, after) {
			continue
		}
		beforeLabel, _ := panoramaDisplayValue(field, before)
		afterLabel, _ := panoramaDisplayValue(field, after)
		changes = append(changes, RelatedViewFieldAdjustment{FieldID: field.ID, FieldName: field.Name,
			Before: before, After: after, BeforeLabel: beforeLabel, AfterLabel: afterLabel})
	}
	return changes, nil
}

func sameRelatedViewAdjustmentValue(before, after json.RawMessage) bool {
	if bytes.Equal(before, after) {
		return true
	}
	first, firstErr := configengine.NormalizeRecordFilterValue(before)
	second, secondErr := configengine.NormalizeRecordFilterValue(after)
	return firstErr == nil && secondErr == nil && bytes.Equal(first, second)
}

func relatedViewAdjustmentValue(field configmodel.Field, current json.RawMessage, leaf relatedViewAdjustmentLeaf, portable bool) (json.RawMessage, error) {
	if portable && portableRelatedViewChoiceAlreadyMatches(field, current, leaf) {
		return nil, nil
	}
	switch leaf.operator {
	case "is_empty":
		if recordValueCleared(current) || ((field.Kind == "text" || field.Kind == "rich_text") && bytes.Equal(current, []byte(`""`))) ||
			((field.Kind == "multi_select" || field.Kind == "tags") && bytes.Equal(current, []byte(`[]`))) {
			return nil, nil
		}
		return json.RawMessage(`null`), nil
	case "eq":
		if portable && field.Kind == "select" {
			value, err := relatedViewChoiceID(field, leaf.value)
			if err != nil {
				return nil, err
			}
			return json.Marshal(value)
		}
		if portable && field.Kind == "multi_select" {
			var labels []json.RawMessage
			if err := json.Unmarshal(leaf.value, &labels); err != nil {
				return nil, unsupportedRelatedViewAdjustment()
			}
			ids := make([]string, 0, len(labels))
			for _, label := range labels {
				id, err := relatedViewChoiceID(field, label)
				if err != nil || slices.Contains(ids, id) {
					return nil, unsupportedRelatedViewAdjustment()
				}
				ids = append(ids, id)
			}
			return json.Marshal(ids)
		}
		return bytes.Clone(leaf.value), nil
	case "contains":
		if field.Kind != "multi_select" && field.Kind != "tags" {
			return nil, nil
		}
		var item string
		if portable && field.Kind == "multi_select" {
			id, err := relatedViewChoiceID(field, leaf.value)
			if err != nil {
				return nil, err
			}
			item = id
		} else if json.Unmarshal(leaf.value, &item) != nil {
			return nil, unsupportedRelatedViewAdjustment()
		}
		var values []string
		if !recordValueCleared(current) && json.Unmarshal(current, &values) != nil {
			return nil, unsupportedRelatedViewAdjustment()
		}
		if slices.Contains(values, item) {
			return nil, nil
		}
		return json.Marshal(append(values, item))
	default:
		return nil, nil
	}
}

func portableRelatedViewChoiceAlreadyMatches(field configmodel.Field, current json.RawMessage, leaf relatedViewAdjustmentLeaf) bool {
	if (field.Kind != "select" && field.Kind != "multi_select") ||
		(leaf.operator != "eq" && leaf.operator != "contains") || recordValueCleared(current) {
		return false
	}
	ids := choiceFieldOptions(field, current)
	if ids == nil {
		return false
	}
	options := indexBy(field.Options, func(option configmodel.Option) string { return option.ID })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		option, exists := options[id]
		if !exists {
			return false
		}
		labels = append(labels, option.Label)
	}
	if leaf.operator == "contains" || field.Kind == "select" {
		var value string
		return json.Unmarshal(leaf.value, &value) == nil && slices.Contains(labels, value)
	}
	var expected []string
	return json.Unmarshal(leaf.value, &expected) == nil && slices.Equal(labels, expected)
}

func relatedViewChoiceID(field configmodel.Field, jsonLabel json.RawMessage) (string, error) {
	var label string
	if json.Unmarshal(jsonLabel, &label) != nil {
		return "", unsupportedRelatedViewAdjustment()
	}
	var id string
	for _, choice := range field.Options {
		if choice.Label == label {
			if id != "" {
				return "", unsupportedRelatedViewAdjustment()
			}
			id = choice.ID
		}
	}
	if id == "" {
		return "", unsupportedRelatedViewAdjustment()
	}
	return id, nil
}

func (s *Service) writeRelatedViewFieldAdjustments(ctx context.Context, access recordAccess, item RelatedViewAttachPreviewItem, dryRun bool) error {
	if len(item.Changes) == 0 {
		return nil
	}
	values := make(map[string]json.RawMessage, len(item.Changes))
	for _, change := range item.Changes {
		values[change.FieldID] = change.After
	}
	configRev := item.ConfigRevision
	update, err := normalizeRecordUpdate(access.actor, workitemtx.UpdateRecordTxInput{
		Revision:               item.InternalRevision,
		Values:                 values,
		ExpectedConfigRevision: &configRev,
	})
	if err != nil {
		return err
	}
	_, err = s.updateRecordInTransaction(ctx, access, item.ConfigRevision, item.RecordID, update, dryRun)
	return err
}
