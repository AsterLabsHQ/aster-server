package definition

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"regexp"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (s *Service) PreviewProjectTemplateCapture(ctx context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectTemplateCapturePreview, error) {
	if !configIdentifier.MatchString(projectID) {
		return definitionbiz.ProjectTemplateCapturePreview{}, invalid("invalid_project", "请选择有效的来源项目")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectTemplateCapturePreview, error) {
		template, contents, err := captureProjectTemplate(ctx, tx, actor, projectID, false)
		if err != nil {
			return definitionbiz.ProjectTemplateCapturePreview{}, err
		}
		snapshot, err := contents.snapshot()
		if err != nil {
			return definitionbiz.ProjectTemplateCapturePreview{}, err
		}
		hash, err := projectTemplateCaptureHash(actor, projectID, contents.sourceProjectConfigRevision, template, snapshot)
		if err != nil {
			return definitionbiz.ProjectTemplateCapturePreview{}, err
		}
		// Read the same portable shape that template draft detail will decode.
		portable, err := decodeProjectTemplateSnapshot(snapshot)
		if err != nil {
			return definitionbiz.ProjectTemplateCapturePreview{}, err
		}
		config, definition, views := portable.preview(true)
		return definitionbiz.ProjectTemplateCapturePreview{
			ProjectID:                   projectID,
			SourceProjectConfigRevision: contents.sourceProjectConfigRevision,
			PreviewHash:                 hash,
			SpaceID:                     template.SpaceID,
			Configuration:               config,
			Definition:                  definition,
			SharedViews:                 views,
		}, nil
	})
}

var projectTemplateCaptureHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func validateProjectTemplateCaptureHash(projectID, hash string) error {
	if hash != "" && (projectID == "" || !projectTemplateCaptureHashPattern.MatchString(hash)) {
		return invalid("invalid_template_capture_preview", "另存模板的预览摘要须为 64 位小写十六进制字符，并与来源项目一同提交")
	}
	return nil
}

func checkProjectTemplateCaptureHash(actor definitionbiz.Actor, projectID string, template definitionbiz.Template, contents projectTemplateContents, expected string) error {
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

func projectTemplateCaptureHash(actor definitionbiz.Actor, projectID string, revision int64, template definitionbiz.Template, snapshot []byte) (string, error) {
	input := struct {
		TenantID, MemberID, ProjectID, SpaceID string
		ProjectRevision                        int64
		Snapshot                               json.RawMessage
	}{
		TenantID: actor.TenantID(), MemberID: actor.MemberID(), ProjectID: projectID, SpaceID: template.SpaceID,
		ProjectRevision: revision, Snapshot: snapshot,
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}
