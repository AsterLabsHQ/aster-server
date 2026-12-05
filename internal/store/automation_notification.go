package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const (
	automationSendNotification                   = "send_notification"
	automationNotificationMembers                = "members"
	automationNotificationRoles                  = "roles"
	automationNotificationRecordAssignees        = "record_assignees"
	automationNotificationTriggerNodeAssignees   = "trigger_node_assignees"
	automationNotificationActiveNodeAssignees    = "active_node_assignees"
	automationNotificationFollowers              = "followers"
	automationNotificationCreator                = "creator"
	automationNotificationTriggerActor           = "trigger_actor"
	automationNotificationNoRecipientsCode       = "automation_notification_no_recipients"
	automationNotificationSourceNodeMismatchCode = "automation_notification_source_node_mismatch"
)

type AutomationNotificationRecipient struct {
	Kind      string   `json:"kind"`
	MemberIDs []string `json:"memberIds,omitempty"`
	RoleIDs   []string `json:"roleIds,omitempty"`
	AddedOnly bool     `json:"addedOnly,omitempty"`
}

type AutomationNotificationRecipientSkip struct {
	MemberID   string `json:"memberId"`
	ReasonCode string `json:"reasonCode"`
}

type AutomationNotificationRecipientResolution struct {
	Kind      string                                `json:"kind"`
	MemberIDs []string                              `json:"memberIds"`
	Skipped   []AutomationNotificationRecipientSkip `json:"skipped"`
}

func (action AutomationAction) includesRecipient(kind string) bool {
	return slices.ContainsFunc(action.Recipients, func(selector AutomationNotificationRecipient) bool { return selector.Kind == kind })
}

func validateAutomationNotificationAction(trigger AutomationTrigger, action AutomationAction) error {
	if action.TypeID != "" || action.Title != "" || action.Values != nil ||
		action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
		return invalidAutomationDefinition("发送通知动作仅填写收件人和通知模板")
	}
	if err := validateNotificationTemplate(action.NotificationTemplate, nil, false); err != nil {
		return err
	}
	return ValidateAutomationNotificationRecipients(trigger, action.Recipients)
}

// ValidateAutomationNotificationRecipients checks selector shape and whether
// the trigger has the context needed to resolve each selector.
func ValidateAutomationNotificationRecipients(trigger AutomationTrigger, recipients []AutomationNotificationRecipient) error {
	if len(recipients) < 1 || len(recipients) > 8 {
		return invalidAutomationDefinition("请选择 1 至 8 种通知收件人")
	}
	seen := make(map[string]bool, len(recipients))
	for _, selector := range recipients {
		if seen[selector.Kind] {
			return invalidAutomationDefinition("通知收件人类别不能重复")
		}
		seen[selector.Kind] = true
		if err := validateAutomationNotificationRecipient(trigger, selector); err != nil {
			return err
		}
	}
	return nil
}

func validateAutomationNotificationRecipient(trigger AutomationTrigger, selector AutomationNotificationRecipient) error {
	if selector.AddedOnly && (selector.Kind != automationNotificationRecordAssignees || trigger.EventType != recordAssigneesChangedEvent) {
		return invalidAutomationDefinition("仅通知新增负责人须使用工作项负责人变更触发器")
	}
	switch selector.Kind {
	case automationNotificationMembers:
		if selector.RoleIDs == nil && len(selector.MemberIDs) > 0 && validDefinitionIDs(selector.MemberIDs, 50) {
			return nil
		}
		return invalidAutomationDefinition("指定成员须填写 1 至 50 个不同的成员标识")
	case automationNotificationRoles:
		if selector.MemberIDs == nil && len(selector.RoleIDs) > 0 && validDefinitionIDs(selector.RoleIDs, 50) {
			return nil
		}
		return invalidAutomationDefinition("指定角色须填写 1 至 50 个不同的角色标识")
	}
	if selector.MemberIDs != nil || selector.RoleIDs != nil {
		return invalidAutomationDefinition("只有指定成员和角色可以填写相应的标识")
	}
	switch selector.Kind {
	case automationNotificationTriggerNodeAssignees:
		return validateAutomationNotificationNodeTrigger(trigger)
	case automationNotificationTriggerActor:
		if trigger.EventType == "work_item.created" || isAutomationScheduledTrigger(trigger) {
			return invalidAutomationDefinition("创建工作项和定时触发器不能通知规则触发人")
		}
	case automationNotificationRecordAssignees, automationNotificationActiveNodeAssignees,
		automationNotificationFollowers, automationNotificationCreator:
	default:
		return invalidAutomationDefinition("请选择支持的通知收件人类别")
	}
	return nil
}

func validateAutomationNotificationRoleReferences(definition *ProjectDefinition, typeID string, action AutomationAction) error {
	for _, selector := range action.Recipients {
		if selector.Kind != automationNotificationRoles {
			continue
		}
		if definition != nil {
			kind, err := configuredProjectType(*definition, typeID)
			if err == nil && !slices.ContainsFunc(selector.RoleIDs, func(id string) bool { return !slices.Contains(kind.RoleIDs, id) }) {
				continue
			}
		}
		return invalidAutomationDefinition("通知收件人须引用触发工作项类型的角色")
	}
	return nil
}

