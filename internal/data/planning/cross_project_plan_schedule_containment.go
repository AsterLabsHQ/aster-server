package planning

import (
	"context"
	"maps"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type crossProjectPlanChangeContainment struct {
	Origin    CrossProjectPlanEndpoint `json:"origin"`
	Direction string                   `json:"direction"`
	NodeIDs   [][]string               `json:"nodeIds"`
}

func (snapshot *crossProjectPlanScheduleSnapshot) loadRequestedChangeContainment(ctx context.Context, input planningbiz.CrossProjectPlanScheduleInput) error {
	change := input.Change
	if change == nil {
		return nil
	}
	if _, index, found := snapshot.locate(change.CrossProjectPlanEndpoint); found {
		part := snapshot.parts[index]
		if change.Schedule != nil {
			if err := snapshot.projectScopeRevisions(ctx); err != nil {
				return err
			}
		}
		rows := part.snapshot.rows
		local := crossProjectScheduleChangeToLocal(*change, change.ActivityID)
		if err := part.snapshot.authorizeRecordPlanDurationChange(ctx, part.access, &local); err != nil {
			return err
		}
		if recordPlanScheduleHasUnchangedExactDates(rows, local) ||
			recordPlanScheduleHasUnchangedAnchoredDates(ctx, snapshot.calendar, rows, local, recordPlanScheduleChangeStep(input.Direction)) {
			return nil
		}
	}
	return snapshot.loadChangeContainment(ctx, change.CrossProjectPlanEndpoint, input.Direction)
}

func (snapshot *crossProjectPlanScheduleSnapshot) loadChangeContainment(ctx context.Context, origin CrossProjectPlanEndpoint, direction string) error {
	originID, _, found := snapshot.locate(origin)
	if !found {
		return planningbiz.Invalid("invalid_record_plan_schedule", "单项调整须引用本次选择的活动和计划表")
	}
	snapshot.changeContainment = &crossProjectPlanChangeContainment{Origin: origin, Direction: direction, NodeIDs: make([][]string, len(snapshot.parts))}
	participants := make([]map[string]bool, len(snapshot.parts))
	for index, part := range snapshot.parts {
		participants[index] = maps.Clone(part.snapshot.scheduleParticipants)
		if participants[index] == nil {
			participants[index] = make(map[string]bool)
		}
	}
	addParticipant := func(endpoint CrossProjectPlanEndpoint) {
		if _, index, found := snapshot.locate(endpoint); found {
			participants[index][endpoint.ActivityID] = true
		}
	}
	for _, link := range snapshot.links {
		addParticipant(link.Predecessor)
		addParticipant(link.Target)
	}
	for _, rule := range snapshot.dateRules {
		addParticipant(rule.Source)
		addParticipant(rule.Target)
	}
	var pairs []recordPlanAutoContainmentPair
	parts := make([]*recordPlanAutoContainment, len(snapshot.parts))
	for index, part := range snapshot.parts {
		local := part.snapshot
		links, err := loadRecordPlanAutoContainmentWithParticipants(ctx, part.access, part.ref.RecordID,
			local.scheduleFlow, local.rows, participants[index])
		if err != nil {
			return err
		}
		if links == nil {
			continue
		}
		parts[index] = links
		for _, pair := range links.Pairs {
			pairs = append(pairs, qualifyCrossProjectContainmentPair(part.ref.ProjectID, pair))
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	rows := snapshot.qualifiedRows()
	scope, err := selectRecordPlanChangeContainmentScope(rows, snapshot.scheduleEdges(), originID, recordPlanScheduleChangeStep(direction), pairs)
	if err != nil || len(scope.pairs) == 0 {
		return err
	}
	snapshot.changePairs = scope.pairs
	activePairs := make(map[recordPlanAutoContainmentPair]bool, len(scope.pairs))
	for _, pair := range scope.pairs {
		activePairs[pair] = true
	}
	relevant := make(map[string]bool, len(scope.relevantRowIDs))
	for _, rowID := range scope.relevantRowIDs {
		relevant[rowID] = true
	}
	for index := range snapshot.parts {
		part := &snapshot.parts[index]
		if links := parts[index]; links != nil {
			active := links.Pairs[:0]
			for _, pair := range links.Pairs {
				if activePairs[qualifyCrossProjectContainmentPair(part.ref.ProjectID, pair)] {
					active = append(active, pair)
				}
			}
			if len(active) != 0 {
				links.Pairs = active
				part.snapshot.autoContainment = links
			}
		}
		flow := part.snapshot.scheduleFlow
		if flow == nil || flow.NodeFlow == nil {
			continue
		}
		var nodeIDs []string
		var restrictedNodeIDs []string
		for _, node := range flow.NodeFlow.Nodes {
			rowID := (planningmodel.PlanActivityEndpoint{RecordID: part.ref.RecordID, NodeID: node.ID}).ID()
			if node.Completion != workitemmodel.AutomaticNodeCompletion && relevant[crossProjectScheduleRowID(part.ref.ProjectID, rowID)] {
				nodeIDs = append(nodeIDs, node.ID)
				if node.Restricted {
					restrictedNodeIDs = append(restrictedNodeIDs, node.ID)
				}
			}
		}
		if err := part.snapshot.requireAutoContainmentAccess(ctx, part.access, restrictedNodeIDs); err != nil {
			return err
		}
		snapshot.changeContainment.NodeIDs[index] = nodeIDs
	}
	return nil
}

func qualifyCrossProjectContainmentPair(projectID string, pair recordPlanAutoContainmentPair) recordPlanAutoContainmentPair {
	pair.NodeRowID = crossProjectScheduleRowID(projectID, pair.NodeRowID)
	pair.TaskRowID = crossProjectScheduleRowID(projectID, pair.TaskRowID)
	return pair
}
