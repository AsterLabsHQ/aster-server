package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// SpaceTemplateImportInput identifies an immutable source and one target draft revision.
type SpaceTemplateImportInput struct {
	SourceTemplateID       string                      `json:"sourceTemplateId"`
	SourceTemplateRevision int64                       `json:"sourceTemplateRevision"`
	ExpectedDraftRevision  int64                       `json:"expectedDraftRevision"`
	Selections             []SpaceDefinitionRef        `json:"selections"`
	Renames                []SpaceTemplateImportRename `json:"renames,omitempty"`
	FollowSource           bool                        `json:"followSource,omitempty"`
}

type SpaceTemplateImportIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type SpaceTemplateImportPreview struct {
	SourceSpaceID                string                    `json:"sourceSpaceId"`
	SourceSpaceReleaseRevision   int64                     `json:"sourceSpaceReleaseRevision,omitempty"`
	SourceTemplateID             string                    `json:"sourceTemplateId"`
	SourceTemplateRevision       int64                     `json:"sourceTemplateRevision"`
	SourceIndependentDefinitions bool                      `json:"sourceIndependentDefinitions,omitempty"`
	ExpectedDraftRevision        int64                     `json:"expectedDraftRevision"`
	Items                        []SpaceTemplateImportItem `json:"items"`
	CanImport                    bool                      `json:"canImport"`
	PreviewHash                  string                    `json:"previewHash,omitempty"`
	ValidationIssue              *SpaceTemplateImportIssue `json:"validationIssue,omitempty"`
	FollowSource                 bool                      `json:"followSource,omitempty"`
}

func (s *Store) PreviewSpaceTemplateImport(ctx context.Context, actor Principal, spaceID string, input SpaceTemplateImportInput) (SpaceTemplateImportPreview, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceTemplateImportPreview{}, err
	}
	defer tx.Rollback()
	_, preview, err := prepareSpaceTemplateImport(ctx, tx, actor, spaceID, input, false)
	if err != nil {
		return SpaceTemplateImportPreview{}, err
	}
	return preview, tx.Commit()
}

func (s *Store) ImportSpaceTemplate(ctx context.Context, actor Principal, spaceID string, input SpaceTemplateImportInput, previewHash string) (SpaceConfiguration, error) {
	hash, err := hex.DecodeString(previewHash)
	if err != nil || len(hash) != sha256.Size || strings.ToLower(previewHash) != previewHash {
		return SpaceConfiguration{}, invalid("invalid_import_preview", "请提供有效的导入预览摘要")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SpaceConfiguration{}, err
	}
	draft, preview, err := prepareSpaceTemplateImport(ctx, tx, actor, spaceID, input, true)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	if !preview.CanImport {
		return SpaceConfiguration{}, conflict("space_template_import_blocked", "导入仍有冲突或配置错误，请重新预览")
	}
	if preview.PreviewHash != previewHash {
		return SpaceConfiguration{}, conflict("stale_space_template_import_preview", "导入内容已变化，请重新预览")
	}
	added := make([]map[string]string, 0, len(preview.Items))
	for _, item := range preview.Items {
		if item.Action == "add" {
			added = append(added, map[string]string{"kind": item.Kind, "sourceId": item.ID, "targetId": item.TargetID})
		}
	}
	if len(added) > 0 {
		draft, err = persistSpaceDraft(ctx, tx, actor.TenantID, spaceID, draft)
		if err != nil {
			return SpaceConfiguration{}, err
		}
		data := map[string]any{
			"sourceSpaceId":    preview.SourceSpaceID,
			"sourceTemplateId": preview.SourceTemplateID, "sourceTemplateRevision": preview.SourceTemplateRevision,
			"draftRevision": draft.Revision, "added": added,
		}
		if preview.SourceIndependentDefinitions {
			data["sourceIndependentDefinitions"] = true
		} else {
			data["sourceSpaceReleaseRevision"] = preview.SourceSpaceReleaseRevision
		}
		if err := appendSpaceConfigEvent(ctx, tx, actor, spaceID, "space.config_template_imported",
			eventResource{Type: "space_configuration_draft", ID: spaceID, Revision: draft.Revision}, nil,
			time.Now().UTC().Truncate(time.Microsecond), data, data); err != nil {
			return SpaceConfiguration{}, err
		}
	}
	if input.FollowSource {
		if err := bindImportedSpaceTemplateSync(ctx, tx, actor, spaceID, input, preview, draft.Revision); err != nil {
			return SpaceConfiguration{}, err
		}
	}
	return draft, tx.Commit()
}

