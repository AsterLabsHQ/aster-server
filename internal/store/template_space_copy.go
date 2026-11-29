package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

type TemplateSpaceCopyInput struct {
	Name          string            `json:"name"`
	TemplateParts *[]string         `json:"templateParts,omitempty"`
	GroupMappings map[string]string `json:"groupMappings,omitempty"`
}

type TemplateSpaceCopyPreview struct {
	SourceSpaceID                string                   `json:"sourceSpaceId"`
	SourceSpaceReleaseRevision   int64                    `json:"sourceSpaceReleaseRevision,omitempty"`
	SourceTemplateID             string                   `json:"sourceTemplateId"`
	SourceTemplateRevision       int64                    `json:"sourceTemplateRevision"`
	SourceIndependentDefinitions bool                     `json:"sourceIndependentDefinitions,omitempty"`
	Name                         string                   `json:"name"`
	WorkItemTypes                int                      `json:"workItemTypes"`
	Fields                       int                      `json:"fields"`
	AggregateFields              int                      `json:"aggregateFields,omitempty"`
	Roles                        int                      `json:"roles"`
	Workflows                    int                      `json:"workflows"`
	Forms                        int                      `json:"forms"`
	Relations                    int                      `json:"relations"`
	Modules                      int                      `json:"modules"`
	TaskTemplates                int                      `json:"taskTemplates"`
	SharedViews                  int                      `json:"sharedViews"`
	AutomationTemplates          int                      `json:"automationTemplates,omitempty"`
	PermissionGroups             []TemplateSpaceCopyGroup `json:"permissionGroups"`
}

type TemplateSpaceCopyResult struct {
	Space    Space    `json:"space"`
	Template Template `json:"template"`
}

func (s *Store) PreviewTemplateSpaceCopy(ctx context.Context, actor Principal, templateID string, revision int64, input TemplateSpaceCopyInput) (TemplateSpaceCopyPreview, error) {
	if err := normalizeTemplateSpaceCopy(templateID, revision, &input); err != nil {
		return TemplateSpaceCopyPreview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TemplateSpaceCopyPreview{}, err
	}
	defer tx.Rollback()
	source, contents, groups, err := prepareTemplateSpaceCopy(ctx, tx, actor, templateID, revision, input, false)
	if err != nil {
		return TemplateSpaceCopyPreview{}, err
	}
	definitions := contents.release.Configuration
	return TemplateSpaceCopyPreview{
		SourceSpaceID: source.SpaceID, SourceSpaceReleaseRevision: source.SpaceReleaseRevision,
		SourceTemplateID: source.ID, SourceTemplateRevision: source.Revision,
		SourceIndependentDefinitions: source.IndependentDefinitions, Name: input.Name,
		WorkItemTypes: len(definitions.Types), Fields: len(definitions.Fields), Roles: len(definitions.Roles),
		AggregateFields: len(definitions.AggregateFields),
		Workflows:       len(definitions.Workflows), Forms: len(definitions.Forms), Relations: len(definitions.Relations),
		Modules: len(contents.config.Modules), TaskTemplates: len(contents.config.TaskTemplates),
		SharedViews: len(contents.views), AutomationTemplates: len(contents.config.AutomationTemplates), PermissionGroups: groups,
	}, tx.Commit()
}