type automationNotificationPlan struct {
	recipients []string
	resolution []AutomationNotificationRecipientResolution
}

func applyAutomationNotification(ctx context.Context, access recordAccess, source Record, action AutomationAction,
	origin automationNotificationNodeOrigin, dryRun bool, preview *[]AutomationNotificationRecipientResolution,
) error {
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return err
	}
	plans, err := resolveAutomationNotificationRecipients(ctx, access, []Record{source}, action, origin)
	if err != nil {
		return err
	}
	plan := plans[source.ID]
	if preview != nil {
		*preview = plan.resolution
	}
	if len(plan.recipients) == 0 {
		return conflict(automationNotificationNoRecipientsCode, "当前工作项没有可接收通知的成员")
	}
	if dryRun {
		return nil
	}
	return writeAutomationNotifications(ctx, access, source, plan.recipients, action.NotificationTemplate, origin)
}

func resolveAutomationNotificationRecipients(ctx context.Context, access recordAccess, sources []Record, action AutomationAction,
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
	includeActor := action.includesRecipient(automationNotificationTriggerActor)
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

func loadAutomationNotificationRecipientSources(ctx context.Context, access recordAccess, sources []Record,
	action AutomationAction, origin automationNotificationNodeOrigin,
) (automationNotificationRecipientSources, error) {
	var result automationNotificationRecipientSources
	if origin.eventID != "" {
		if err := result.loadTriggerEvent(ctx, access, action, origin.eventID); err != nil {
			return result, err
		}
	}
	creators, followers := action.includesRecipient(automationNotificationCreator), action.includesRecipient(automationNotificationFollowers)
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
	extra, err := queryRows(ctx, access.tx, func(row scanner) (selected, error) {
		var member selected
		err := row.Scan(&member.recordID, &member.memberID, &member.isCreator)
		return member, err
	}, `SELECT id,created_by_member_id,true FROM records WHERE $4
			AND (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[]) AND created_by_member_id IS NOT NULL
		UNION ALL SELECT record_id,member_id,false FROM record_followers WHERE $5
			AND (tenant_id,project_id)=($1,$2) AND record_id=ANY($3::uuid[])`,
		access.actor.TenantID, access.projectID, ids, creators, followers)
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
	action AutomationAction, eventID string,
) error {
	includeAssigneeChange := slices.ContainsFunc(action.Recipients, func(selector AutomationNotificationRecipient) bool {
		return selector.Kind == automationNotificationRecordAssignees && selector.AddedOnly
	})
	var details []byte
	if err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(actor_member_id,''),
		CASE WHEN $4 AND event_type=$5 AND resource_type='work_item' THEN resource_id ELSE '' END,
		CASE WHEN $4 AND event_type=$5 AND resource_type='work_item' THEN details END
		FROM audit_events WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		access.actor.TenantID, access.projectID, eventID, includeAssigneeChange, recordAssigneesChangedEvent,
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

func automationNotificationRecipientsByKind(ctx context.Context, access recordAccess, source Record, action AutomationAction,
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
				if !slices.Contains(source.inactiveRoleIDs, role) {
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
	rows, err := queryRows(ctx, access.tx, func(row scanner) (automationNotificationEligibility, error) {
		var selected automationNotificationEligibility
		err := row.Scan(&selected.RecordID, &selected.MemberID, &selected.reason, &selected.role)
		return selected, err
	}, `SELECT selected.record_id,selected.member_id,CASE
			WHEN membership.member_id IS NULL OR member.id IS NULL THEN 'not_project_member'
			WHEN member.disabled_at IS NOT NULL THEN 'member_disabled'
			WHEN item.archived_at IS NOT NULL OR NOT `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("member.id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
				THEN 'work_item_not_readable'
			ELSE '' END,COALESCE(membership.role,'')
		FROM jsonb_to_recordset($3::jsonb) selected(record_id uuid,member_id text)
		JOIN records item ON (item.tenant_id,item.project_id,item.id)=($1,$2,selected.record_id)
		LEFT JOIN tenant_members member ON (member.tenant_id,member.id)=($1,selected.member_id)
		LEFT JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=($1,$2,selected.member_id)`,
		access.actor.TenantID, access.projectID, string(raw))
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		result[row.automationNotificationCandidate] = row
	}
	return result, nil
}

func planAutomationNotification(recordID, actorID string, includeActor bool, selectors []AutomationNotificationRecipient,
	candidates [][]string, eligibility map[automationNotificationCandidate]automationNotificationEligibility,
) automationNotificationPlan {
	selected := make(map[string]bool)
	plan := automationNotificationPlan{resolution: make([]AutomationNotificationRecipientResolution, len(selectors))}
	for i, selector := range selectors {
		result := AutomationNotificationRecipientResolution{Kind: selector.Kind, MemberIDs: []string{}, Skipped: []AutomationNotificationRecipientSkip{}}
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
				result.Skipped = append(result.Skipped, AutomationNotificationRecipientSkip{MemberID: id, ReasonCode: reason})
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
