package workitem

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	automationSendNotification                   = configengine.AutomationSendNotification
	automationNotificationMembers                = configengine.AutomationNotificationMembers
	automationNotificationRoles                  = configengine.AutomationNotificationRoles
	automationNotificationRecordAssignees        = configengine.AutomationNotificationRecordAssignees
	automationNotificationTriggerNodeAssignees   = configengine.AutomationNotificationTriggerNodeAssignees
	automationNotificationActiveNodeAssignees    = configengine.AutomationNotificationActiveNodeAssignees
	automationNotificationFollowers              = configengine.AutomationNotificationFollowers
	automationNotificationCreator                = configengine.AutomationNotificationCreator
	automationNotificationTriggerActor           = configengine.AutomationNotificationTriggerActor
	automationNotificationSourceNodeMismatchCode = "automation_notification_source_node_mismatch"
)

type automationNotificationPlan struct {
	recipients []string
	resolution []automationmodel.AutomationNotificationRecipientResolution
}

func resolveAutomationNotificationRecipients(ctx context.Context, access recordAccess, sources []workitembiz.Record, action automationmodel.AutomationAction,
	origin automationNotificationNodeOrigin,
) (map[string]automationNotificationPlan, error) {
	supplement, err := loadAutomationNotificationRecipientSources(ctx, access, sources, action, origin)
	if err != nil {
		return nil, err
	}
	membersByRecord := make(map[string][][]string, len(sources))
	allCandidates := make(map[automationNotificationCandidate]bool)
	for _, source := range sources {
		candidates, err := automationNotificationRecipientsByKind(ctx, access, source, action, origin, supplement)
		if err != nil {
			return nil, err
		}
		membersByRecord[source.ID] = candidates
		for _, members := range candidates {
			for _, id := range members {
				allCandidates[automationNotificationCandidate{RecordID: source.ID, MemberID: id}] = true
			}
		}
	}
	eligibility, err := loadAutomationNotificationEligibility(ctx, access, slices.Collect(maps.Keys(allCandidates)))
	if err != nil {
		return nil, err
	}
	plans := make(map[string]automationNotificationPlan, len(sources))
	includeActor := action.IncludesRecipient(automationNotificationTriggerActor)
	for _, source := range sources {
		plans[source.ID] = planAutomationNotification(source.ID, supplement.actorID, includeActor, action.Recipients,
			membersByRecord[source.ID], eligibility)
	}
	return plans, nil
}

type automationNotificationRecipientSources struct {
	actorID            string
	creators           map[string]string
	followers          map[string][]string
	assigneeChangeItem string
	addedAssignees     map[string]bool
}

