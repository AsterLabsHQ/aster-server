package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"regexp"
)

type ProjectTemplateCapturePreview struct {
	ProjectID                   string                      `json:"projectId"`
	SourceProjectConfigRevision int64                       `json:"sourceProjectConfigRevision"`
	PreviewHash                 string                      `json:"previewHash"`
	SpaceID                     string                      `json:"spaceId,omitempty"`
	SpaceReleaseRevision        int64                       `json:"spaceReleaseRevision,omitempty"`
	IndependentDefinitions      bool                        `json:"independentDefinitions"`
	Configuration               ProjectConfig               `json:"configuration"`
	SpaceConfiguration          *SpaceConfiguration         `json:"spaceConfiguration,omitempty"`
	SharedViews                 []ProjectTemplateSharedView `json:"sharedViews"`
}

func (s *Store) PreviewProjectTemplateCapture(ctx context.Context, actor Principal, projectID string, independent bool) (ProjectTemplateCapturePreview, error) {
	if !configIdentifier.MatchString(projectID) {
		return ProjectTemplateCapturePreview{}, invalid("invalid_project", "请选择有效的来源项目")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectTemplateCapturePreview{}, err
	}
	defer tx.Rollback()
	template, contents, err := captureProjectTemplate(ctx, tx, actor, projectID, false, independent)
	if err != nil {
		return ProjectTemplateCapturePreview{}, err
	}
	if contents.sourceProjectConfigRevision == 0 {
		return ProjectTemplateCapturePreview{}, conflict("project_unpublished", "项目配置尚未发布")
	}
	snapshot, err := contents.snapshot()
	if err != nil {
		return ProjectTemplateCapturePreview{}, err
	}
	hash, err := projectTemplateCaptureHash(actor, projectID, contents.sourceProjectConfigRevision, template, snapshot)
	if err != nil {
		return ProjectTemplateCapturePreview{}, err
	}
	// Read the same portable shape that template draft detail will decode.
	portable, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, template.SpaceID, template.SpaceReleaseRevision, snapshot)
	if err != nil {
		return ProjectTemplateCapturePreview{}, err
	}
	config, definition, views := portable.preview(true)
	result := ProjectTemplateCapturePreview{
		ProjectID: projectID, SourceProjectConfigRevision: contents.sourceProjectConfigRevision, PreviewHash: hash,
		SpaceID: template.SpaceID, SpaceReleaseRevision: template.SpaceReleaseRevision, IndependentDefinitions: template.IndependentDefinitions,
		Configuration: config, SpaceConfiguration: definition, SharedViews: views,
	}
	return result, tx.Commit()
}

var projectTemplateCaptureHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func validateProjectTemplateCaptureHash(projectID, hash string) error {
	if hash != "" && (projectID == "" || !projectTemplateCaptureHashPattern.MatchString(hash)) {
		return invalid("invalid_template_capture_preview", "另存模板的预览摘要须为 64 位小写十六进制字符，并与来源项目一同提交")
	}
	return nil
}

func checkProjectTemplateCaptureHash(actor Principal, projectID string, template Template, contents projectTemplateContents, expected string) error {
	if expected == "" {
		return nil
	}
	snapshot, err := contents.snapshot()
	if err != nil {
		return err
	}
	hash, err := projectTemplateCaptureHash(actor, projectID, contents.sourceProjectConfigRevision, template, snapshot)
	if err != nil {
		return err
	}
	if hash != expected {
		return conflict("stale_template_capture_preview", "来源项目的可复用配置已变化，请重新预览另存为模板")
	}
	return nil
}

func projectTemplateCaptureHash(actor Principal, projectID string, revision int64, template Template, snapshot []byte) (string, error) {
	input := struct {
		TenantID, MemberID, ProjectID, SpaceID string
		ProjectRevision, SpaceReleaseRevision  int64
		IndependentDefinitions                 bool
		Snapshot                               json.RawMessage
	}{
		TenantID: actor.TenantID, MemberID: actor.MemberID, ProjectID: projectID, SpaceID: template.SpaceID,
		ProjectRevision: revision, SpaceReleaseRevision: template.SpaceReleaseRevision, IndependentDefinitions: template.IndependentDefinitions,
		Snapshot: snapshot,
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}
