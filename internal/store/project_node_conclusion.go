package store

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	NodeConclusionPassed  = "passed"
	NodeConclusionFailed  = "failed"
	NodeConclusionNeutral = "neutral"

	NodeConclusionCommentNone     = "none"
	NodeConclusionCommentOptional = "optional"
	NodeConclusionCommentRequired = "required"

	NodeConclusionOverallRule        = "rule"
	NodeConclusionOverallIndependent = "independent"

	NodeConclusionMoreThan  = "more_than"
	NodeConclusionAtLeast   = "at_least"
	NodeConclusionVeto      = "veto"
	NodeConclusionUnanimous = "unanimous"

	NodeConclusionRuleSourcePersonal = "personal"
	NodeConclusionRuleSourceElements = "elements"

	NodeConclusionSourceSingle      = "single"
	NodeConclusionSourceRule        = "rule"
	NodeConclusionSourceIndependent = "independent"
	NodeConclusionSourceOverride    = "override"

	maxNodeConclusionComment = 1000
)

// ProjectNodeConclusion asks each node owner for a personal conclusion and derives the node's
// overall conclusion from them, as a review node does.
type ProjectNodeConclusion struct {
	Options          []ProjectNodeConclusionOption `json:"options"`
	Comment          string                        `json:"comment"`
	Overall          string                        `json:"overall,omitempty"`
	Rules            []ProjectNodeConclusionRule   `json:"rules,omitempty"`
	FallbackOptionID string                        `json:"fallbackOptionId,omitempty"`
	RequirePass      bool                          `json:"requirePass,omitempty"`
}

type ProjectNodeConclusionOption struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
}

// ProjectNodeConclusionRule matches personal options or generated review elements' outcomes.
// Rules are evaluated in order and the first match decides.
type ProjectNodeConclusionRule struct {
	OptionID             string   `json:"optionId"`
	WhenOptionIDs        []string `json:"whenOptionIds"`
	Comparison           string   `json:"comparison"`
	Percent              *int     `json:"percent,omitempty"`
	Quorum               *int     `json:"quorum,omitempty"`
	Source               string   `json:"source,omitempty"`
	RequiredElementsOnly bool     `json:"requiredElementsOnly,omitempty"`
}

// Eligible counts include every applicable, attached conclusion-bound element,
// including those that have yet to record a result. Outcome slices hold only results.
type recordNodeConclusionEvidence struct {
	Elements                 []string
	ElementsEligible         int
	RequiredElements         []string
	RequiredElementsEligible int
}

func (evidence *recordNodeConclusionEvidence) addElementOutcome(outcome string, requiresCompletion bool) {
	evidence.ElementsEligible++
	if requiresCompletion {
		evidence.RequiredElementsEligible++
	}
	if !validNodeConclusionOutcome(outcome) {
		return
	}
	evidence.Elements = append(evidence.Elements, outcome)
	if requiresCompletion {
		evidence.RequiredElements = append(evidence.RequiredElements, outcome)
	}
}

// RecordNodeConclusion is the overall conclusion of one node attempt.
type RecordNodeConclusion struct {
	OptionID          string    `json:"optionId"`
	Outcome           string    `json:"outcome"`
	Source            string    `json:"source"`
	DecidedAt         time.Time `json:"decidedAt"`
	DecidedByMemberID string    `json:"decidedByMemberId"`
	// Blocked marks an overall failure that kept a requirePass node open.
	Blocked bool `json:"blocked,omitempty"`
}

func invalidProjectNodeConclusion(message string) error {
	return invalid("invalid_project_node_conclusion", message)
}

func cloneProjectNodeConclusion(conclusion *ProjectNodeConclusion) *ProjectNodeConclusion {
	if conclusion == nil {
		return nil
	}
	cloned := *conclusion
	cloned.Options = slices.Clone(conclusion.Options)
	cloned.Rules = make([]ProjectNodeConclusionRule, len(conclusion.Rules))
	for i, rule := range conclusion.Rules {
		cloned.Rules[i] = rule
		cloned.Rules[i].WhenOptionIDs = slices.Clone(rule.WhenOptionIDs)
		if rule.Percent != nil {
			percent := *rule.Percent
			cloned.Rules[i].Percent = &percent
		}
		if rule.Quorum != nil {
			quorum := *rule.Quorum
			cloned.Rules[i].Quorum = &quorum
		}
	}
	if len(cloned.Rules) == 0 {
		cloned.Rules = nil
	}
	return &cloned
}

