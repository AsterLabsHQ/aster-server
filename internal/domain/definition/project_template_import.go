package definition

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

const projectTemplateComponentsImported = "space.project_template_components_imported"

func (s *Service) PreviewProjectTemplateImport(ctx context.Context, actor Actor, templateID string, input ProjectTemplateImportInput) (ProjectTemplateImportPreview, error) {
	runtime, err := s.requireConfigRuntime()
	if err != nil {
		return ProjectTemplateImportPreview{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (ProjectTemplateImportPreview, error) {
		_, preview, err := prepareProjectTemplateImport(ctx, runtime, tx, actor, templateID, input, false)
		return preview, err
	})
}

func (s *Service) ImportProjectTemplate(ctx context.Context, actor Actor, templateID string, input ProjectTemplateImportInput, previewHash string) (ProjectTemplateDraft, error) {
	runtime, err := s.requireConfigRuntime()
	if err != nil {
		return ProjectTemplateDraft{}, err
	}
	hash, err := hex.DecodeString(previewHash)
	if err != nil || len(hash) != sha256.Size || strings.ToLower(previewHash) != previewHash {
		return ProjectTemplateDraft{}, invalid("invalid_import_preview", "请提供有效的导入预览摘要")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (ProjectTemplateDraft, error) {
		draft, preview, err := prepareProjectTemplateImport(ctx, runtime, tx, actor, templateID, input, true)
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
			if err := writeProjectTemplateDraft(ctx, tx, actor.TenantID(), draft); err != nil {
				return ProjectTemplateDraft{}, err
			}
			data := map[string]any{
				"templateId": draft.ID, "draftRevision": draft.DraftRevision, "sourceSpaceId": preview.SourceSpaceID,
				"sourceTemplateId": preview.SourceTemplateID, "sourceTemplateRevision": preview.SourceTemplateRevision, "added": added,
			}
			if err := appendSpaceEvent(ctx, tx, actor, draft.SpaceID, projectTemplateComponentsImported,
				eventResource{Type: "project_template_draft", ID: draft.ID, Revision: draft.DraftRevision},
				s.clock.Now().UTC(), data, data); err != nil {
				return ProjectTemplateDraft{}, err
			}
		}
		contents, err := decodeProjectTemplateSnapshot(runtime, draft.snapshot)
		if err != nil {
			return ProjectTemplateDraft{}, err
		}
		return draft.preview(ctx, runtime, tx, actor, &contents)
	})
}

