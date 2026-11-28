package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

type projectSampleRecord struct {
	key   string
	input CreateRecordInput
}

// Owner and link endpoint IDs in a sample are local keys, resolved to this project's record IDs.
type projectTemplateSample struct {
	records []projectSampleRecord
	links   []CreateLinkInput
}

var builtinProjectSamples = map[string]func() projectTemplateSample{
	"software": softwareTemplateSamples,
	"content":  contentTemplateSamples,
}

func projectTemplateOffersSamples(templateID string) bool {
	return builtinProjectSamples[templateID] != nil
}

func projectTemplateSampleTypeIssues(templateID string, types []Type) []ProjectSpaceReleaseIssue {
	factory := builtinProjectSamples[templateID]
	if factory == nil {
		return nil
	}
	disabledNames := make(map[string]string)
	for _, kind := range types {
		if kind.Disabled {
			disabledNames[kind.ID] = kind.Name
		}
	}
	var issues []ProjectSpaceReleaseIssue
	for _, sample := range factory().records {
		if name, disabled := disabledNames[sample.input.TypeID]; disabled {
			issues = append(issues, ProjectSpaceReleaseIssue{Code: workItemTypeDisabledCode,
				Message: "示例数据使用了已停用的工作项类型「" + name + "」。请关闭示例数据选项后重新预检"})
			delete(disabledNames, sample.input.TypeID)
		}
	}
	return issues
}

func seedProjectTemplateSamples(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, revision int64, templateID string) error {
	factory := builtinProjectSamples[templateID]
	if factory == nil {
		return invalid("sample_data_unavailable", "此模板没有示例数据")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	sample := factory()
	recordIDs := make(map[string]string, len(sample.records))
	seeds := make([]string, 0, len(sample.records))
	for _, record := range sample.records {
		input := record.input
		if input.OwnerID != "" {
			var exists bool
			input.OwnerID, exists = recordIDs[input.OwnerID]
			if !exists {
				return fmt.Errorf("sample record %q has an unresolved parent", record.key)
			}
		}
		created, err := createRecordInTransaction(ctx, tx, access, actor, projectID, revision, input)
		if err != nil {
			return err
		}
		recordIDs[record.key] = created.ID
		seeds = append(seeds, created.ID)
	}
	for _, link := range sample.links {
		link.SourceID, link.TargetID = recordIDs[link.SourceID], recordIDs[link.TargetID]
		if err := createLinkInTransaction(ctx, access, link); err != nil {
			return err
		}
	}
	_, err = reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, seeds...)
	return err
}

func softwareTemplateSamples() projectTemplateSample {
	return projectTemplateSample{
		records: []projectSampleRecord{
			{key: "iteration", input: CreateRecordInput{TypeID: "iteration", Title: "示例 · 工作台体验迭代",
				Values: map[string]json.RawMessage{"iteration_goal": json.RawMessage(`"让成员更容易找到自己的工作项"`)}}},
			{key: "requirement", input: CreateRecordInput{TypeID: "requirement", Title: "示例 · 为待办列表增加状态筛选",
				Values: map[string]json.RawMessage{"requirement_priority": json.RawMessage(`"normal"`),
					"requirement_acceptance": json.RawMessage(`"按待处理、进行中和已完成筛选，清除筛选可恢复原列表。"`)}}},
			{key: "bug", input: CreateRecordInput{TypeID: "bug", Title: "示例 · 清除筛选后状态列未恢复",
				Values: map[string]json.RawMessage{"bug_severity": json.RawMessage(`"minor"`),
					"bug_steps": json.RawMessage(`"打开待办列表，选择进行中，再清除筛选，检查状态列。"`)}}},
			{key: "development", input: CreateRecordInput{TypeID: "task", OwnerID: "requirement", Title: "示例 · 实现状态筛选",
				Values: map[string]json.RawMessage{"task_estimate": json.RawMessage(`4`)}}},
			{key: "testing", input: CreateRecordInput{TypeID: "task", OwnerID: "requirement", Title: "示例 · 验收筛选与清除流程",
				Values: map[string]json.RawMessage{"task_estimate": json.RawMessage(`2`)}}},
		},
		links: []CreateLinkInput{
			{RelationID: "iteration_requirement", SourceID: "iteration", TargetID: "requirement"},
			{RelationID: "requirement_bug", SourceID: "requirement", TargetID: "bug"},
		},
	}
}

func contentTemplateSamples() projectTemplateSample {
	return projectTemplateSample{
		records: []projectSampleRecord{
			{key: "shot", input: CreateRecordInput{TypeID: "shot", Title: "示例 · 旅人点亮油灯",
				Values: map[string]json.RawMessage{"shot_code": json.RawMessage(`"SAMPLE-010"`), "shot_frames": json.RawMessage(`120`)}}},
			{key: "character", input: CreateRecordInput{TypeID: "asset", Title: "示例 · 旅人",
				Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)}}},
			{key: "prop", input: CreateRecordInput{TypeID: "asset", Title: "示例 · 油灯",
				Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"prop"`)}}},
			{key: "animation", input: CreateRecordInput{TypeID: "task", OwnerID: "shot", Title: "示例 · 制作点灯动作",
				Values: map[string]json.RawMessage{"task_step": json.RawMessage(`"animation"`)}}},
			{key: "compositing", input: CreateRecordInput{TypeID: "task", OwnerID: "shot", Title: "示例 · 合成灯光与阴影",
				Values: map[string]json.RawMessage{"task_step": json.RawMessage(`"compositing"`)}}},
		},
		links: []CreateLinkInput{
			{RelationID: "cast", SourceID: "shot", TargetID: "character"},
			{RelationID: "props", SourceID: "shot", TargetID: "prop"},
		},
	}
}