func prepareSpaceTemplateImport(ctx context.Context, tx *sql.Tx, actor Principal, targetID string, input SpaceTemplateImportInput, write bool) (SpaceConfiguration, SpaceTemplateImportPreview, error) {
	if !configIdentifier.MatchString(targetID) || !configIdentifier.MatchString(input.SourceTemplateID) {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, invalid("invalid_identifier", "请提供有效的目标空间和来源模板标识")
	}
	if input.SourceTemplateRevision < 1 || input.ExpectedDraftRevision < 1 {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, invalid("invalid_revision", "请选择已发布的模板版本，并提供目标草稿修订号")
	}
	if _, builtin := findBuiltinProjectTemplate(input.SourceTemplateID); builtin {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, invalidSpaceTemplateImportSource()
	}
	source, err := loadProjectTemplateRoot(ctx, tx, actor, input.SourceTemplateID, false, false)
	if err != nil {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, err
	}
	if source.SpaceID == "" || source.SpaceID == targetID {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, invalidSpaceTemplateImportSource()
	}
	if _, err := requireSpaceAdminPair(ctx, tx, actor, source.SpaceID, targetID, write); err != nil {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, err
	}

	stored, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND space_id = $3 AND revision = $4`,
		actor.TenantID, source.ID, source.SpaceID, input.SourceTemplateRevision))
	if errors.Is(err, sql.ErrNoRows) {
		err = missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	if err != nil {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, err
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, stored.SpaceID, stored.SpaceReleaseRevision, stored.snapshot)
	if err != nil {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, err
	}
	target, err := loadSpaceDraft(ctx, tx, actor.TenantID, targetID)
	if err != nil {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, err
	}
	if target.Revision != input.ExpectedDraftRevision {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, staleSpaceDraft()
	}
	draft, imported, items, err := planSpaceTemplateImport(contents.release.Configuration, target, input.Selections, input.Renames)
	if err != nil {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, err
	}
	preview := SpaceTemplateImportPreview{
		SourceSpaceID: source.SpaceID, SourceSpaceReleaseRevision: stored.SpaceReleaseRevision,
		SourceTemplateID: source.ID, SourceTemplateRevision: input.SourceTemplateRevision,
		SourceIndependentDefinitions: stored.IndependentDefinitions,
		ExpectedDraftRevision:        target.Revision, Items: items, FollowSource: input.FollowSource,
	}
	for _, item := range items {
		if item.Action == "conflict" {
			return draft, preview, nil
		}
	}
	if input.FollowSource {
		issue, err := previewImportedSpaceTemplateSync(ctx, tx, actor.TenantID, targetID, items)
		if err != nil || issue != nil {
			preview.ValidationIssue = issue
			return draft, preview, err
		}
	}
	preview.CanImport, preview.ValidationIssue, err = validateSpaceTemplateImport(ctx, tx, actor.TenantID, targetID, target, &draft, &imported)
	if err != nil || !preview.CanImport {
		return draft, preview, err
	}
	var linkedRenames []SpaceTemplateImportRename
	if input.FollowSource {
		linkedRenames = slices.Clone(input.Renames)
		for i := range linkedRenames {
			linkedRenames[i].TargetKey = strings.TrimSpace(linkedRenames[i].TargetKey)
			linkedRenames[i].TargetName = strings.TrimSpace(linkedRenames[i].TargetName)
		}
		slices.SortFunc(linkedRenames, func(a, b SpaceTemplateImportRename) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
		})
	}
	digest, err := json.Marshal(struct {
		Tenant, Member, Target string
		Preview                SpaceTemplateImportPreview
		Draft                  SpaceConfiguration
		LinkedRenames          []SpaceTemplateImportRename `json:"linkedRenames,omitempty"`
	}{actor.TenantID, actor.MemberID, targetID, preview, draft, linkedRenames})
	if err != nil {
		return SpaceConfiguration{}, SpaceTemplateImportPreview{}, err
	}
	hash := sha256.Sum256(digest)
	preview.PreviewHash = hex.EncodeToString(hash[:])
	return draft, preview, nil
}

func validateSpaceTemplateImport(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, target SpaceConfiguration, draft, imported *SpaceConfiguration) (bool, *SpaceTemplateImportIssue, error) {
	for _, config := range []*SpaceConfiguration{imported, draft} {
		if err := normalizeSpaceConfiguration(config); err != nil {
			return spaceTemplateImportValidity(err)
		}
	}
	snapshot, err := json.Marshal(draft)
	if err != nil {
		return false, nil, err
	}
	if len(snapshot) > maxSpaceConfigurationBytes {
		return spaceTemplateImportValidity(invalid("space_configuration_limit", "空间配置草稿超出 1 MiB 上限"))
	}
	if err := validateSpacePublicationInScope(ctx, tx, tenantID, spaceID, *imported); err != nil {
		return spaceTemplateImportValidity(err)
	}
	valid, issue, err := spaceTemplateImportValidity(validateSpacePublicationInScope(ctx, tx, tenantID, spaceID, *draft))
	if valid || err != nil {
		return valid, issue, err
	}
	// Existing work in progress can keep its first publication blocker. Publication
	// still validates the entire draft, including any newly resolvable references.
	_, prior, err := spaceTemplateImportValidity(validateSpacePublicationInScope(ctx, tx, tenantID, spaceID, target))
	return prior != nil && *prior == *issue, issue, err
}

func invalidSpaceTemplateImportSource() error {
	return invalid("invalid_space_template_import_source", "请选择同一组织内另一个空间的已发布模板")
}

func spaceTemplateImportValidity(err error) (bool, *SpaceTemplateImportIssue, error) {
	if err == nil {
		return true, nil, nil
	}
	var issue *Error
	if errors.As(err, &issue) && issue.Status == 400 {
		return false, &SpaceTemplateImportIssue{Code: issue.Code, Message: issue.Message}, nil
	}
	return false, nil, err
}
