package workitem

import (
	"maps"
	"slices"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// Nil leaves an assignment untouched. A role update replaces the entire map.
func HandoverAssignments(input MemberHandoverInput, record Record) (assignees []string, roles map[string][]string) {
	if slices.Contains(input.Kinds, workitemmodel.HandoverAssignee) {
		assignees = replaceHandoverMember(input, record.AssigneeIDs)
	}
	if slices.Contains(input.Kinds, workitemmodel.HandoverRoles) {
		for id, before := range record.RoleAssignments {
			if members := replaceHandoverMember(input, before); members != nil {
				if roles == nil {
					roles = maps.Clone(record.RoleAssignments)
				}
				roles[id] = members
			}
		}
	}
	return assignees, roles
}

// Closed workflows also retain owners of branches that were never entered.
func HandoverNodeMembers(input MemberHandoverInput, phase string, workflowComplete bool, before []string) []string {
	if workflowComplete || phase == workitemmodel.NodeCompleted || phase == workitemmodel.NodeSkipped || !slices.Contains(input.Kinds, workitemmodel.HandoverNodeOwners) {
		return nil
	}
	return replaceHandoverMember(input, before)
}

func replaceHandoverMember(input MemberHandoverInput, before []string) []string {
	index := slices.Index(before, input.MemberID)
	if index < 0 {
		return nil
	}
	members := slices.Clone(before)
	members[index] = input.SuccessorID
	slices.Sort(members)
	return slices.Compact(members)
}
