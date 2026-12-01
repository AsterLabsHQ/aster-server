package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
)

const MaxProjectTemplateUpgradeProjects = 100

type ProjectTemplateUpgradeProject struct {
	ProjectID       string `json:"projectId"`
	Name            string `json:"name"`
	SourceRevision  int64  `json:"sourceRevision"`
	ProjectRevision int64  `json:"projectRevision"`
}

type ProjectTemplateUpgradeSelection struct {
	ProjectID   string            `json:"projectId"`
	Resolutions map[string]string `json:"resolutions,omitempty"`
}

type ProjectTemplateUpgradeInput struct {
	TemplateRevision int64                             `json:"templateRevision"`
	Projects         []ProjectTemplateUpgradeSelection `json:"projects"`
}

type ApplyProjectTemplateUpgradeInput struct {
	ProjectTemplateUpgradeInput
	PreviewHash         string `json:"previewHash"`
	PublishConflictFree bool   `json:"publishConflictFree,omitempty"`
}

type ProjectTemplateUpgradeResult struct {
	TemplateID       string                        `json:"templateId"`
	TemplateRevision int64                         `json:"templateRevision"`
	Projects         []ProjectTemplateUpgradeEntry `json:"projects"`
	PreviewHash      string                        `json:"previewHash,omitempty"`
}

type ProjectTemplateUpgradeEntry struct {
	ProjectID       string                         `json:"projectId"`
	SourceRevision  int64                          `json:"sourceRevision,omitempty"`
	ProjectRevision int64                          `json:"projectRevision,omitempty"`
	DraftRevision   int64                          `json:"draftRevision,omitempty"`
	Status          string                         `json:"status"`
	Changes         []ProjectTemplateUpgradeChange `json:"changes"`
	Issues          []ConfigurationIssue           `json:"issues"`
}

type projectTemplateUpgradeDraft struct {
	TemplateID          string
	TemplateRevision    int64
	BaseProjectRevision int64
	Contents            projectTemplateContents
	Conflicts           []ProjectTemplateUpgradeChange
	ViewIDs             map[string]string
	ViewBaseRevisions   map[string]int64
}

type plannedProjectTemplateUpgrade struct {
	entry  ProjectTemplateUpgradeEntry
	draft  *projectTemplateUpgradeDraft
	digest string
}

func (s *Store) TemplateUpgradeProjects(ctx context.Context, actor Principal, templateID string) ([]ProjectTemplateUpgradeProject, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	template, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
	if err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, tx, func(row scanner) (ProjectTemplateUpgradeProject, error) {
		var item ProjectTemplateUpgradeProject
		err := row.Scan(&item.ProjectID, &item.Name, &item.SourceRevision, &item.ProjectRevision)
		return item, err
	}, `SELECT p.id,p.name,p.template_revision,p.current_config_revision FROM active_projects p
		WHERE (p.tenant_id,p.template_id,p.space_id)=($1,$2,$3)
		AND (EXISTS (SELECT 1 FROM project_members member
			WHERE (member.tenant_id,member.project_id,member.member_id,member.role)=(p.tenant_id,p.id,$4,'admin'))
		OR EXISTS (SELECT 1 FROM space_effective_members member
			WHERE (member.tenant_id,member.space_id,member.member_id,member.role)=(p.tenant_id,p.space_id,$4,'admin')))
		ORDER BY p.name,p.id`, actor.TenantID, template.ID, template.SpaceID, actor.MemberID)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []ProjectTemplateUpgradeProject{}
	}
	return items, tx.Commit()
}

func (s *Store) PreviewTemplateUpgrade(ctx context.Context, actor Principal, templateID string,
	input ProjectTemplateUpgradeInput) (ProjectTemplateUpgradeResult, error) {
	result, _, err := s.planTemplateUpgradeBatch(ctx, actor, templateID, input)
	return result, err
}

