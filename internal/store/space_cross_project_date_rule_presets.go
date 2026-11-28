package store

import (
	"cmp"
	"slices"
)

const (
	maxSpaceCrossProjectDateRulePresets    = 80
	maxSpaceCrossProjectDateRulePeers      = 16
	spaceCrossProjectDateRulePeerToLocal   = "peer_to_local"
	spaceCrossProjectDateRuleLocalToPeer   = "local_to_peer"
	invalidSpaceCrossProjectDateRulePreset = "invalid_space_cross_project_date_rule_preset"
)

type SpaceCrossProjectDateRulePreset struct {
	ID             string `json:"id"`
	PeerKey        string `json:"peerKey"`
	NodeID         string `json:"nodeId"`
	Direction      string `json:"direction"`
	SourceDate     string `json:"sourceDate"`
	TargetDate     string `json:"targetDate"`
	OffsetWorkdays int    `json:"offsetWorkdays"`
}

func normalizeSpaceCrossProjectDateRulePresets(flow *SpaceNodeFlow) error {
	if len(flow.CrossProjectDateRulePresets) > maxSpaceCrossProjectDateRulePresets {
		return invalid(invalidSpaceCrossProjectDateRulePreset, "每条节点流最多配置 80 条跨项目日期规则预设")
	}
	presets := slices.Clone(flow.CrossProjectDateRulePresets)
	slices.SortFunc(presets, func(a, b SpaceCrossProjectDateRulePreset) int { return cmp.Compare(a.ID, b.ID) })
	type endpoints struct{ peer, node, direction, sourceDate, targetDate string }
	seen := make(map[endpoints]bool, len(presets))
	peers := make(map[string]bool)
	for i, preset := range presets {
		if !configIdentifier.MatchString(preset.ID) || !configIdentifier.MatchString(preset.PeerKey) || !configIdentifier.MatchString(preset.NodeID) ||
			(preset.Direction != spaceCrossProjectDateRulePeerToLocal && preset.Direction != spaceCrossProjectDateRuleLocalToPeer) ||
			!validRecordPlanRuleDate(preset.SourceDate) || !validRecordPlanRuleDate(preset.TargetDate) ||
			preset.OffsetWorkdays < -maxRecordPlanWorkdays || preset.OffsetWorkdays > maxRecordPlanWorkdays {
			return invalid(invalidSpaceCrossProjectDateRulePreset, "跨项目日期规则需指定有效的预设标识、对端键、节点、方向、开始或结束日期及 −366 至 366 的工作日偏移")
		}
		key := endpoints{preset.PeerKey, preset.NodeID, preset.Direction, preset.SourceDate, preset.TargetDate}
		if seen[key] || (i > 0 && presets[i-1].ID == preset.ID) {
			return invalid(invalidSpaceCrossProjectDateRulePreset, "跨项目日期规则的标识及端点组合须分别唯一")
		}
		seen[key] = true
		peers[preset.PeerKey] = true
	}
	if len(peers) > maxSpaceCrossProjectDateRulePeers {
		return invalid(invalidSpaceCrossProjectDateRulePreset, "每条节点流最多配置 16 个跨项目对端键")
	}
	flow.CrossProjectDateRulePresets = presets
	return nil
}

func validateSpaceCrossProjectDateRuleGraph(presets []SpaceCrossProjectDateRulePreset, nodes map[string]SpaceWorkflowNode,
	predecessors map[string][]string, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	for _, preset := range presets {
		node, exists := nodes[preset.NodeID]
		at := spacePublicationItem(location, preset.NodeID, node.Name)
		if !exists {
			return at, invalid(invalidSpaceCrossProjectDateRulePreset, "跨项目日期规则须引用当前流程中的节点")
		}
		// Peer keys are abstract activities until they are bound to real plans.
		// Their namespace cannot collide with a valid local node identifier.
		peer := "peer:" + preset.PeerKey
		source, target := peer, preset.NodeID
		localDate := preset.TargetDate
		if preset.Direction == spaceCrossProjectDateRuleLocalToPeer {
			source, target = target, source
			localDate = preset.SourceDate
		}
		if node.Milestone && localDate == "start" {
			return at, invalid(invalidSpaceCrossProjectDateRulePreset, "里程碑的日期规则只可引用截止日期")
		}
		if reachableNodeAncestors(source, predecessors)[target] {
			return at, invalid("space_cross_project_date_rule_preset_cycle", "跨项目日期规则预设、日期规则和流程依赖不能形成循环")
		}
		if !slices.Contains(predecessors[target], source) {
			predecessors[target] = append(predecessors[target], source)
		}
	}
	return location, nil
}