// normalizeProjectNodeConclusion validates the configuration against the node's completion mode.
func normalizeProjectNodeConclusion(conclusion *ProjectNodeConclusion, completion string) error {
	if conclusion == nil {
		return nil
	}
	if completion != "any" && completion != "all" {
		return invalidProjectNodeConclusion("节点完成结论须配置在由负责人确认的节点")
	}
	if len(conclusion.Options) < 2 || len(conclusion.Options) > 10 {
		return invalidProjectNodeConclusion("节点完成结论须配置 2 至 10 个选项")
	}
	options := make(map[string]ProjectNodeConclusionOption, len(conclusion.Options))
	completable := false
	for i := range conclusion.Options {
		option := &conclusion.Options[i]
		option.Name = strings.TrimSpace(option.Name)
		if !configIdentifier.MatchString(option.ID) || options[option.ID].ID != "" || !configText(option.Name, 40) {
			return invalidProjectNodeConclusion("结论选项须有唯一标识和 1 至 40 字的名称")
		}
		switch option.Outcome {
		case NodeConclusionPassed, NodeConclusionNeutral:
			completable = true
		case NodeConclusionFailed:
		default:
			return invalidProjectNodeConclusion("结论选项须标记为通过、未通过或中性")
		}
		options[option.ID] = *option
	}
	if !completable {
		return invalidProjectNodeConclusion("至少一个结论选项须标记为通过或中性")
	}
	if conclusion.Comment == "" {
		conclusion.Comment = NodeConclusionCommentOptional
	}
	switch conclusion.Comment {
	case NodeConclusionCommentNone, NodeConclusionCommentOptional, NodeConclusionCommentRequired:
	default:
		return invalidProjectNodeConclusion("请选择不展示、选填或必填完成意见")
	}
	if completion == "any" {
		if conclusion.Overall != "" || len(conclusion.Rules) != 0 || conclusion.FallbackOptionID != "" {
			return invalidProjectNodeConclusion("任一负责人确认的节点以确认人的个人结论为整体结论，无需配置汇总方式")
		}
		return nil
	}
	switch conclusion.Overall {
	case NodeConclusionOverallIndependent:
		if len(conclusion.Rules) != 0 || conclusion.FallbackOptionID != "" {
			return invalidProjectNodeConclusion("独立填写整体结论时无需配置汇总规则")
		}
		conclusion.Rules = nil
		return nil
	case NodeConclusionOverallRule:
	default:
		return invalidProjectNodeConclusion("会签节点须选择独立填写或按规则汇总整体结论")
	}
	if len(conclusion.Rules) < 1 || len(conclusion.Rules) > 10 {
		return invalidProjectNodeConclusion("按规则汇总须配置 1 至 10 条规则")
	}
	if options[conclusion.FallbackOptionID].ID == "" {
		return invalidProjectNodeConclusion("请选择所有规则都未命中时的整体结论")
	}
	for i := range conclusion.Rules {
		rule := &conclusion.Rules[i]
		rule.WhenOptionIDs = sliceOrEmpty(rule.WhenOptionIDs)
		if err := validateProjectNodeConclusionRule(*rule, options); err != nil {
			return err
		}
	}
	return nil
}