func loadAutomationNotificationRecipientSources(ctx context.Context, access recordAccess, sources []workitembiz.Record,
	action automationmodel.AutomationAction, origin automationNotificationNodeOrigin,
) (automationNotificationRecipientSources, error) {
	var result automationNotificationRecipientSources
	if origin.eventID != "" {
		if err := result.loadTriggerEvent(ctx, access, action, origin.eventID); err != nil {
			return result, err
		}
	}
	creators, followers := action.IncludesRecipient(automationNotificationCreator), action.IncludesRecipient(automationNotificationFollowers)
	if !creators && !followers {
		return result, nil
	}
	ids := make([]string, len(sources))
	for i, source := range sources {
		ids[i] = source.ID
	}
	type selected struct {
		recordID, memberID string
		isCreator          bool
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT id,created_by_member_id,true FROM records WHERE $4
			AND (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[]) AND created_by_member_id IS NOT NULL
		UNION ALL SELECT record_id,member_id,false FROM record_followers WHERE $5
			AND (tenant_id,project_id)=($1,$2) AND record_id=ANY($3::uuid[])`,
		access.actor.TenantID(), access.projectID, ids, creators, followers)
	if err != nil {
		return result, err
	}
	extra, err := scanRows(rows, nil, func(row scanner) (selected, error) {
		var member selected
		err := row.Scan(&member.recordID, &member.memberID, &member.isCreator)
		return member, err
	})
	if err != nil {
		return result, err
	}
	result.creators = make(map[string]string)
	result.followers = make(map[string][]string)
	for _, member := range extra {
		if member.isCreator {
			result.creators[member.recordID] = member.memberID
		} else {
			result.followers[member.recordID] = append(result.followers[member.recordID], member.memberID)
		}
	}
	return result, nil
}

func (sources *automationNotificationRecipientSources) loadTriggerEvent(ctx context.Context, access recordAccess,
	action automationmodel.AutomationAction, eventID string,
) error {
	includeAssigneeChange := slices.ContainsFunc(action.Recipients, func(selector automationmodel.AutomationNotificationRecipient) bool {
		return selector.Kind == automationNotificationRecordAssignees && selector.AddedOnly
	})
	var details []byte
	if err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(actor_member_id,''),
		CASE WHEN $4 AND event_type=$5 AND resource_type='work_item' THEN resource_id ELSE '' END,
		CASE WHEN $4 AND event_type=$5 AND resource_type='work_item' THEN details END
		FROM audit_events WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		access.actor.TenantID(), access.projectID, eventID, includeAssigneeChange, recordAssigneesChangedEvent,
	).Scan(&sources.actorID, &sources.assigneeChangeItem, &details); err != nil {
		return err
	}
	if sources.assigneeChangeItem == "" {
		return nil
	}
	var assignment struct {
		Previous []string `json:"previousAssigneeIds"`
		Current  []string `json:"assigneeIds"`
	}
	if err := json.Unmarshal(details, &assignment); err != nil {
		return err
	}
	previous := make(map[string]bool, len(assignment.Previous))
	for _, id := range assignment.Previous {
		previous[id] = true
	}
	sources.addedAssignees = make(map[string]bool, len(assignment.Current))
	for _, id := range assignment.Current {
		if !previous[id] {
			sources.addedAssignees[id] = true
		}
	}
	return nil
}

func automationNotificationRecipientsByKind(ctx context.Context, access recordAccess, source workitembiz.Record, action automationmodel.AutomationAction,
	origin automationNotificationNodeOrigin, supplement automationNotificationRecipientSources,
) ([][]string, error) {
	out := make([][]string, len(action.Recipients))
	nodeRecipients, err := automationNotificationNodeCandidates(ctx, access, source, action, origin)
	if err != nil {
		return nil, err
	}
	for i, selector := range action.Recipients {
		switch selector.Kind {
		case automationNotificationMembers:
			out[i] = selector.MemberIDs
		case automationNotificationRoles:
			for _, role := range selector.RoleIDs {
				if !slices.Contains(source.InactiveRoleIDs(), role) {
					out[i] = append(out[i], source.RoleAssignments[role]...)
				}
			}
		case automationNotificationRecordAssignees:
			if !selector.AddedOnly {
				out[i] = source.AssigneeIDs
			} else if supplement.assigneeChangeItem == source.ID {
				for _, id := range source.AssigneeIDs {
					if supplement.addedAssignees[id] {
						out[i] = append(out[i], id)
					}
				}
			}
		case automationNotificationTriggerNodeAssignees, automationNotificationActiveNodeAssignees:
			out[i] = nodeRecipients[selector.Kind]
		case automationNotificationFollowers:
			out[i] = supplement.followers[source.ID]
		case automationNotificationCreator:
			if id := supplement.creators[source.ID]; id != "" {
				out[i] = []string{id}
			}
		case automationNotificationTriggerActor:
			if supplement.actorID != "" {
				out[i] = []string{supplement.actorID}
			}
		}
	}
	return out, nil
}

type automationNotificationCandidate struct {
	RecordID string `json:"record_id"`
	MemberID string `json:"member_id"`
}

type automationNotificationEligibility struct {
	automationNotificationCandidate
	reason string
	role   string
}

func loadAutomationNotificationEligibility(ctx context.Context, access recordAccess, candidates []automationNotificationCandidate,
) (map[automationNotificationCandidate]automationNotificationEligibility, error) {
	result := make(map[automationNotificationCandidate]automationNotificationEligibility, len(candidates))
	if len(candidates) == 0 {
		return result, nil
	}
	raw, err := json.Marshal(candidates)
	if err != nil {
		return nil, err
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT selected.record_id,selected.member_id,CASE
			WHEN membership.member_id IS NULL OR member.id IS NULL THEN 'not_project_member'
			WHEN member.disabled_at IS NOT NULL THEN 'member_disabled'
			WHEN item.archived_at IS NOT NULL OR NOT `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("member.id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
				THEN 'work_item_not_readable'
			ELSE '' END,COALESCE(membership.role,'')
		FROM jsonb_to_recordset($3::jsonb) selected(record_id uuid,member_id text)
		JOIN records item ON (item.tenant_id,item.project_id,item.id)=($1,$2,selected.record_id)
		LEFT JOIN tenant_members member ON (member.tenant_id,member.id)=($1,selected.member_id)
		LEFT JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=($1,$2,selected.member_id)`,
		access.actor.TenantID(), access.projectID, string(raw))
	if err != nil {
		return nil, err
	}
	eligibility, err := scanRows(rows, nil, func(row scanner) (automationNotificationEligibility, error) {
		var selected automationNotificationEligibility
		err := row.Scan(&selected.RecordID, &selected.MemberID, &selected.reason, &selected.role)
		return selected, err
	})
	if err != nil {
		return nil, err
	}
	for _, row := range eligibility {
		result[row.automationNotificationCandidate] = row
	}
	return result, nil
}

func planAutomationNotification(recordID, actorID string, includeActor bool, selectors []automationmodel.AutomationNotificationRecipient,
	candidates [][]string, eligibility map[automationNotificationCandidate]automationNotificationEligibility,
) automationNotificationPlan {
	selected := make(map[string]bool)
	plan := automationNotificationPlan{resolution: make([]automationmodel.AutomationNotificationRecipientResolution, len(selectors))}
	for i, selector := range selectors {
		result := automationmodel.AutomationNotificationRecipientResolution{Kind: selector.Kind, MemberIDs: []string{}, Skipped: []automationmodel.AutomationNotificationRecipientSkip{}}
		ids := slices.Clone(candidates[i])
		slices.Sort(ids)
		for _, id := range slices.Compact(ids) {
			entry, exists := eligibility[automationNotificationCandidate{RecordID: recordID, MemberID: id}]
			reason := entry.reason
			switch {
			case !exists:
				reason = "work_item_not_readable"
			case id == actorID && !includeActor:
				reason = "trigger_actor_excluded"
			case reason == "" && (selector.Kind == automationNotificationTriggerNodeAssignees ||
				selector.Kind == automationNotificationActiveNodeAssignees) && entry.role != "admin" && entry.role != "editor":
				reason = "node_editor_required"
			}
			if reason != "" {
				result.Skipped = append(result.Skipped, automationmodel.AutomationNotificationRecipientSkip{MemberID: id, ReasonCode: reason})
				continue
			}
			selected[id] = true
			result.MemberIDs = append(result.MemberIDs, id)
		}
		plan.resolution[i] = result
	}
	plan.recipients = slices.Sorted(maps.Keys(selected))
	return plan
}
