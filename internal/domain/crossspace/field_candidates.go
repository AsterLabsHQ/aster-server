package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/platform/errs"
)

type CrossSpaceFieldCandidateQueryInput = crossspacecontract.CrossSpaceFieldCandidateQueryInput
type CrossSpaceCandidatePage = crossspacecontract.CrossSpaceCandidatePage

func (s *Service) CrossSpaceFieldCandidates(ctx context.Context, actor actor, projectID, typeID, fieldID string,
	input CrossSpaceFieldCandidateQueryInput) (CrossSpaceCandidatePage, error) {
	limit, err := crossSpacePageLimit(input.Limit)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	input.Search = strings.TrimSpace(input.Search)
	input.SourceTitle = strings.TrimSpace(input.SourceTitle)
	draftValues, validDraft := s.collaborators.Bindings.NormalizeDraftValues(input.SourceValues)
	if !crossspacecontract.ValidIdentifier(projectID) || !crossspacecontract.ValidIdentifier(typeID) || !crossspacecontract.ValidIdentifier(fieldID) ||
		(input.WorkflowID != "" && !crossspacecontract.ValidIdentifier(input.WorkflowID)) ||
		(input.BusinessLineID != "" && !crossspacecontract.ValidIdentifier(input.BusinessLineID)) ||
		!crossspacecontract.ValidCandidateSearch(input.Search) || !crossspacecontract.ValidCandidateSearch(input.SourceTitle) ||
		!validDraft {
		return CrossSpaceCandidatePage{}, invalid("invalid_cross_space_link_query", "请选择有效的字段、工作流、业务线和搜索条件")
	}
	draftLinks, err := crossspacecontract.NormalizeFieldValues(projectID, input.SourceLinks)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if automationcontract.InstallationExecutionForActor(ctx, automationcontract.Actor{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, TokenDigest: actor.TokenDigest,
	}) != nil {
		return CrossSpaceCandidatePage{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	defer tx.Rollback()
	form, err := s.collaborators.Bindings.PrepareDraftForm(ctx, tx, actor, projectID, typeID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	workflowID := input.WorkflowID
	if workflowID == "" {
		workflowID = form.DefaultWorkflowID
	}
	if workflowID != "" && !slices.Contains(form.WorkflowIDs, workflowID) {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	if !slices.ContainsFunc(form.Fields, func(field crossspacecontract.ProjectCrossSpaceFieldDefinition) bool {
		return field.ID == fieldID && field.Applies("create", workflowID)
	}) {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	bindings := crossspacecontract.FieldRelationIDs(snapshot.Bindings, typeID)
	relationID := bindings[fieldID]
	if relationID == "" {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	anchor, err := form.PrepareSource(ctx, workflowID, input.BusinessLineID, input.SourceTitle, draftValues)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	options, err := crossSpaceLinkOptionsForAccess(ctx, tx, actor, draftLinkRecord(anchor), true)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	index := slices.IndexFunc(options, func(relation CrossSpaceRelation) bool { return relation.ID == relationID })
	if index < 0 {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	relation := options[index]
	target := relation.Source
	if draftLinkRecord(anchor).Matches(relation.Source) {
		target = relation.Target
	} else if !draftLinkRecord(anchor).Matches(relation.Target) {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	anchor.DraftPathLinks, err = form.LoadPathLinks(ctx, anchor, bindings, relationID, draftLinks)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	payload, err := json.Marshal([]string{"cross_space_field_candidates", actor.TenantID, actor.MemberID, actor.AppID, actor.InstallationID,
		projectID, typeID, fieldID, relationID, workflowID, input.Search, anchor.BusinessLineID, anchor.Title, string(anchor.DraftValues), string(anchor.DraftPathLinks),
		strconv.FormatInt(form.Revision, 10), strconv.FormatInt(snapshot.Revision, 10), strconv.FormatInt(relation.Revision, 10)})
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	scope := crossspacecontract.CursorChecksum(payload)
	position, err := crossspacecontract.DecodeCursor(input.Cursor, scope, true)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	page, err := s.crossSpaceCandidateItems(ctx, tx, actor, draftLinkRecord(anchor), relation.ID, target, input.Search, position, limit, scope, true, "", nil)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	return page, tx.Commit()
}

func draftLinkRecord(source crossspacecontract.DraftCandidateSource) crossspacecontract.LinkRecord {
	return crossspacecontract.LinkRecord{
		CrossSpaceRecordEndpoint: crossspacecontract.CrossSpaceRecordEndpoint{
			RecordLinkEndpoint: crossspacecontract.RecordLinkEndpoint{TypeID: source.TypeID, Title: source.Title, Status: source.Status},
			ProjectID:          source.ProjectID, SpaceID: source.SpaceID,
		},
		FlowKey: source.WorkflowID, BusinessLineID: source.BusinessLineID, DraftValues: source.DraftValues, DraftPathLinks: source.DraftPathLinks,
	}
}

func crossSpacePageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func crossSpaceLinkUnavailable() error {
	return missing("cross_space_link_not_found", "跨空间关联不存在或无法访问")
}