func (s *Store) ApplyTemplateUpgrade(ctx context.Context, actor Principal, templateID string,
	input ApplyProjectTemplateUpgradeInput) (ProjectTemplateUpgradeResult, error) {
	if !projectTemplateCaptureHashPattern.MatchString(input.PreviewHash) {
		return ProjectTemplateUpgradeResult{}, invalid("invalid_template_upgrade_preview", "请提供升级预览摘要")
	}
	result, plans, err := s.planTemplateUpgradeBatch(ctx, actor, templateID, input.ProjectTemplateUpgradeInput)
	if err != nil {
		return ProjectTemplateUpgradeResult{}, err
	}
	if result.PreviewHash != input.PreviewHash {
		return ProjectTemplateUpgradeResult{}, conflict("stale_template_upgrade_preview", "项目、草稿或模板已变化，请重新预览升级")
	}
	result.PreviewHash = ""
	for i, planned := range plans {
		if planned.draft == nil || planned.entry.Status == "blocked" {
			continue
		}
		item, err := s.stageTemplateUpgrade(ctx, actor, templateID, result.TemplateRevision, input.Projects[i], planned.digest, input.PublishConflictFree)
		if err != nil {
			item = planned.entry
			if !item.block(err) {
				return ProjectTemplateUpgradeResult{}, err
			}
		}
		result.Projects[i] = item
	}
	return result, nil
}

func (s *Store) planTemplateUpgradeBatch(ctx context.Context, actor Principal, templateID string,
	input ProjectTemplateUpgradeInput) (ProjectTemplateUpgradeResult, []plannedProjectTemplateUpgrade, error) {
	if err := validateProjectTemplateUpgradeInput(input); err != nil {
		return ProjectTemplateUpgradeResult{}, nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectTemplateUpgradeResult{}, nil, err
	}
	defer tx.Rollback()
	template, target, incoming, err := loadTemplateUpgradeTarget(ctx, tx, actor, templateID, input.TemplateRevision)
	if err != nil {
		return ProjectTemplateUpgradeResult{}, nil, err
	}
	result := ProjectTemplateUpgradeResult{TemplateID: template.ID, TemplateRevision: target,
		Projects: make([]ProjectTemplateUpgradeEntry, 0, len(input.Projects))}
	plans := make([]plannedProjectTemplateUpgrade, 0, len(input.Projects))
	digests := make([]string, 0, len(input.Projects))
	for _, selected := range input.Projects {
		plan, err := planProjectTemplateUpgrade(ctx, tx, actor, template, target, incoming, selected, false)
		if err != nil && !plan.entry.block(err) {
			return ProjectTemplateUpgradeResult{}, nil, err
		}
		plans = append(plans, plan)
		result.Projects = append(result.Projects, plan.entry)
		digests = append(digests, plan.digest)
	}
	result.PreviewHash, err = projectTemplateUpgradeDigest(struct {
		Tenant, Member string
		Result         ProjectTemplateUpgradeResult
		Selections     []ProjectTemplateUpgradeSelection
		Digests        []string
	}{actor.TenantID, actor.MemberID, result, input.Projects, digests})
	if err != nil {
		return ProjectTemplateUpgradeResult{}, nil, err
	}
	return result, plans, tx.Commit()
}

func loadTemplateUpgradeTarget(ctx context.Context, tx *sql.Tx, actor Principal, templateID string,
	revision int64) (Template, int64, projectTemplateContents, error) {
	template, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
	if err != nil {
		return Template{}, 0, projectTemplateContents{}, err
	}
	if revision == 0 {
		revision = template.Revision
	}
	contents, err := readTemplateUpgradeRelease(ctx, tx, actor.TenantID, template.ID, revision)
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

func validateProjectTemplateUpgradeInput(input ProjectTemplateUpgradeInput) error {
	if input.TemplateRevision < 0 || len(input.Projects) == 0 || len(input.Projects) > MaxProjectTemplateUpgradeProjects {
		return invalid("invalid_project_template_upgrade", "请选择 1 至 100 个项目和有效的模板版本")
	}
	seen := make(map[string]bool, len(input.Projects))
	for _, selected := range input.Projects {
		if !configIdentifier.MatchString(selected.ProjectID) || seen[selected.ProjectID] || len(selected.Resolutions) > MaxProjectTemplateComponents {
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

func (entry *ProjectTemplateUpgradeEntry) block(err error) bool {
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

func cloneTemplateUpgradeMap(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	maps.Copy(result, source)
	return result
}

func selectedTemplateUpgradeConflicts(changes []ProjectTemplateUpgradeChange) []ProjectTemplateUpgradeChange {
	return slices.DeleteFunc(slices.Clone(changes), func(change ProjectTemplateUpgradeChange) bool {
		return change.Action != "conflict" || change.Resolution != ""
	})
}