func validateProjectNodeConclusionRule(rule ProjectNodeConclusionRule, options map[string]ProjectNodeConclusionOption) error {
	if options[rule.OptionID].ID == "" || len(rule.WhenOptionIDs) == 0 {
		return invalidProjectNodeConclusion("汇总规则须选择整体结论和至少一个匹配条件")
	}
	switch rule.Source {
	case "", NodeConclusionRuleSourcePersonal:
		if rule.RequiredElementsOnly {
			return invalidProjectNodeConclusion("仅按评审要素汇总的规则可以只统计必需要素")
		}
	case NodeConclusionRuleSourceElements:
	default:
		return invalidProjectNodeConclusion("汇总规则的结论来源须为个人或评审要素")
	}
	if rule.Quorum != nil && *rule.Quorum <= 0 {
		return invalidProjectNodeConclusion("汇总规则的最少票数须为正整数")
	}
	switch rule.Comparison {
	case NodeConclusionMoreThan, NodeConclusionAtLeast:
		if rule.Percent == nil || *rule.Percent < 0 || *rule.Percent > 100 ||
			(rule.Comparison == NodeConclusionMoreThan && *rule.Percent == 100) {
			return invalidProjectNodeConclusion("比例规则须填写 0 至 100 的有效比例，超过规则不能使用 100")
		}
	case NodeConclusionVeto, NodeConclusionUnanimous:
		if rule.Percent != nil {
			return invalidProjectNodeConclusion("一票否决和全票规则无需填写比例")
		}
	default:
		return invalidProjectNodeConclusion("汇总规则须选择超过、至少、一票否决或全票")
	}
	seen := make(map[string]bool, len(rule.WhenOptionIDs))
	for _, id := range rule.WhenOptionIDs {
		valid := options[id].ID != ""
		if rule.Source == NodeConclusionRuleSourceElements {
			valid = validNodeConclusionOutcome(id)
		}
		if !valid || seen[id] {
			return invalidProjectNodeConclusion("汇总规则须引用此来源有效且不重复的结论")
		}
		seen[id] = true
	}
	return nil
}

func validNodeConclusionOutcome(outcome string) bool {
	return outcome == NodeConclusionPassed || outcome == NodeConclusionFailed || outcome == NodeConclusionNeutral
}

func (conclusion *ProjectNodeConclusion) hasElementRules() bool {
	return conclusion != nil && slices.ContainsFunc(conclusion.Rules, func(rule ProjectNodeConclusionRule) bool {
		return rule.Source == NodeConclusionRuleSourceElements
	})
}

func validateProjectNodeConclusionElements(node ProjectWorkflowNode) error {
	if !node.Conclusion.hasElementRules() {
		return nil
	}
	if plan := node.PlanDeliverables; plan == nil || !slices.ContainsFunc(plan.Generate, func(entry ProjectPlanDeliverableGeneration) bool {
		return entry.ConclusionNodeID != ""
	}) {
		return invalidProjectNodeConclusion("按评审要素汇总时，节点须配置至少一个绑定结论的评审要素")
	}
	return nil
}

func (conclusion ProjectNodeConclusion) option(id string) (ProjectNodeConclusionOption, bool) {
	index := slices.IndexFunc(conclusion.Options, func(option ProjectNodeConclusionOption) bool { return option.ID == id })
	if index < 0 {
		return ProjectNodeConclusionOption{}, false
	}
	return conclusion.Options[index], true
}

// evaluate applies the ordered rules to the effective evidence of one attempt.
func (conclusion ProjectNodeConclusion) evaluate(personal []string, evidence recordNodeConclusionEvidence) string {
	for _, rule := range conclusion.Rules {
		results, eligible := personal, len(personal)
		if rule.Source == NodeConclusionRuleSourceElements {
			results, eligible = evidence.Elements, evidence.ElementsEligible
			if rule.RequiredElementsOnly {
				results, eligible = evidence.RequiredElements, evidence.RequiredElementsEligible
			}
		}
		if len(results) == 0 || (rule.Quorum != nil && len(results) < *rule.Quorum) {
			continue
		}
		matched := 0
		for _, id := range results {
			if slices.Contains(rule.WhenOptionIDs, id) {
				matched++
			}
		}
		if rule.matches(matched, len(results), eligible) {
			return rule.OptionID
		}
	}
	return conclusion.FallbackOptionID
}

func (rule ProjectNodeConclusionRule) matches(matched, resolved, eligible int) bool {
	switch rule.Comparison {
	case NodeConclusionVeto:
		return matched > 0
	case NodeConclusionUnanimous:
		return matched == resolved && resolved == eligible
	case NodeConclusionMoreThan, NodeConclusionAtLeast:
		// Compare integers so 1 of 3 is never rounded to 33%.
		share, threshold := matched*100, *rule.Percent*resolved
		return share > threshold || (rule.Comparison == NodeConclusionAtLeast && share == threshold && matched > 0)
	default:
		return false
	}
}

