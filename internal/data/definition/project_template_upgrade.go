package definition

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

type plannedProjectTemplateUpgrade struct {
	entry  ProjectTemplateUpgradeEntry
	draft  *projectTemplateUpgradeDraft
	digest string
}

func (s *Service) TemplateUpgradeProjects(ctx context.Context, actor definitionbiz.Actor, templateID string) ([]definitionbiz.ProjectTemplateUpgradeProject, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.ProjectTemplateUpgradeProject, error) {
		template, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
		if err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.id,p.name,p.template_revision,p.current_config_revision FROM active_projects p
			WHERE (p.tenant_id,p.template_id,p.space_id)=($1,$2,$3)
			AND (EXISTS (SELECT 1 FROM project_members member
				WHERE (member.tenant_id,member.project_id,member.member_id,member.role)=(p.tenant_id,p.id,$4,'admin'))
			OR EXISTS (SELECT 1 FROM space_effective_members member
				WHERE (member.tenant_id,member.space_id,member.member_id,member.role)=(p.tenant_id,p.space_id,$4,'admin')))
			ORDER BY p.name,p.id`, actor.TenantID(), template.ID, template.SpaceID, actor.MemberID())
		items, err := querySpaceRows(rows, err, func(row scanner) (definitionbiz.ProjectTemplateUpgradeProject, error) {
			var item definitionbiz.ProjectTemplateUpgradeProject
			err := row.Scan(&item.ProjectID, &item.Name, &item.SourceRevision, &item.ProjectRevision)
			return item, err
		})
		if err != nil {
			return nil, err
		}
		return sliceOrEmpty(items), nil
	})
}

func (s *Service) PreviewTemplateUpgrade(ctx context.Context, actor definitionbiz.Actor, templateID string,
	input definitionbiz.ProjectTemplateUpgradeInput,
) (definitionbiz.ProjectTemplateUpgradeResult, error) {
	result, _, err := s.planTemplateUpgradeBatch(ctx, actor, templateID, input)
	return result, err
}

func (s *Service) ApplyTemplateUpgrade(ctx context.Context, actor definitionbiz.Actor, templateID string,
	input definitionbiz.ApplyProjectTemplateUpgradeInput,
) (definitionbiz.ProjectTemplateUpgradeResult, error) {
	if !projectTemplateCaptureHashPattern.MatchString(input.PreviewHash) {
		return definitionbiz.ProjectTemplateUpgradeResult{}, invalid("invalid_template_upgrade_preview", "请提供升级预览摘要")
	}
	result, plans, err := s.planTemplateUpgradeBatch(ctx, actor, templateID, input.ProjectTemplateUpgradeInput)
	if err != nil {
		return definitionbiz.ProjectTemplateUpgradeResult{}, err
	}
	if result.PreviewHash != input.PreviewHash {
		return definitionbiz.ProjectTemplateUpgradeResult{}, conflict("stale_template_upgrade_preview", "项目、草稿或模板已变化，请重新预览升级")
	}
	result.PreviewHash = ""
	for i, planned := range plans {
		if planned.draft == nil || planned.entry.Status == "blocked" {
			continue
		}
		item, err := s.stageTemplateUpgrade(ctx, actor, templateID, result.TemplateRevision, input.Projects[i], planned.digest, input.PublishConflictFree)
		if err != nil {
			item = planned.entry
			if !blockTemplateUpgradeEntry(&item, err) {
				return definitionbiz.ProjectTemplateUpgradeResult{}, err
			}
		}
		result.Projects[i] = item
	}
	return result, nil
}

func (s *Service) planTemplateUpgradeBatch(ctx context.Context, actor definitionbiz.Actor, templateID string,
	input definitionbiz.ProjectTemplateUpgradeInput,
) (definitionbiz.ProjectTemplateUpgradeResult, []plannedProjectTemplateUpgrade, error) {
	if err := validateProjectTemplateUpgradeInput(input); err != nil {
		return definitionbiz.ProjectTemplateUpgradeResult{}, nil, err
	}
	var result definitionbiz.ProjectTemplateUpgradeResult
	var plans []plannedProjectTemplateUpgrade
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		template, target, incoming, err := loadTemplateUpgradeTarget(ctx, tx, actor, templateID, input.TemplateRevision)
		if err != nil {
			return err
		}
		result = definitionbiz.ProjectTemplateUpgradeResult{
			TemplateID:       template.ID,
			TemplateRevision: target,
			Projects:         make([]ProjectTemplateUpgradeEntry, 0, len(input.Projects)),
		}
		plans = make([]plannedProjectTemplateUpgrade, 0, len(input.Projects))
		digests := make([]string, 0, len(input.Projects))
		for _, selected := range input.Projects {
			plan, err := s.planProjectTemplateUpgrade(ctx, tx, actor, template, target, incoming, selected, false)
			if err != nil && !blockTemplateUpgradeEntry(&plan.entry, err) {
				return err
			}
			plans = append(plans, plan)
			result.Projects = append(result.Projects, plan.entry)
			digests = append(digests, plan.digest)
		}
		result.PreviewHash, err = projectTemplateUpgradeDigest(struct {
			Tenant, Member string
			Result         definitionbiz.ProjectTemplateUpgradeResult
			Selections     []ProjectTemplateUpgradeSelection
			Digests        []string
		}{actor.TenantID(), actor.MemberID(), result, input.Projects, digests})
		return err
	})
	return result, plans, err
}

func loadTemplateUpgradeTarget(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, templateID string,
	revision int64,
) (definitionbiz.Template, int64, projectTemplateContents, error) {
	template, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
	if err != nil {
		return definitionbiz.Template{}, 0, projectTemplateContents{}, err
	}
	if revision == 0 {
		revision = template.Revision
	}
	contents, err := readTemplateUpgradeRelease(ctx, tx, actor.TenantID(), template.ID, revision)
	return template, revision, contents, err
}

func readTemplateUpgradeRelease(ctx context.Context, tx *sql.Tx, tenantID, templateID string, revision int64) (projectTemplateContents, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT snapshot FROM project_template_revisions
		WHERE (tenant_id,template_id,revision)=($1,$2,$3)`, tenantID, templateID, revision).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateContents{}, missing("template_release_not_found", "模板发布版本不存在")
	}
	if err != nil {
		return projectTemplateContents{}, err
	}
	return decodeProjectTemplateSnapshot(raw)
}

