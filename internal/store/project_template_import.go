package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ProjectTemplateImportInput selects a set of components from one published version.
type ProjectTemplateImportInput struct {
	SourceTemplateID       string                      `json:"sourceTemplateId"`
	SourceTemplateRevision int64                       `json:"sourceTemplateRevision"`
	ExpectedDraftRevision  int64                       `json:"expectedDraftRevision"`
	Selections             []SpaceDefinitionRef        `json:"selections"`
	Renames                []SpaceTemplateImportRename `json:"renames,omitempty"`
}

type ProjectTemplateImportPreview = SpaceTemplateImportPreview

const projectTemplateComponentsImported = "space.project_template_components_imported"

func (s *Store) PreviewProjectTemplateImport(ctx context.Context, actor Principal, templateID string, input ProjectTemplateImportInput) (ProjectTemplateImportPreview, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectTemplateImportPreview{}, err
	}
	defer tx.Rollback()
	_, preview, err := prepareProjectTemplateImport(ctx, tx, actor, templateID, input, false)
	if err != nil {
		return ProjectTemplateImportPreview{}, err
	}
	return preview, tx.Commit()
}

func (s *Store) ImportProjectTemplate(ctx context.Context, actor Principal, templateID string, input ProjectTemplateImportInput, previewHash string) (ProjectTemplateDraft, error) {
	hash, err := hex.DecodeString(previewHash)
	if err != nil || len(hash) != sha256.Size || strings.ToLower(previewHash) != previewHash {
		return ProjectTemplateDraft{}, invalid("invalid_import_preview", "请提供有效的导入预览摘要")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	defer tx.Rollback()
	draft, preview, err := prepareProjectTemplateImport(ctx, tx, actor, templateID, input, true)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	if !preview.CanImport {
		return ProjectTemplateDraft{}, conflict("project_template_import_blocked", "导入仍有冲突或配置错误，请重新预览")
	}
	if preview.PreviewHash != previewHash {
		return ProjectTemplateDraft{}, conflict("stale_project_template_import_preview", "导入内容已变化，请重新预览")
	}
	if added := projectTemplateImportAdded(preview.Items); len(added) != 0 {
		if err := writeProjectTemplateDraft(ctx, tx, actor.TenantID, draft); err != nil {
			return ProjectTemplateDraft{}, err
		}
		data := map[string]any{
			"templateId": draft.ID, "draftRevision": draft.DraftRevision, "sourceSpaceId": preview.SourceSpaceID,
			"sourceTemplateId": preview.SourceTemplateID, "sourceTemplateRevision": preview.SourceTemplateRevision, "added": added,
		}
		if preview.SourceIndependentDefinitions {
			data["sourceIndependentDefinitions"] = true
		} else {
			data["sourceSpaceReleaseRevision"] = preview.SourceSpaceReleaseRevision
		}
		if err := appendSpaceConfigEvent(ctx, tx, actor, draft.SpaceID, projectTemplateComponentsImported,
			eventResource{Type: "project_template_draft", ID: draft.ID, Revision: draft.DraftRevision}, nil,
			time.Now().UTC(), data, data); err != nil {
			return ProjectTemplateDraft{}, err
		}
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, draft.SpaceID, draft.SpaceReleaseRevision, draft.snapshot)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	result, err := draft.preview(ctx, tx, actor, &contents)
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	return result, tx.Commit()
}

func prepareProjectTemplateImport(ctx context.Context, tx *sql.Tx, actor Principal, templateID string, input ProjectTemplateImportInput, write bool) (projectTemplateDraftState, ProjectTemplateImportPreview, error) {
	if !configIdentifier.MatchString(templateID) || !configIdentifier.MatchString(input.SourceTemplateID) {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, invalid("invalid_identifier", "请提供有效的目标模板和来源模板标识")
	}
	if input.SourceTemplateRevision < 1 || input.ExpectedDraftRevision < 1 {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, invalid("invalid_revision", "请选择已发布的模板版本，并提供目标草稿修订号")
	}
	if templateID == input.SourceTemplateID {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, invalid("template_source_scope_mismatch", "请选择不同的来源模板")
	}
	// The destination follows the same root-before-space locking order as draft
	// edits and publication. Source versions are immutable and need no root lock.
	target, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, write)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	if target.SpaceID == "" || !target.IndependentDefinitions {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, invalid("template_source_scope_mismatch", "只能向空间内的独立模板草稿导入配置")
	}
	source, err := loadProjectTemplateRoot(ctx, tx, actor, input.SourceTemplateID, false, false)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	if source.SpaceID == "" {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, invalid("template_source_scope_mismatch", "请选择同一组织内的已发布空间模板")
	}
	if _, err := requireSpaceAdminPair(ctx, tx, actor, source.SpaceID, target.SpaceID, write); err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	draft, err := readProjectTemplateDraft(ctx, tx, actor.TenantID, target)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	if draft.DraftRevision != input.ExpectedDraftRevision {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, staleProjectTemplateDraft()
	}
	stored, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND revision = $3 AND space_id = $4`,
		actor.TenantID, source.ID, input.SourceTemplateRevision, source.SpaceID))
	if errors.Is(err, sql.ErrNoRows) {
		err = missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	sourceContents, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, stored.SpaceID, stored.SpaceReleaseRevision, stored.snapshot)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	targetContents, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, draft.SpaceID, draft.SpaceReleaseRevision, draft.snapshot)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	merged, items, err := planProjectTemplateImport(sourceContents, targetContents, input.Selections, input.Renames)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	preview := ProjectTemplateImportPreview{
		SourceSpaceID: stored.SpaceID, SourceSpaceReleaseRevision: stored.SpaceReleaseRevision,
		SourceTemplateID: stored.ID, SourceTemplateRevision: stored.Revision,
		SourceIndependentDefinitions: stored.IndependentDefinitions,
		ExpectedDraftRevision:        draft.DraftRevision, Items: items,
	}
	for _, item := range items {
		if item.Action == "conflict" {
			return draft, preview, nil
		}
	}
	if len(projectTemplateImportAdded(items)) != 0 {
		snapshot, err := validateProjectTemplateImport(ctx, tx, actor.TenantID, draft, targetContents, merged, items)
		if issue, ok := templatePublicationProblem(err); ok {
			preview.ValidationIssue = &SpaceTemplateImportIssue{Code: issue.Code, Message: issue.Message}
			return draft, preview, nil
		}
		if err != nil {
			return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
		}
		draft.snapshot = snapshot
		draft.DraftRevision++
	}
	preview.CanImport = true
	digest, err := json.Marshal(struct {
		TenantID, MemberID, TargetTemplateID string
		Preview                              ProjectTemplateImportPreview
		Snapshot                             json.RawMessage
	}{actor.TenantID, actor.MemberID, templateID, preview, draft.snapshot})
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	hash := sha256.Sum256(digest)
	preview.PreviewHash = hex.EncodeToString(hash[:])
	return draft, preview, nil
}

func projectTemplateImportAdded(items []SpaceTemplateImportItem) []map[string]string {
	var added []map[string]string
	for _, item := range items {
		if item.Action == "add" {
			added = append(added, map[string]string{"kind": item.Kind, "sourceId": item.ID, "targetId": item.TargetID})
		}
	}
	return added
}

func validateProjectTemplateImport(ctx context.Context, tx *sql.Tx, tenantID string, draft projectTemplateDraftState,
	prior, merged projectTemplateContents, items []SpaceTemplateImportItem) ([]byte, error) {
	// Check the imported dependency closure by itself so existing draft errors
	// cannot hide a broken imported component.
	imported := projectTemplateImportSubset(merged, items)
	if err := imported.validateForPublication(ctx, tx, tenantID, draft.SpaceID); err != nil {
		return nil, err
	}
	if err := merged.applyDraftEdits(SaveProjectTemplateDraftInput{DraftRevision: draft.DraftRevision,
		SpaceConfiguration: &merged.release.Configuration, SharedViews: &merged.views,
		AutomationTemplates: &merged.config.AutomationTemplates}); err != nil {
		return nil, err
	}
	snapshot, err := merged.snapshot()
	if err != nil {
		return nil, err
	}
	if err := validateProjectTemplateImportMerge(ctx, tx, tenantID, draft.SpaceID, prior, merged); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func validateProjectTemplateImportMerge(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, prior, merged projectTemplateContents) error {
	mergedErr := merged.validateForPublication(ctx, tx, tenantID, spaceID)
	if mergedErr == nil {
		return nil
	}
	if _, ok := templatePublicationProblem(mergedErr); !ok {
		return mergedErr
	}
	priorErr := prior.validateForPublication(ctx, tx, tenantID, spaceID)
	if priorErr == nil {
		return mergedErr
	}
	if _, ok := templatePublicationProblem(priorErr); !ok {
		return priorErr
	}
	// Administrators can import into a work in progress, but the merge must not
	// introduce new publication blockers elsewhere in the destination graph.
	priorIssues, err := projectTemplateImportIssues(ctx, tx, tenantID, spaceID, prior, priorErr)
	if err != nil {
		return err
	}
	mergedIssues, err := projectTemplateImportIssues(ctx, tx, tenantID, spaceID, merged, mergedErr)
	if err != nil {
		return err
	}
	for _, issue := range mergedIssues {
		found := false
		for _, priorIssue := range priorIssues {
			if issue == priorIssue {
				found = true
				break
			}
		}
		if !found {
			return invalid(issue.Code, issue.Message)
		}
	}
	return nil
}

type projectTemplateImportIssue struct {
	Code, Message string
	Location      TemplatePublicationLocation
}

func projectTemplateImportIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, contents projectTemplateContents,
	primary error) ([]projectTemplateImportIssue, error) {
	var issues []projectTemplateImportIssue
	var unexpected error
	add := func(err error, location TemplatePublicationLocation) {
		if issue, ok := templatePublicationProblem(err); ok {
			issues = append(issues, projectTemplateImportIssue{issue.Code, issue.Message, location})
		} else if unexpected == nil {
			unexpected = err
		}
	}
	if err := collectSpaceTemplatePublicationIssues(ctx, tx, tenantID, spaceID, contents.release.Configuration, add); err != nil {
		return nil, err
	}
	if err := collectProjectTemplateSectionIssues(ctx, tx, tenantID, spaceID, contents, add); err != nil {
		return nil, err
	}
	problem, _ := templatePublicationProblem(primary)
	for _, issue := range issues {
		if issue.Code == problem.Code && issue.Message == problem.Message {
			return issues, unexpected
		}
	}
	return append(issues, projectTemplateImportIssue{Code: problem.Code, Message: problem.Message}), unexpected
}
