package definition

import (
	"context"
	"database/sql"
	"strings"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

func (s *Service) ValidateTemplateDraftPublication(ctx context.Context, actor definitionbiz.Actor, templateID string, draftRevision int64) (definitionbiz.ProjectTemplatePublicationPreview, error) {
	if draftRevision < 1 {
		return definitionbiz.ProjectTemplatePublicationPreview{}, invalid("invalid_revision", "请提供待发布模板草稿的修订号")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectTemplatePublicationPreview, error) {
		root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, false)
		if err != nil {
			return definitionbiz.ProjectTemplatePublicationPreview{}, err
		}
		draft, contents, err := loadProjectTemplatePublicationDraft(ctx, tx, actor.TenantID(), root, draftRevision)
		if err != nil {
			return definitionbiz.ProjectTemplatePublicationPreview{}, err
		}
		result := definitionbiz.ProjectTemplatePublicationPreview{
			DraftRevision: draft.DraftRevision,
			CanPublish:    true,
			Issues:        []TemplatePublicationIssue{},
			Summary:       summarizeTemplateConfiguration(contents.config, &contents.definition, len(contents.views)),
		}
		if err := contents.validateForPublication(ctx, tx, actor.TenantID(), draft.SpaceID); err != nil {
			issue, ok := templatePublicationProblem(err)
			if !ok {
				return definitionbiz.ProjectTemplatePublicationPreview{}, err
			}
			result.CanPublish = false
			result.Issues, result.IssuesTruncated, err = explainTemplatePublication(ctx, tx, actor.TenantID(), draft, issue)
			if err != nil {
				return definitionbiz.ProjectTemplatePublicationPreview{}, err
			}
		}
		return result, nil
	})
}

func explainTemplatePublication(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState, primary *Error) ([]TemplatePublicationIssue, bool, error) {
	issues := []TemplatePublicationIssue{{Code: primary.Code, Message: primary.Message}}
	// Publication normalization can mutate the decoded configuration. Diagnose the
	// saved snapshot so locations and messages still refer to the original inputs.
	contents, err := decodeProjectTemplateSnapshot(draft.snapshot)
	if err != nil {
		return nil, false, err
	}
	type issueKey struct {
		code, message                             string
		section, entityID, itemID, workItemTypeID string
	}
	seen := make(map[issueKey]bool)
	var truncated bool
	var diagnosticError error
	add := func(err error, location TemplatePublicationLocation) {
		issue, ok := templatePublicationProblem(err)
		if !ok {
			if diagnosticError == nil {
				diagnosticError = err
			}
			return
		}
		detail := TemplatePublicationIssue{Code: issue.Code, Message: issue.Message}
		if location.Section != "" && configIdentifier.MatchString(location.ID) {
			if !validTemplatePublicationItemID(location.ItemID) {
				location.ItemID = ""
			}
			detail.Location = &location
		} else {
			location = TemplatePublicationLocation{}
		}
		key := issueKey{issue.Code, issue.Message, location.Section, location.ID, location.ItemID, location.WorkItemTypeID}
		if seen[key] {
			return
		}
		matchesPrimary := issue.Code == primary.Code && issue.Message == primary.Message
		if matchesPrimary && issues[0].Location == nil {
			issues[0] = detail
			seen[key] = true
			return
		}
		if matchesPrimary && detail.Location == nil {
			return
		}
		if len(issues) == maxTemplatePublicationIssues {
			truncated = true
			return
		}
		issues = append(issues, detail)
		seen[key] = true
	}
	if err := configengine.CollectProjectTemplatePublicationIssues(contents.definition, spaceGroupLookupTx(ctx, tx, tenantID, draft.SpaceID), add); err != nil {
		return nil, false, err
	}
	if err := configengine.CollectProjectTemplateSectionIssues(contents.bundle(), spaceGroupLookupTx(ctx, tx, tenantID, draft.SpaceID), add); err != nil {
		return nil, false, err
	}
	return issues, truncated, diagnosticError
}

func validTemplatePublicationItemID(id string) bool {
	from, to, edge := strings.Cut(id, "/")
	return configIdentifier.MatchString(from) && (!edge || configIdentifier.MatchString(to))
}

func loadProjectTemplatePublicationDraft(ctx context.Context, tx *sql.Tx, tenantID string, root definitionbiz.Template, draftRevision int64) (projectTemplateDraftState, projectTemplateContents, error) {
	draft, err := readProjectTemplateDraft(ctx, tx, tenantID, root)
	if err != nil {
		return projectTemplateDraftState{}, projectTemplateContents{}, err
	}
	if draft.DraftRevision != draftRevision {
		return projectTemplateDraftState{}, projectTemplateContents{}, staleProjectTemplateDraft()
	}
	contents, err := decodeProjectTemplateSnapshot(draft.snapshot)
	return draft, contents, err
}
