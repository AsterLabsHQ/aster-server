package store

import (
	"cmp"
	"slices"
)

const (
	maxProjectCrossProjectDateRulePresets    = 80
	maxProjectCrossProjectDateRulePeers      = 16
	projectCrossProjectDateRulePeerToLocal   = "peer_to_local"
	projectCrossProjectDateRuleLocalToPeer   = "local_to_peer"
	invalidProjectCrossProjectDateRulePreset = "invalid_project_cross_project_date_rule_preset"
)

type ProjectCrossProjectDateRulePreset struct {
	ID             string `json:"id"`
	PeerKey        string `json:"peerKey"`
	NodeID         string `json:"nodeId"`
	Direction      string `json:"direction"`
	SourceDate     string `json:"sourceDate"`
	TargetDate     string `json:"targetDate"`
	OffsetWorkdays int    `json:"offsetWorkdays"`
}

func normalizeProjectCrossProjectDateRulePresets(flow *ProjectNodeFlow) error {
	if len(flow.CrossProjectDateRulePresets) > maxProjectCrossProjectDateRulePresets {
		return invalid(invalidProjectCrossProjectDateRulePreset, "每条节点流最多配置 80 条跨项目日期规则预设")
	}
	presets := slices.Clone(flow.CrossProjectDateRulePresets)
	slices.SortFunc(presets, func(a, b ProjectCrossProjectDateRulePreset) int { return cmp.Compare(a.ID, b.ID) })
	type endpoints struct{ peer, node, direction, sourceDate, targetDate string }
	seen := make(map[endpoints]bool, len(presets))
	peers := make(map[string]bool)
	for i, preset := range presets {
		if !configIdentifier.MatchString(preset.ID) || !configIdentifier.MatchString(preset.PeerKey) || !configIdentifier.MatchString(preset.NodeID) ||
			(preset.Direction != projectCrossProjectDateRulePeerToLocal && preset.Direction != projectCrossProjectDateRuleLocalToPeer) ||
			!validRecordPlanRuleDate(preset.SourceDate) || !validRecordPlanRuleDate(preset.TargetDate) ||
			preset.OffsetWorkdays < -maxRecordPlanWorkdays || preset.OffsetWorkdays > maxRecordPlanWorkdays {
			return invalid(invalidProjectCrossProjectDateRulePreset, "跨项目日期规则需指定有效的预设标识、对端键、节点、方向、开始或结束日期及 −366 至 366 的工作日偏移")
		}
		key := endpoints{preset.PeerKey, preset.NodeID, preset.Direction, preset.SourceDate, preset.TargetDate}
		if seen[key] || (i > 0 && presets[i-1].ID == preset.ID) {
			return invalid(invalidProjectCrossProjectDateRulePreset, "跨项目日期规则的标识及端点组合须分别唯一")
		}
		seen[key] = true
		peers[preset.PeerKey] = true
	}
	if len(peers) > maxProjectCrossProjectDateRulePeers {
		return invalid(invalidProjectCrossProjectDateRulePreset, "每条节点流最多配置 16 个跨项目对端键")
	}
	flow.CrossProjectDateRulePresets = presets
	return nil
}

func validateProjectCrossProjectDateRuleGraph(presets []ProjectCrossProjectDateRulePreset, nodes map[string]ProjectWorkflowNode,
	predecessors map[string][]string, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	for _, preset := range presets {
		node, exists := nodes[preset.NodeID]
		at := projectPublicationItem(location, preset.NodeID, node.Name)
		if !exists {
			return at, invalid(invalidProjectCrossProjectDateRulePreset, "跨项目日期规则须引用当前流程中的节点")
		}
		// Peer keys are abstract activities until they are bound to real plans.
		// Their namespace cannot collide with a valid local node identifier.
		peer := "peer:" + preset.PeerKey
		source, target := peer, preset.NodeID
		localDate := preset.TargetDate
		if preset.Direction == projectCrossProjectDateRuleLocalToPeer {
			source, target = target, source
			localDate = preset.SourceDate
		}
		if node.Milestone && localDate == "start" {
			return at, invalid(invalidProjectCrossProjectDateRulePreset, "里程碑的日期规则只可引用截止日期")
		}
		if reachableNodeAncestors(source, predecessors)[target] {
			return at, invalid("project_cross_project_date_rule_preset_cycle", "跨项目日期规则预设、日期规则和流程依赖不能形成循环")
		}
		if !slices.Contains(predecessors[target], source) {
			predecessors[target] = append(predecessors[target], source)
		}
	}
	return location, nil
}