func prepareProjectTemplateImport(ctx context.Context, runtime ConfigRuntime, tx *sql.Tx, actor Actor, templateID string, input ProjectTemplateImportInput, write bool) (projectTemplateDraftState, ProjectTemplateImportPreview, error) {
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
	source, err := loadProjectTemplateRoot(ctx, tx, actor, input.SourceTemplateID, false, false)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	if _, err := requireSpaceAdminPair(ctx, tx, actor, source.SpaceID, target.SpaceID, write); err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	draft, err := readProjectTemplateDraft(ctx, tx, actor.TenantID(), target)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	if draft.DraftRevision != input.ExpectedDraftRevision {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, staleProjectTemplateDraft()
	}
	stored, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND revision = $3 AND space_id = $4`,
		actor.TenantID(), source.ID, input.SourceTemplateRevision, source.SpaceID))
	if errors.Is(err, sql.ErrNoRows) {
		err = missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	sourceContents, err := decodeProjectTemplateSnapshot(runtime, stored.snapshot)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	targetContents, err := decodeProjectTemplateSnapshot(runtime, draft.snapshot)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	mergedBundle, items, err := runtime.PlanProjectTemplateImport(sourceContents.bundle(), targetContents.bundle(), input.Selections, input.Renames)
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	merged := contentsFromBundle(mergedBundle)
	preview := ProjectTemplateImportPreview{
		SourceSpaceID: stored.SpaceID, SourceTemplateID: stored.ID, SourceTemplateRevision: stored.Revision,
		ExpectedDraftRevision: draft.DraftRevision, Items: items,
	}
	for _, item := range items {
		if item.Action == "conflict" {
			return draft, preview, nil
		}
	}
	if len(projectTemplateImportAdded(items)) != 0 {
		snapshot, err := validateProjectTemplateImport(ctx, runtime, tx, actor.TenantID(), draft, targetContents, merged, items)
		if issue, ok := templatePublicationProblem(err); ok {
			preview.ValidationIssue = &ConfigurationIssue{Code: issue.Code, Message: issue.Message}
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
	}{actor.TenantID(), actor.MemberID(), templateID, preview, draft.snapshot})
	if err != nil {
		return projectTemplateDraftState{}, ProjectTemplateImportPreview{}, err
	}
	hash := sha256.Sum256(digest)
	preview.PreviewHash = hex.EncodeToString(hash[:])
	return draft, preview, nil
}

func projectTemplateImportAdded(items []ProjectTemplateImportItem) []map[string]string {
	var added []map[string]string
	for _, item := range items {
		if item.Action == "add" {
			added = append(added, map[string]string{"kind": item.Kind, "sourceId": item.ID, "targetId": item.TargetID})
		}
	}
	return added
}

func validateProjectTemplateImport(ctx context.Context, runtime ConfigRuntime, tx *sql.Tx, tenantID string, draft projectTemplateDraftState,
	prior, merged projectTemplateContents, items []ProjectTemplateImportItem,
) ([]byte, error) {
	// Check the imported dependency closure by itself so existing draft errors
	// cannot hide a broken imported component.
	imported := contentsFromBundle(runtime.ProjectTemplateImportSubset(merged.bundle(), items))
	if err := imported.validateForPublication(ctx, runtime, tx, tenantID, draft.SpaceID); err != nil {
		return nil, err
	}
	if err := merged.applyDraftEdits(runtime, SaveProjectTemplateDraftInput{
		DraftRevision:       draft.DraftRevision,
		Definition:          &merged.definition,
		SharedViews:         &merged.views,
		AutomationTemplates: &merged.config.AutomationTemplates,
	}); err != nil {
		return nil, err
	}
	snapshot, err := merged.snapshot()
	if err != nil {
		return nil, err
	}
	if err := validateProjectTemplateImportMerge(ctx, runtime, tx, tenantID, draft.SpaceID, prior, merged); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func validateProjectTemplateImportMerge(ctx context.Context, runtime ConfigRuntime, tx *sql.Tx, tenantID, spaceID string, prior, merged projectTemplateContents) error {
	mergedErr := merged.validateForPublication(ctx, runtime, tx, tenantID, spaceID)
	if mergedErr == nil {
		return nil
	}
	if _, ok := templatePublicationProblem(mergedErr); !ok {
		return mergedErr
	}
	priorErr := prior.validateForPublication(ctx, runtime, tx, tenantID, spaceID)
	if priorErr == nil {
		return mergedErr
	}
	if _, ok := templatePublicationProblem(priorErr); !ok {
		return priorErr
	}
	// Administrators can import into a work in progress, but the merge must not
	// introduce new publication blockers elsewhere in the destination graph.
	priorIssues, err := projectTemplateImportIssues(ctx, runtime, tx, tenantID, spaceID, prior, priorErr)
	if err != nil {
		return err
	}
	mergedIssues, err := projectTemplateImportIssues(ctx, runtime, tx, tenantID, spaceID, merged, mergedErr)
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

func projectTemplateImportIssues(ctx context.Context, runtime ConfigRuntime, tx *sql.Tx, tenantID, spaceID string, contents projectTemplateContents,
	primary error,
) ([]projectTemplateImportIssue, error) {
	var issues []projectTemplateImportIssue
	var unexpected error
	add := func(err error, location TemplatePublicationLocation) {
		if issue, ok := templatePublicationProblem(err); ok {
			issues = append(issues, projectTemplateImportIssue{issue.Code, issue.Message, location})
		} else if unexpected == nil {
			unexpected = err
		}
	}
	if err := runtime.CollectProjectTemplatePublicationIssues(ctx, tx, tenantID, spaceID, contents.definition, add); err != nil {
		return nil, err
	}
	if err := runtime.CollectProjectTemplateSectionIssues(ctx, tx, tenantID, spaceID, contents.bundle(), add); err != nil {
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
