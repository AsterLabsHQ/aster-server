package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const (
	moveInvalidFieldMappingCode  = "invalid_move_field_mapping"
	moveInvalidOptionMappingCode = "invalid_move_option_mapping"
	maxRecordMoveOptionMappings  = 500
)

func (input RecordMoveInput) Validate(sourceProjectID, recordID string) error {
	if !fieldConfigIdentifier.MatchString(sourceProjectID) || !fieldConfigIdentifier.MatchString(input.TargetProjectID) {
		return errs.Invalid("invalid_identifier", "请提供有效的项目标识")
	}
	if sourceProjectID == input.TargetProjectID {
		return errs.Invalid("invalid_move_target_project", "目标项目不能与当前项目相同")
	}
	if !ValidWorkItemID(recordID) {
		return errs.Invalid("invalid_record_id", "请提供有效的工作项标识")
	}
	if input.TypeID != "" && !fieldConfigIdentifier.MatchString(input.TypeID) {
		return errs.Invalid("invalid_identifier", "请提供有效的目标工作项类型标识")
	}
	if err := validateFieldMappingInput(input.FieldMapping, moveInvalidFieldMappingCode); err != nil {
		return err
	}
	if len(input.OptionMapping) > maxRecordMoveOptionMappings {
		return errs.Invalid(moveInvalidOptionMappingCode, "选项映射数量超出限制")
	}
	seen := make(map[[2]string]bool, len(input.OptionMapping))
	for _, mapping := range input.OptionMapping {
		key := [2]string{mapping.SourceFieldID, mapping.SourceOptionID}
		if !fieldConfigIdentifier.MatchString(mapping.SourceFieldID) ||
			!fieldConfigIdentifier.MatchString(mapping.SourceOptionID) ||
			!fieldConfigIdentifier.MatchString(mapping.TargetOptionID) || seen[key] {
			return errs.Invalid(moveInvalidOptionMappingCode, "选项映射须包含有效的字段与选项标识且不能重复")
		}
		seen[key] = true
	}
	return nil
}

func RequireMoveProjects(sourceWritable, targetWritable bool, sourceConfig, targetConfig int64) error {
	if !sourceWritable || !targetWritable {
		return errs.Forbidden("project_read_only", "当前成员没有项目写权限")
	}
	if sourceConfig == 0 || targetConfig == 0 {
		return errs.Conflict("project_unpublished", "项目配置尚未发布")
	}
	return nil
}