func validateProjectTemplateUpgradeInput(input definitionbiz.ProjectTemplateUpgradeInput) error {
	if input.TemplateRevision < 0 || len(input.Projects) == 0 || len(input.Projects) > definitionbiz.MaxProjectTemplateUpgradeProjects {
		return invalid("invalid_project_template_upgrade", "请选择 1 至 100 个项目和有效的模板版本")
	}
	seen := make(map[string]bool, len(input.Projects))
	for _, selected := range input.Projects {
		if !configIdentifier.MatchString(selected.ProjectID) || seen[selected.ProjectID] || len(selected.Resolutions) > definitionbiz.MaxProjectTemplateComponents {
			return invalid("invalid_project_template_upgrade", "项目标识和冲突决策须有效且不得重复")
		}
		seen[selected.ProjectID] = true
		for id, resolution := range selected.Resolutions {
			if len(id) == 0 || len(id) > 1024 || strings.ContainsRune(id, 0) || (resolution != "project" && resolution != "template") {
				return invalid("invalid_project_template_upgrade", "请选择有效的冲突项和处理方式")
			}
		}
	}
	return nil
}

func blockTemplateUpgradeEntry(entry *ProjectTemplateUpgradeEntry, err error) bool {
	var issue *Error
	if !errors.As(err, &issue) {
		return false
	}
	entry.Status = "blocked"
	entry.Issues = append(entry.Issues, ConfigurationIssue{Code: issue.Code, Message: issue.Message})
	return true
}

func projectTemplateUpgradeDigest(input any) (string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func selectedTemplateUpgradeConflicts(changes []ProjectTemplateUpgradeChange) []ProjectTemplateUpgradeChange {
	return slices.DeleteFunc(slices.Clone(changes), func(change ProjectTemplateUpgradeChange) bool {
		return change.Action != "conflict" || change.Resolution != ""
	})
}
