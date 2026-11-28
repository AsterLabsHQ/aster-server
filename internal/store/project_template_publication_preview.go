package store

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

type ProjectTemplatePublicationPreview struct {
	DraftRevision   int64                        `json:"draftRevision"`
	CanPublish      bool                         `json:"canPublish"`
	Issues          []TemplatePublicationIssue   `json:"issues"`
	IssuesTruncated bool                         `json:"issuesTruncated,omitempty"`
	Summary         TemplateConfigurationSummary `json:"summary"`
}

type TemplatePublicationIssue struct {
	Code     string                       `json:"code"`
	Message  string                       `json:"message"`
	Location *TemplatePublicationLocation `json:"location,omitempty"`
}

type TemplatePublicationLocation struct {
	Section          string `json:"section"`
	ID               string `json:"id"`
	Name             string `json:"name,omitempty"`
	ItemID           string `json:"itemId,omitempty"`
	ItemName         string `json:"itemName,omitempty"`
	WorkItemTypeID   string `json:"workItemTypeId,omitempty"`
	WorkItemTypeName string `json:"workItemTypeName,omitempty"`
}

const maxTemplatePublicationIssues = 50

func (s *Store) ValidateTemplateDraftPublication(ctx context.Context, actor Principal, templateID string, draftRevision int64) (ProjectTemplatePublicationPreview, error) {
	if draftRevision < 1 {
		return ProjectTemplatePublicationPreview{}, invalid("invalid_revision", "请提供待发布模板草稿的修订号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectTemplatePublicationPreview{}, err
	}
	defer tx.Rollback()
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, false)
	if err != nil {
		return ProjectTemplatePublicationPreview{}, err
	}
	draft, contents, err := loadProjectTemplatePublicationDraft(ctx, tx, actor, root, draftRevision, false)
	if err != nil {
		return ProjectTemplatePublicationPreview{}, err
	}
	var definition *SpaceConfiguration
	if contents.release != nil {
		definition = &contents.release.Configuration
	}
	result := ProjectTemplatePublicationPreview{DraftRevision: draft.DraftRevision, CanPublish: true,
		Issues: []TemplatePublicationIssue{}, Summary: summarizeTemplateConfiguration(contents.config, definition, len(contents.views))}
	if err := validateProjectTemplatePublication(ctx, tx, actor.TenantID, draft, &contents); err != nil {
		issue, ok := templatePublicationProblem(err)
		if !ok {
			return ProjectTemplatePublicationPreview{}, err
		}
		result.CanPublish = false
		result.Issues, result.IssuesTruncated, err = explainTemplatePublication(ctx, tx, actor.TenantID, draft, issue)
		if err != nil {
			return ProjectTemplatePublicationPreview{}, err
		}
	}
	return result, tx.Commit()
}

func templatePublicationProblem(err error) (*Error, bool) {
	var issue *Error
	ok := errors.As(err, &issue) && (issue.Status == http.StatusBadRequest || issue.Status == http.StatusConflict)
	return issue, ok
}

func explainTemplatePublication(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState, primary *Error) ([]TemplatePublicationIssue, bool, error) {
	issues := []TemplatePublicationIssue{{Code: primary.Code, Message: primary.Message}}
	if primary.Code == "template_source_required" {
		return issues, false, nil
	}
	// Publication normalization can mutate the decoded configuration. Diagnose the
	// saved snapshot so locations and messages still refer to the original inputs.
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, tenantID, draft.SpaceID, draft.SpaceReleaseRevision, draft.snapshot)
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
	if contents.independent {
		if err := collectSpaceTemplatePublicationIssues(ctx, tx, tenantID, draft.SpaceID, contents.release.Configuration, add); err != nil {
			return nil, false, err
		}
	}
	if err := collectProjectTemplateSectionIssues(ctx, tx, tenantID, draft.SpaceID, contents, add); err != nil {
		return nil, false, err
	}
	return issues, truncated, diagnosticError
}

func validTemplatePublicationItemID(id string) bool {
	from, to, edge := strings.Cut(id, "/")
	return configIdentifier.MatchString(from) && (!edge || configIdentifier.MatchString(to))
}

func loadProjectTemplatePublicationDraft(ctx context.Context, tx *sql.Tx, actor Principal, root projectTemplateRoot, draftRevision int64, lock bool) (projectTemplateDraftState, projectTemplateContents, error) {
	draft, err := readProjectTemplateDraft(ctx, tx, actor.TenantID, root)
	if err != nil {
		return projectTemplateDraftState{}, projectTemplateContents{}, err
	}
	if draft.DraftRevision != draftRevision {
		return projectTemplateDraftState{}, projectTemplateContents{}, staleProjectTemplateDraft()
	}
	if !draft.SpaceAuthored && draft.ProjectID != "" {
		if _, err := requireConfigAdmin(ctx, tx, actor, draft.ProjectID, lock); err != nil {
			return projectTemplateDraftState{}, projectTemplateContents{}, err
		}
	}
	if draft.SpaceID != "" && lock {
		if _, err := requireSpaceAdmin(ctx, tx, actor, draft.SpaceID, true); err != nil {
			return projectTemplateDraftState{}, projectTemplateContents{}, err
		}
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, draft.SpaceID, draft.SpaceReleaseRevision, draft.snapshot)
	return draft, contents, err
}

func validateProjectTemplatePublication(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState, contents *projectTemplateContents) error {
	if !draft.SpaceAuthored && draft.ProjectID == "" {
		return invalid("template_source_required", "发布前请重新采集来源项目")
	}
	return contents.validateForPublication(ctx, tx, tenantID, draft.SpaceID)
}