func ValidateMoveProof(revision WorkItemRevision, previewHash, key string) error {
	if !revision.Valid() {
		return errs.Invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	if !WorkItemRevision(previewHash).Valid() {
		return errs.Invalid("invalid_record_move_preview", "请提供有效的移动预览摘要")
	}
	if len(key) > 128 {
		return errs.Invalid("invalid_idempotency_key", "幂等键最多 128 字节")
	}
	return nil
}

func (input RecordMoveInput) CopyComments() bool {
	return input.IncludeComments == nil || *input.IncludeComments
}

func (input RecordMoveInput) normalized() RecordMoveInput {
	include := input.CopyComments()
	input.IncludeComments = &include
	return input
}

func (input RecordMoveInput) RequestDigest(recordID string, revision WorkItemRevision, previewHash string) ([sha256.Size]byte, error) {
	payload, err := json.Marshal(struct {
		RecordMoveInput
		RecordID    string
		Revision    WorkItemRevision
		PreviewHash string
	}{input.normalized(), recordID, revision, previewHash})
	return sha256.Sum256(payload), err
}

func (input RecordMoveInput) TargetKind(source configmodel.ProjectWorkItemType, target configmodel.ProjectDefinition) configmodel.ProjectWorkItemType {
	var disabled configmodel.ProjectWorkItemType
	for _, kind := range target.Types {
		if input.TypeID != "" {
			if kind.ID == input.TypeID {
				return kind
			}
			continue
		}
		if source.Key != "" && kind.Key == source.Key {
			if !kind.Disabled {
				return kind
			}
			if disabled.ID == "" {
				disabled = kind
			}
		}
	}
	return disabled
}

type MoveSourceState struct {
	Deleted           bool
	Admin             bool
	ParentVisible     bool
	HasActiveChildren bool
}

func NewRecordMovePreview(before Record, source, target configmodel.ProjectWorkItemType, state MoveSourceState) RecordMovePreview {
	p := RecordMovePreview{
		MappedFields:     []RecordTypeChangeFieldMappingPreview{},
		DroppedFieldIDs:  []string{},
		DroppedOptions:   []RecordMoveDroppedOption{},
		MissingFieldIDs:  []string{},
		DroppedMemberIDs: []string{},
		Blockers:         []configmodel.ConfigurationIssue{},
	}
	if state.Deleted {
		p.block("record_move_deleted", "回收站中的工作项无法跨项目移动")
	}
	if before.ArchivedAt != nil {
		p.block("record_move_archived", "已归档的工作项无法跨项目移动")
	}
	mutableErr := RequireRecordMutable(before.Termination != nil, before.Freeze != nil)
	switch {
	case errs.HasCode(mutableErr, "record_terminated"):
		p.block("record_move_terminated", "已终止的工作项无法跨项目移动")
	case errs.HasCode(mutableErr, "record_frozen"):
		p.block("record_move_frozen", "已冻结的工作项无法跨项目移动")
	}
	if !state.Deleted && before.ArchivedAt == nil && before.Termination == nil {
		category := StatusCategory(before.Workflow, before.Status)
		if category == "done" {
			p.block("record_move_already_completed", "已完成的工作项无法跨项目移动")
		}
		if source.Sprint != nil && len(source.Sprint.ItemRelationIDs) > 0 && category == "in_progress" {
			p.block("record_move_active_sprint", "进行中的迭代不能跨项目移动")
		}
	}
	if before.OwnerID != "" {
		if state.Admin || state.ParentVisible {
			p.block("record_move_subtask", "子任务不能跨项目移动")
		} else {
			p.blockHidden()
		}
	}
	if state.HasActiveChildren {
		if state.Admin {
			p.block("record_move_has_active_subtasks", "请先完成、终止或归档此工作项下尚未结束的子任务")
		} else {
			p.blockHidden()
		}
	}
	if target.ID == "" {
		p.block("record_move_target_type_missing", "目标项目中不存在可用的目标工作项类型")
	} else {
		p.TargetType = &RecordMoveTargetType{ID: target.ID, Key: target.Key, Name: target.Name}
		if target.Disabled {
			p.block("record_move_target_type_disabled", "目标工作项类型已停用，无法移动到此类型")
		}
	}
	return p
}

func (p *RecordMovePreview) block(code, message string) {
	p.Blockers = append(p.Blockers, configmodel.ConfigurationIssue{Code: code, Message: message})
}

// A hidden parent, child or required field must give the same answer.
func (p *RecordMovePreview) blockHidden() {
	if !slices.ContainsFunc(p.Blockers, func(issue configmodel.ConfigurationIssue) bool { return issue.Code == "record_move_blocked" }) {
		p.block("record_move_blocked", "此工作项当前存在依赖或状态限制，暂时无法跨项目移动")
	}
}

func (p *RecordMovePreview) CheckCreation(err error) error {
	switch {
	case errs.HasCode(err, "business_line_required"), errs.HasCode(err, "business_line_default_unavailable"), errs.HasCode(err, "business_line_default_ambiguous"):
		p.block("record_move_business_line_required", "目标创建表单需要可用的业务线")
	case errs.HasCode(err, "create_form_required_role"):
		p.block("record_move_required_role_missing", "目标创建表单要求为必填角色分配成员")
	case errs.HasCode(err, "record_visibility_rule_forbidden"):
		p.block("record_move_target_audience_forbidden", "目标项目中的新工作项对当前成员不可见")
	case errs.HasCode(err, "cross_space_field_required"), errs.HasCode(err, "cross_space_field_unbound"):
		p.block("record_move_missing_required_fields", "目标类型还有必填字段未填写")
	default:
		return err
	}
	return nil
}

func (input RecordMoveInput) WritableFields(fields map[string]configmodel.Field, readable, writable map[string]bool) (map[string]configmodel.Field, error) {
	for _, mapping := range input.FieldMapping {
		if !readable[mapping.TargetFieldID] {
			return nil, errs.Invalid(moveInvalidFieldMappingCode, invalidFieldMappingMessage)
		}
		if !writable[mapping.TargetFieldID] {
			return nil, errs.Forbidden("field_write_forbidden", "当前成员无权在创建时写入目标字段")
		}
	}
	allowed := make(map[string]configmodel.Field, len(fields))
	for id, field := range fields {
		if writable[id] {
			allowed[id] = field
		}
	}
	return allowed, nil
}

func (p *RecordMovePreview) PlanCreation(before Record, cfg RecordCopyContext, fields MoveFieldPlan,
	form *configmodel.ProjectForm, readable map[string]bool, sameSpace bool,
) CreateWorkItemInput {
	p.MappedFields = fields.Previews
	p.DroppedFieldIDs = fields.DroppedFieldIDs
	p.DroppedOptions = fields.DroppedOptions
	p.DroppedMemberIDs = fields.DroppedMemberIDs
	input := copyRecordHeader(before, cfg.Kind.ID, cfg.ActiveMembers)
	input.Values = fields.Values
	line := before.BusinessLineID
	if !sameSpace {
		line = ""
	}
	lineID, routing := cfg.businessLine(line)
	input.BusinessLineID = lineID
	recordDropped := func(ids []string) {
		for _, id := range ids {
			if !cfg.ActiveMembers[id] {
				p.DroppedMemberIDs = append(p.DroppedMemberIDs, id)
			}
		}
	}
	recordDropped(before.AssigneeIDs)
	if cfg.Admin {
		// Source role IDs belong to the pinned workflow of the original.
		byKey := make(map[string][]string)
		for _, role := range before.RoleDefinitions {
			if role.Key != "" {
				byKey[role.Key] = before.RoleAssignments[role.ID]
			}
		}
		byID := make(map[string][]string)
		for _, role := range ProjectWorkflowRoleDefinitions(cfg.Definition, cfg.Kind) {
			if members := byKey[role.Key]; len(members) > 0 {
				recordDropped(members)
				byID[role.ID] = members
			}
		}
		cfg.copyRoles(&input, byID, routing)
	}
	slices.Sort(p.DroppedMemberIDs)
	p.DroppedMemberIDs = slices.Compact(p.DroppedMemberIDs)

	values := copyValuesWithDefaults(input.Values, cfg.Kind)
	missing := MissingTypeChangeFields(form, cfg.Kind, ProjectTypeFields(cfg.Definition, cfg.Kind), values)
	for _, id := range missing {
		if cfg.Admin || readable[id] {
			p.MissingFieldIDs = append(p.MissingFieldIDs, id)
		} else {
			p.blockHidden()
		}
	}
	if len(p.MissingFieldIDs) > 0 {
		p.block("record_move_missing_required_fields", "目标类型还有必填字段未填写")
	}
	return input
}

func MoveFollowers(ids []string, active map[string]bool, actorID string, admin bool) []string {
	var kept []string
	for _, id := range ids {
		if active[id] && (admin || id == actorID) {
			kept = append(kept, id)
		}
	}
	return kept
}

type MoveCommentRevision struct {
	ID               string
	AuthorMemberID   string
	Revision         int64
	MentionMemberIDs []string
	ParentCommentID  string `json:",omitempty"`
	Deleted          bool   `json:",omitempty"`
}

// A reply consumes a second slot only when its root has not been selected.
func SelectMoveComments(newest []RecordComment, liveCount int) ([]RecordComment, int) {
	roots := make(map[string]bool)
	for _, item := range newest {
		if item.ParentCommentID == "" {
			roots[item.ID] = true
		}
	}
	selected := make(map[string]bool)
	for _, item := range newest {
		if len(selected) == MaxMoveComments {
			break
		}
		if item.Deleted {
			continue
		}
		if parent := item.ParentCommentID; parent != "" && !selected[parent] {
			if !roots[parent] || len(selected)+2 > MaxMoveComments {
				continue
			}
			selected[parent] = true
		}
		selected[item.ID] = true
	}
	// Roots must exist before their replies even when timestamps tie.
	result := make([]RecordComment, 0, len(selected))
	for _, reply := range []bool{false, true} {
		for i := len(newest) - 1; i >= 0; i-- {
			item := newest[i]
			if !selected[item.ID] || (item.ParentCommentID != "") != reply {
				continue
			}
			if !item.Deleted {
				liveCount--
			}
			result = append(result, item)
		}
	}
	return result, liveCount
}

// A preview commits to thread structure and revisions without reading bodies or reactions.
func MoveCommentRevisions(items []RecordComment, active map[string]bool) []MoveCommentRevision {
	revisions := make([]MoveCommentRevision, len(items))
	for i, item := range items {
		mentions := slices.DeleteFunc(slices.Clone(item.MentionMemberIDs), func(id string) bool { return !active[id] })
		revisions[i] = MoveCommentRevision{
			ID: item.ID, AuthorMemberID: item.AuthorMemberID, Revision: item.Revision,
			ParentCommentID: item.ParentCommentID, Deleted: item.Deleted, MentionMemberIDs: mentions,
		}
	}
	return revisions
}

type MovePreviewFacts struct {
	TenantID, MemberID                 string
	SourceAdmin, TargetAdmin           bool
	SourceProjectID, SourceID          string
	SourceConfigRev, TargetConfigRev   int64
	SourceSpaceID, TargetSpaceID       string
	SourceRevision                     WorkItemRevision
	Request                            RecordMoveInput
	Creation                           CreateWorkItemInput
	WorkflowID, Status, BusinessLineID string
	Roles, NodeAssignees               map[string][]string
	Followers                          []string
	Comments                           []MoveCommentRevision
}

func (p *RecordMovePreview) Seal(facts MovePreviewFacts) error {
	p.CanMove, p.PreviewHash = false, ""
	if len(p.Blockers) > 0 {
		return nil
	}
	facts.Request = facts.Request.normalized()
	payload, err := json.Marshal(struct {
		Version string
		MovePreviewFacts
		Preview RecordMovePreview
	}{"record-move-v1", facts, *p})
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	p.PreviewHash = hex.EncodeToString(sum[:])
	p.CanMove = true
	return nil
}

func (p RecordMovePreview) RequireProof(hash string) error {
	if !p.CanMove || p.PreviewHash == "" || p.PreviewHash != hash {
		return StaleMovePreview()
	}
	return nil
}

func StaleMovePreview() error {
	return errs.Conflict("stale_record_move_preview", "移动预览已过期，请重新预览")
}

// A field or option can disappear between a valid preview and its replay under lock.
func MoveRecheckError(err error) error {
	if errs.HasCode(err, moveInvalidFieldMappingCode) || errs.HasCode(err, moveInvalidOptionMappingCode) {
		return StaleMovePreview()
	}
	return err
}