func (s *Store) CopyTemplateToSpace(ctx context.Context, actor Principal, templateID string, revision int64, input TemplateSpaceCopyInput, key string) (TemplateSpaceCopyResult, error) {
	if err := normalizeTemplateSpaceCopy(templateID, revision, &input); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	if key != "" && !configIdentifier.MatchString(key) {
		return TemplateSpaceCopyResult{}, invalid("invalid_idempotency_key", "幂等键须为 1 至 128 个字母、数字、点、下划线或连字符")
	}
	payload, err := json.Marshal(struct {
		TemplateID string
		Revision   int64
		Input      TemplateSpaceCopyInput
	}{templateID, revision, input})
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	digest := sha256.Sum256(payload)
	// A concurrent retry needs a fresh snapshot after acquiring the key.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	if key != "" {
		prior, err := templateSpaceCopyReplay(ctx, tx, actor, key, digest)
		if err != nil {
			return TemplateSpaceCopyResult{}, err
		}
		if prior.Space.ID != "" {
			return prior, tx.Commit()
		}
	}
	source, contents, _, err := prepareTemplateSpaceCopy(ctx, tx, actor, templateID, revision, input, true)
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	target, err := persistTemplateSpaceCopy(ctx, tx, actor, input.Name, source, contents)
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_template_copies
		(tenant_id, target_space_id, target_space_release_revision, target_template_id, target_template_revision,
		 source_space_id, source_space_release_revision, source_template_id, source_template_revision,
		 actor_member_id, idempotency_key, request_hash)
		VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7::bigint,0),$8,$9,$10,NULLIF($11,''),$12)`,
		actor.TenantID, target.Space.ID, target.Template.SpaceReleaseRevision, target.Template.ID, target.Template.Revision,
		source.SpaceID, source.SpaceReleaseRevision, source.ID, source.Revision, actor.MemberID, key, digest[:]); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	return target, tx.Commit()
}

func normalizeTemplateSpaceCopy(templateID string, revision int64, input *TemplateSpaceCopyInput) error {
	if !configIdentifier.MatchString(templateID) {
		return invalid("invalid_template_id", "请提供有效的来源模板标识")
	}
	if revision < 1 {
		return invalid("invalid_revision", "请提供有效的来源模板发布版本号")
	}
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
		return invalid("invalid_space_name", "空间名称须为 1 至 120 字")
	}
	parts := CreateProjectInput{TemplateID: templateID, TemplateParts: input.TemplateParts}
	if err := normalizeProjectTemplateParts(&parts); err != nil {
		return err
	}
	input.TemplateParts = parts.TemplateParts
	if len(input.GroupMappings) == 0 {
		input.GroupMappings = nil
	}
	return nil
}

func prepareTemplateSpaceCopy(ctx context.Context, tx *sql.Tx, actor Principal, templateID string, revision int64, input TemplateSpaceCopyInput, write bool) (Template, projectTemplateContents, []TemplateSpaceCopyGroup, error) {
	if _, builtin := findBuiltinProjectTemplate(templateID); builtin {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return Template{}, projectTemplateContents{}, nil, err
		}
		return Template{}, projectTemplateContents{}, nil, invalidTemplateCopySource()
	}
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, false, false)
	if err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	if root.SpaceID == "" {
		return Template{}, projectTemplateContents{}, nil, invalidTemplateCopySource()
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, root.SpaceID, write); err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	source, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+" AND revision = $3", actor.TenantID, templateID, revision))
	if errors.Is(err, sql.ErrNoRows) {
		err = missing("template_release_not_found", "模板发布版本不存在或无法访问")
	}
	if err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, actor.TenantID, source.SpaceID, source.SpaceReleaseRevision, source.snapshot)
	if err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	contents.views = selectProjectTemplateParts(&contents.config, contents.views, input.TemplateParts)
	groups, err := remapTemplateSpaceCopyGroups(ctx, tx, actor.TenantID, source.SpaceID, &contents, input.GroupMappings, write)
	if err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	definitions := &contents.release.Configuration
	definitions.Revision = 1 // The first copied draft advances from the implicit empty draft.
	if err := normalizeSpaceConfiguration(definitions); err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	// Until the preview supplies all mappings, validate remaining source group
	// references in the source space. The write path never accepts this state.
	groupSpaceID := ""
	if slices.ContainsFunc(groups, func(group TemplateSpaceCopyGroup) bool { return group.MappingRequired }) {
		groupSpaceID = source.SpaceID
	}
	if err := validateSpacePublicationInScope(ctx, tx, actor.TenantID, groupSpaceID, *definitions); err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	if err := contents.validate(); err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	if err := contents.validateAutomationPresets(); err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	if err := validateModuleVisibilityGroups(ctx, tx, actor.TenantID, groupSpaceID, contents.config.Modules); err != nil {
		return Template{}, projectTemplateContents{}, nil, err
	}
	if groups == nil {
		groups = []TemplateSpaceCopyGroup{}
	}
	return source.Template, contents, groups, nil
}

func invalidTemplateCopySource() error {
	return invalid("invalid_template_copy_source", "请选择绑定到来源空间的项目模板")
}

func persistTemplateSpaceCopy(ctx context.Context, tx *sql.Tx, actor Principal, name string, source Template, contents projectTemplateContents) (TemplateSpaceCopyResult, error) {
	space := Space{ID: uuid.NewString(), Name: name, Role: "admin", LifecycleRevision: 1}
	if err := insertSpace(ctx, tx, actor, space.ID, space.Name); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	draft, err := persistSpaceDraft(ctx, tx, actor.TenantID, space.ID, contents.release.Configuration)
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	spaceRelease, err := insertSpaceConfigRelease(ctx, tx, actor, space.ID, draft)
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	contents.release = &spaceRelease
	contents.independent = false
	contents.config.SpaceReleaseRevision = spaceRelease.Revision
	template := Template{
		ID: uuid.NewString(), Name: source.Name, Description: source.Description,
		SpaceID: space.ID, SpaceReleaseRevision: spaceRelease.Revision,
	}
	templateDraft, err := insertProjectTemplateDraft(ctx, tx, actor, template, contents, "", true)
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	stored, err := writeProjectTemplateRelease(ctx, tx, actor.TenantID, templateDraft)
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	if err := appendSpaceProjectTemplatePublished(ctx, tx, actor, stored.ProjectTemplateRelease); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	details := projectTemplateEventData(stored.Template)
	details["templateRevision"] = stored.Revision
	details["sourceSpaceId"] = source.SpaceID
	if source.IndependentDefinitions {
		details["sourceIndependentDefinitions"] = true
	} else {
		details["sourceSpaceReleaseRevision"] = source.SpaceReleaseRevision
	}
	details["sourceTemplateId"], details["sourceTemplateRevision"] = source.ID, source.Revision
	if err := appendSpaceConfigEvent(ctx, tx, actor, space.ID, "space.project_template_copied",
		eventResource{Type: "project_template", ID: stored.ID, Revision: stored.Revision},
		nil, time.Now().UTC().Truncate(time.Microsecond), details, details); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	return TemplateSpaceCopyResult{Space: space, Template: stored.Template}, nil
}

func templateSpaceCopyReplay(ctx context.Context, tx *sql.Tx, actor Principal, key string, digest [32]byte) (TemplateSpaceCopyResult, error) {
	if err := lockCreationKey(ctx, tx, "copy_template_to_space", actor, key); err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	var sourceSpaceID, targetSpaceID, targetTemplateID string
	var targetRevision int64
	var previous []byte
	err := tx.QueryRowContext(ctx, `SELECT source_space_id, target_space_id, target_template_id, target_template_revision, request_hash
		FROM space_template_copies WHERE tenant_id = $1 AND actor_member_id = $2 AND idempotency_key = $3`,
		actor.TenantID, actor.MemberID, key).Scan(&sourceSpaceID, &targetSpaceID, &targetTemplateID, &targetRevision, &previous)
	if errors.Is(err, sql.ErrNoRows) {
		return TemplateSpaceCopyResult{}, nil
	}
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	space, err := requireSpaceAdminPair(ctx, tx, actor, sourceSpaceID, targetSpaceID, true)
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	if !bytes.Equal(digest[:], previous) {
		return TemplateSpaceCopyResult{}, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	stored, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+" AND revision = $3",
		actor.TenantID, targetTemplateID, targetRevision))
	if err != nil {
		return TemplateSpaceCopyResult{}, err
	}
	stored.LifecycleRevision = 1
	return TemplateSpaceCopyResult{Space: space, Template: stored.Template}, nil
}
