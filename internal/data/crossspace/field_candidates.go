package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

func (s *Service) CrossSpaceFieldCandidates(ctx context.Context, actor actor, projectID, typeID, fieldID string,
	input crossspacebiz.CrossSpaceFieldCandidateQueryInput) (crossspacebiz.CrossSpaceCandidatePage, error) {
	limit, err := crossSpacePageLimit(input.Limit)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	input.Search = strings.TrimSpace(input.Search)
	input.SourceTitle = strings.TrimSpace(input.SourceTitle)
	draftValues, validDraft := s.collaborators.Bindings.NormalizeDraftValues(input.SourceValues)
	if !crossspacemodel.ValidIdentifier(projectID) || !crossspacemodel.ValidIdentifier(typeID) || !crossspacemodel.ValidIdentifier(fieldID) ||
		(input.WorkflowID != "" && !crossspacemodel.ValidIdentifier(input.WorkflowID)) ||
		(input.BusinessLineID != "" && !crossspacemodel.ValidIdentifier(input.BusinessLineID)) ||
		!crossspacemodel.ValidCandidateSearch(input.Search) || !crossspacemodel.ValidCandidateSearch(input.SourceTitle) ||
		!validDraft {
		return crossspacebiz.CrossSpaceCandidatePage{}, invalid("invalid_cross_space_link_query", "请选择有效的字段、工作流、业务线和搜索条件")
	}
	draftLinks, err := crossspacemodel.NormalizeFieldValues(projectID, input.SourceLinks)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	if automationtx.InstallationExecutionForActor(ctx, automationmodel.Actor{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, TokenDigest: actor.TokenDigest,
	}) != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	defer tx.Rollback()
	form, err := s.collaborators.Bindings.PrepareDraftForm(ctx, tx, actor, projectID, typeID)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	workflowID := input.WorkflowID
	if workflowID == "" {
		workflowID = form.DefaultWorkflowID
	}
	if workflowID != "" && !slices.Contains(form.WorkflowIDs, workflowID) {
		return crossspacebiz.CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	if !slices.ContainsFunc(form.Fields, func(field crossspacemodel.ProjectCrossSpaceFieldDefinition) bool {
		return field.ID == fieldID && field.Applies("create", workflowID)
	}) {
		return crossspacebiz.CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	bindings := crossspacemodel.FieldRelationIDs(snapshot.Bindings, typeID)
	relationID := bindings[fieldID]
	if relationID == "" {
		return crossspacebiz.CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	anchor, err := form.PrepareSource(ctx, workflowID, input.BusinessLineID, input.SourceTitle, draftValues)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	options, err := crossSpaceLinkOptionsForAccess(ctx, tx, actor, draftLinkRecord(anchor), true)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	index := slices.IndexFunc(options, func(relation crossspacebiz.CrossSpaceRelation) bool { return relation.ID == relationID })
	if index < 0 {
		return crossspacebiz.CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	relation := options[index]
	target := relation.Source
	if draftLinkRecord(anchor).Matches(relation.Source) {
		target = relation.Target
	} else if !draftLinkRecord(anchor).Matches(relation.Target) {
		return crossspacebiz.CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	anchor.DraftPathLinks, err = form.LoadPathLinks(ctx, anchor, bindings, relationID, draftLinks)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	payload, err := json.Marshal([]string{"cross_space_field_candidates", actor.TenantID, actor.MemberID, actor.AppID, actor.InstallationID,
		projectID, typeID, fieldID, relationID, workflowID, input.Search, anchor.BusinessLineID, anchor.Title, string(anchor.DraftValues), string(anchor.DraftPathLinks),
		strconv.FormatInt(form.Revision, 10), strconv.FormatInt(snapshot.Revision, 10), strconv.FormatInt(relation.Revision, 10)})
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	scope := crossspacemodel.CursorChecksum(payload)
	position, err := crossspacemodel.DecodeCursor(input.Cursor, scope, true)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	page, err := s.crossSpaceCandidateItems(ctx, tx, actor, draftLinkRecord(anchor), relation.ID, target, input.Search, position, limit, scope, true, "", nil)
	if err != nil {
		return crossspacebiz.CrossSpaceCandidatePage{}, err
	}
	return page, tx.Commit()
}

func draftLinkRecord(source crossspacemodel.DraftCandidateSource) crossspacemodel.LinkRecord {
	return crossspacemodel.LinkRecord{
		CrossSpaceRecordEndpoint: crossspacemodel.CrossSpaceRecordEndpoint{
			RecordLinkEndpoint: crossspacemodel.RecordLinkEndpoint{TypeID: source.TypeID, Title: source.Title, Status: source.Status},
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