func validNodeConclusionComment(comment string) bool {
	return !strings.ContainsRune(comment, 0) && utf8.RuneCountInString(comment) <= maxNodeConclusionComment
}

// checkPersonal validates a personal conclusion and its comment.
func (conclusion ProjectNodeConclusion) checkPersonal(optionID, comment string) error {
	if _, ok := conclusion.option(optionID); !ok {
		return invalid("node_conclusion_required", "请选择本节点的个人完成结论")
	}
	switch {
	case !validNodeConclusionComment(comment):
		return invalid("invalid_node_conclusion_comment", "完成意见最多 1000 字")
	case conclusion.Comment == NodeConclusionCommentNone && comment != "":
		return invalid("invalid_node_conclusion_comment", "本节点不填写完成意见")
	case conclusion.Comment == NodeConclusionCommentRequired && comment == "":
		return invalid("node_conclusion_comment_required", "请填写完成意见")
	}
	return nil
}

// recordNodePersonalConclusions lists the conclusions that decide the attempt when memberID
// submits optionID: the other eligible members' current votes, then the submitter's choice.
func recordNodePersonalConclusions(attempt RecordNodeAttempt, eligible map[string]bool, memberID, optionID string) []string {
	personal := make([]string, 0, len(attempt.Votes)+1)
	for _, vote := range attempt.Votes {
		if vote.RevokedAt == nil && vote.MemberID != memberID && eligible[vote.MemberID] && vote.ConclusionID != "" {
			personal = append(personal, vote.ConclusionID)
		}
	}
	return append(personal, optionID)
}

// decideRecordNodeConclusion derives the overall conclusion of an attempt whose votes are complete.
func decideRecordNodeConclusion(node ProjectWorkflowNode, attempt RecordNodeAttempt, eligible map[string]bool, memberID string,
	input RecordNodeActionInput, overriding bool, now time.Time, evidence recordNodeConclusionEvidence) (*RecordNodeConclusion, error) {
	config := *node.Conclusion
	decided := func(optionID, source string) (*RecordNodeConclusion, error) {
		option, ok := config.option(optionID)
		if !ok {
			return nil, invalid("node_overall_conclusion_required", "请选择本节点的整体结论")
		}
		return &RecordNodeConclusion{OptionID: option.ID, Outcome: option.Outcome, Source: source,
			DecidedAt: now, DecidedByMemberID: memberID}, nil
	}
	if overriding {
		return decided(input.OverallConclusionID, NodeConclusionSourceOverride)
	}
	personal := recordNodePersonalConclusions(attempt, eligible, memberID, input.ConclusionID)
	usesRulesWithSingleOwner := slices.ContainsFunc(config.Rules, func(rule ProjectNodeConclusionRule) bool {
		return rule.Source == NodeConclusionRuleSourceElements || rule.Quorum != nil ||
			rule.Comparison == NodeConclusionVeto || rule.Comparison == NodeConclusionUnanimous
	})
	single := node.Completion == "any" || (len(personal) == 1 && !usesRulesWithSingleOwner)
	if single || config.Overall == NodeConclusionOverallRule {
		if input.OverallConclusionID != "" {
			return nil, invalid("invalid_node_overall_conclusion", "本节点的完成规则会确定整体结论，无需另行选择")
		}
		if single {
			return decided(input.ConclusionID, NodeConclusionSourceSingle)
		}
		return decided(config.evaluate(personal, evidence), NodeConclusionSourceRule)
	}
	return decided(input.OverallConclusionID, NodeConclusionSourceIndependent)
}

