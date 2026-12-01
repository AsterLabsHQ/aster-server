package store

const (
	ReviewIssuesBlockNone = "none"
	ReviewIssuesBlockOpen = "open_issues"
)

type ProjectNodeReviewIssues struct {
	TypeID          string `json:"typeId"`
	RelationID      string `json:"relationId"`
	BlockCompletion string `json:"blockCompletion,omitempty"`
}

func normalizeProjectNodeReviewIssues(issues *ProjectNodeReviewIssues) error {
	if issues == nil {
		return nil
	}
	if issues.BlockCompletion == "" {
		issues.BlockCompletion = ReviewIssuesBlockNone
	}
	if !configIdentifier.MatchString(issues.TypeID) || !configIdentifier.MatchString(issues.RelationID) ||
		(issues.BlockCompletion != ReviewIssuesBlockNone && issues.BlockCompletion != ReviewIssuesBlockOpen) {
		return invalid("invalid_project_node_review_issues", "评审问题须配置有效的工作项类型、关系和完成门禁方式")
	}
	return nil
}

func invalidProjectNodeReviewIssueRelation() error {
	return invalid("invalid_project_review_issue_relation", "评审问题关系须连接使用此流程的工作项类型和问题工作项类型")
}

func projectReviewIssueRelationConnects(relation Relation, sourceTypeID, issueTypeID string) bool {
	return (relation.SourceTypeID == sourceTypeID && relation.TargetTypeID == issueTypeID) ||
		(relation.SourceTypeID == issueTypeID && relation.TargetTypeID == sourceTypeID)
}

func validateProjectNodeReviewIssueReferences(issues *ProjectNodeReviewIssues, types map[string]ProjectWorkItemType,
	relations map[string]Relation) error {
	if issues == nil {
		return nil
	}
	kind := types[issues.TypeID]
	if kind.ID == "" || kind.Disabled || kind.IsTask {
		return invalid("invalid_project_review_issue_type", "评审问题须使用已启用的普通工作项类型")
	}
	relation := relations[issues.RelationID]
	if relation.ID == "" || (relation.SourceTypeID != issues.TypeID && relation.TargetTypeID != issues.TypeID) ||
		types[relation.SourceTypeID].ID == "" || types[relation.TargetTypeID].ID == "" {
		return invalidProjectNodeReviewIssueRelation()
	}
	return nil
}