// checkRecordNodeConclusion validates the conclusion part of a confirmation and reports whether the
// node completes. A complete vote whose overall conclusion fails a requirePass node is recorded,
// but the attempt stays open until an owner changes their conclusion or the node is returned.
func checkRecordNodeConclusion(node ProjectWorkflowNode, attempt RecordNodeAttempt, eligible map[string]bool, memberID string,
	input RecordNodeActionInput, alreadyConfirmed, votesComplete, overriding bool, now time.Time, evidence recordNodeConclusionEvidence) (*RecordNodeConclusion, bool, error) {
	config := node.Conclusion
	if config == nil {
		if input.ConclusionID != "" || input.Comment != "" || input.OverallConclusionID != "" {
			return nil, false, invalid("invalid_node_conclusion", "本节点未配置完成结论")
		}
		return nil, votesComplete, nil
	}
	if overriding {
		if input.ConclusionID != "" || input.Comment != "" {
			return nil, false, invalid("invalid_node_conclusion", "代为完成节点时只需选择整体结论")
		}
	} else if err := config.checkPersonal(input.ConclusionID, input.Comment); err != nil {
		return nil, false, err
	}
	if !votesComplete {
		if input.OverallConclusionID != "" {
			return nil, false, invalid("invalid_node_overall_conclusion", "整体结论在最后一位负责人确认时填写")
		}
		return nil, false, nil
	}
	conclusion, err := decideRecordNodeConclusion(node, attempt, eligible, memberID, input, overriding, now, evidence)
	if err != nil {
		return nil, false, err
	}
	if overriding || !config.RequirePass || conclusion.Outcome != NodeConclusionFailed {
		return conclusion, true, nil
	}
	conclusion.Blocked = true
	if alreadyConfirmed {
		index := slices.IndexFunc(attempt.Votes, func(vote RecordNodeVote) bool { return vote.MemberID == memberID && vote.RevokedAt == nil })
		if index >= 0 && attempt.Votes[index].ConclusionID == input.ConclusionID && attempt.Votes[index].Comment == input.Comment &&
			attempt.Conclusion != nil && attempt.Conclusion.Blocked && attempt.Conclusion.OptionID == conclusion.OptionID {
			return nil, false, conflict("node_conclusion_unchanged", "整体结论仍未通过，请调整个人结论或退回节点")
		}
	}
	return conclusion, false, nil
}

// previewRecordNodeConclusion reports which personal conclusions would complete the node if
// memberID confirmed now, and whether that confirmation must also choose the overall conclusion.
func previewRecordNodeConclusion(node ProjectWorkflowNode, attempt RecordNodeAttempt, eligible map[string]bool, memberID string,
	votesComplete bool, evidence recordNodeConclusionEvidence) (completing []string, overallRequired bool) {
	config := node.Conclusion
	if config == nil || !votesComplete {
		return nil, false
	}
	others := len(recordNodePersonalConclusions(attempt, eligible, memberID, "")) - 1
	if node.Completion == "all" && others > 0 && config.Overall == NodeConclusionOverallIndependent {
		for _, option := range config.Options {
			completing = append(completing, option.ID)
		}
		return completing, true
	}
	for _, option := range config.Options {
		conclusion, err := decideRecordNodeConclusion(node, attempt, eligible, memberID,
			RecordNodeActionInput{ConclusionID: option.ID}, false, time.Time{}, evidence)
		if err == nil && (!config.RequirePass || conclusion.Outcome != NodeConclusionFailed) {
			completing = append(completing, option.ID)
		}
	}
	return completing, false
}

// normalizeProjectNodeEdgeConclusions checks the shape of a conclusion branch. The options are
// checked against the source node once node resources are resolved.
func normalizeProjectNodeEdgeConclusions(edge *ProjectNodeEdge) error {
	if len(edge.ConclusionIDs) == 0 {
		edge.ConclusionIDs = nil
		return nil
	}
	if edge.Condition != nil || edge.Otherwise || len(edge.ConclusionIDs) > 10 {
		return invalid("invalid_project_node_edge_conclusion", "按结论分支的连线不能同时配置字段条件或兜底，最多选择 10 个结论")
	}
	seen := make(map[string]bool, len(edge.ConclusionIDs))
	for _, id := range edge.ConclusionIDs {
		if !configIdentifier.MatchString(id) || seen[id] {
			return invalid("invalid_project_node_edge_conclusion", "分支结论须为不重复的结论选项标识")
		}
		seen[id] = true
	}
	return nil
}

func validateProjectNodeEdgeConclusions(edge ProjectNodeEdge, source ProjectWorkflowNode) error {
	if source.Conclusion == nil {
		return invalid("invalid_project_node_edge_conclusion", "按结论分支的连线须从配置了完成结论的节点出发")
	}
	for _, id := range edge.ConclusionIDs {
		if _, ok := source.Conclusion.option(id); !ok {
			return invalid("invalid_project_node_edge_conclusion", "分支结论须是来源节点的结论选项")
		}
	}
	return nil
}
