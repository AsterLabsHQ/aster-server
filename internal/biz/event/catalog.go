package event

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

type EventType struct {
	Type          string                     `json:"type"`
	SchemaVersion int                        `json:"schemaVersion"`
	RequiredScope string                     `json:"requiredScope"`
	Description   string                     `json:"description"`
	Fields        []string                   `json:"fields"`
	DataSchema    map[string]any             `json:"dataSchema"`
	Example       map[string]json.RawMessage `json:"example"`
}

type SubscriptionEventResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Revision int64  `json:"revision,omitempty"`
}

type SubscriptionEventActor struct {
	Kind           string `json:"kind"`
	ApplicationID  string `json:"applicationId,omitempty"`
	InstallationID string `json:"installationId,omitempty"`
}

type SubscriptionEvent struct {
	ID            string                     `json:"event_id"`
	Type          string                     `json:"type"`
	SchemaVersion int                        `json:"schema_version"`
	OccurredAt    time.Time                  `json:"occurred_at"`
	TenantID      string                     `json:"tenant_id"`
	ProjectID     string                     `json:"project_id"`
	Actor         *SubscriptionEventActor    `json:"actor,omitempty"`
	Resource      SubscriptionEventResource  `json:"resource"`
	Data          map[string]json.RawMessage `json:"data"`
}

const (
	RecordBusinessLineChangedEvent   = "work_item.business_line_changed"
	RecordAssigneesChangedEvent      = "work_item.assignees_changed"
	RecordFollowedEvent              = "work_item.followed"
	RecordUnfollowedEvent            = "work_item.unfollowed"
	RecordCommentMentionedEvent      = "work_item.comment_mentioned"
	RecordRolesChangedEvent          = "work_item.roles_changed"
	RecordRoleAppearanceChangedEvent = "work_item.role_appearance_changed"
	RecordDeletedEvent               = "work_item.deleted"
	RecordRecoveredEvent             = "work_item.recovered"
	RecordPlanBaselineCreatedEvent   = "work_item.plan_baseline_created"
	RecordPlanBaselineDeletedEvent   = "work_item.plan_baseline_deleted"
	RecordReviewElementTrimmedEvent  = "work_item.review_element_trimmed"
	RecordReviewElementAddedEvent    = "work_item.review_element_added"
	RecordReviewIssueRaisedEvent     = "work_item.review_issue_raised"
	RecordImportCompletedEvent       = "work_item.import_completed"
	RecordNodeAssigneesChangedEvent  = "work_item.node_assignees_changed"
	RecordTypeChangedEvent           = "work_item.type_changed"
	RecordTerminatedEvent            = "work_item.terminated"
	RecordResumedEvent               = "work_item.resumed"
	RecordFrozenEvent                = "work_item.frozen"
	RecordUnfrozenEvent              = "work_item.unfrozen"
)

var configIdentifier = validate.ConfigIdentifierPattern

func validRoleIDs(roles []string) bool {
	if len(roles) > 80 {
		return false
	}
	seen := make(map[string]bool, len(roles))
	for _, role := range roles {
		if !configIdentifier.MatchString(role) || seen[role] {
			return false
		}
		seen[role] = true
	}
	return true
}

// Supports reports whether an event participates in customer disclosure.
func Supports(eventType string) bool {
	_, ok := subscriptionEventTypes[eventType]
	return ok
}

// RecordLinkResourceID derives the stable identifier shared by producers and projection.
func RecordLinkResourceID(tenantID, projectID, relationID, sourceID, targetID string) string {
	identity, _ := json.Marshal([5]string{tenantID, projectID, relationID, sourceID, targetID})
	return uuid.NewSHA1(uuid.NameSpaceOID, identity).String()
}

var subscriptionEventTypes = map[string]struct {
	description string
	fields      []string
}{
	"project.config_published":             {"项目配置已发布，请重新读取当前配置。", []string{"revision"}},
	"work_item.created":                    {"工作项创建完成。", []string{"typeId", "ownerId", "workflowId", "businessLineId", "displayCode", "origin", "importId"}},
	RecordImportCompletedEvent:             {"工作项批量导入任务执行结束。", []string{"importId", "mode", "typeId", "status", "totalRows", "createdRows", "updatedRows", "unchangedRows", "failedRows", "skippedRows"}},
	RecordBusinessLineChangedEvent:         {"工作项的业务线归属已分配、变更或清除。", []string{"previousBusinessLineId", "businessLineId"}},
	RecordAssigneesChangedEvent:            {"工作项的负责人名单已调整。", []string{}},
	RecordFollowedEvent:                    {"有成员关注了这个工作项。", []string{}},
	RecordUnfollowedEvent:                  {"有成员取消关注这个工作项。", []string{}},
	RecordCommentMentionedEvent:            {"工作项的评论有新增成员提及。", []string{}},
	RecordRolesChangedEvent:                {"工作项中的流程角色人员已调整。", []string{"roleIds"}},
	RecordRoleAppearanceChangedEvent:       {"工作项已启用或停用部分流程角色。", []string{"activatedRoleIds", "deactivatedRoleIds"}},
	"work_item.updated":                    {"工作项的标题或自定义字段发生变更。", []string{"titleChanged", "fieldIds", "origin", "importId"}},
	"work_item.status_changed":             {"工作项从一个状态流转到另一个状态。", []string{"previousStatus", "status"}},
	"work_item.workflow_migrated":          {"工作项已采用另一个已发布的流程版本。", []string{"workflowId", "previousStatus", "status", "projectRevision"}},
	RecordTypeChangedEvent:                 {"工作项已变更为同项目中的另一种类型。", []string{"previousTypeId", "typeId", "previousStatus", "status", "statusCategory", "previousWorkflowId", "workflowId", "fieldIds", "droppedFieldIds"}},
	"work_item.archived":                   {"工作项归档。", []string{"archivedAt"}},
	"work_item.restored":                   {"已归档的工作项恢复。", []string{"previousArchivedAt"}},
	RecordTerminatedEvent:                  {"工作项已终止。", []string{"terminatedAt", "reasonId"}},
	RecordResumedEvent:                     {"已终止的工作项已恢复。", []string{"previousTerminatedAt"}},
	RecordFrozenEvent:                      {"工作项已冻结。", []string{"frozenAt"}},
	RecordUnfrozenEvent:                    {"已冻结的工作项已解冻。", []string{"previousFrozenAt"}},
	RecordDeletedEvent:                     {"工作项已移入回收站。", []string{"deletedAt"}},
	RecordRecoveredEvent:                   {"工作项已从回收站恢复。", []string{"previousDeletedAt"}},
	RecordPlanBaselineCreatedEvent:         {"工作项已创建计划基线。", []string{"baselineId"}},
	RecordPlanBaselineDeletedEvent:         {"工作项已删除计划基线。", []string{"baselineId"}},
	RecordReviewElementTrimmedEvent:        {"节点的评审要素已裁剪并移入回收站。", []string{"workflowId", "nodeId", "deliverableId"}},
	RecordReviewElementAddedEvent:          {"节点已补充评审要素。", []string{"workflowId", "nodeId", "deliverableId"}},
	RecordReviewIssueRaisedEvent:           {"节点提出新的评审问题。", []string{"workflowId", "nodeId", "issueRecordId"}},
	"work_item.linked":                     {"两个可见工作项建立关联。", []string{"relationId", "sourceId", "targetId"}},
	"work_item.unlinked":                   {"两个可见工作项解除关联。", []string{"relationId", "sourceId", "targetId"}},
	"work_item.cross_space_linked":         {"两个空间的工作项建立关联。应用须持续持有两端项目授权才能接收。", crossSpaceLinkEventFields},
	"work_item.cross_space_unlinked":       {"两个空间的工作项解除关联。应用须持续持有两端项目授权才能接收。", crossSpaceLinkEventFields},
	"work_item.node_activated":             {"节点进入可处理的一轮。", []string{"nodeId", "attempt", "workflowId"}},
	"work_item.node_confirmed":             {"具备执行权限的成员提交节点确认。", []string{"nodeId", "attempt", "workflowId", "completed", "conclusionId", "conclusionRevised", "conclusionBlocked"}},
	"work_item.node_completed":             {"节点满足完成规则或按业务线授权显式确认，并确定后续路径。", []string{"nodeId", "attempt", "workflowId", "selectedSuccessorIds", "confirmationOverridden", "completionTrigger", "conclusionId", "conclusionOutcome", "conclusionSource"}},
	"work_item.node_returned":              {"节点退回到允许的上游节点，目标轮次在满足启动条件后开始。", []string{"nodeId", "attempt", "workflowId", "targetNodeId", "targetAttempt", "delegated"}},
	RecordNodeAssigneesChangedEvent:        {"节点的独立负责人名单已更新。", []string{"nodeId", "workflowId"}},
	"work_item.node_confirmations_revoked": {"项目成员或流程角色变更后，撤销尚在进行的节点确认。", []string{"attempts"}},
}

var crossSpaceLinkEventFields = []string{"relationId", "sourceProjectId", "sourceRecordId", "targetProjectId", "targetRecordId"}

// Create imports still send the original seven fields.
var requiredImportEventFields = []string{"importId", "typeId", "status", "totalRows", "createdRows", "failedRows", "skippedRows"}

type eventFieldKind string

const (
	eventIdentifier         eventFieldKind = "identifier"
	eventWorkItemID         eventFieldKind = "work-item-id"
	eventNullableIdentifier eventFieldKind = "nullable-identifier"
	eventInteger            eventFieldKind = "positive-integer"
	eventNonNegativeInteger eventFieldKind = "non-negative-integer"
	eventBoolean            eventFieldKind = "boolean"
	eventTimestamp          eventFieldKind = "timestamp"
	eventDisplayCode        eventFieldKind = "display-code"
	eventIdentifiers        eventFieldKind = "identifiers"
	eventAttempts           eventFieldKind = "attempts"
)

var subscriptionEventFieldSpecs = map[string]struct {
	kind    eventFieldKind
	example string
}{
	"revision":               {eventInteger, `2`},
	"projectRevision":        {eventInteger, `3`},
	"typeId":                 {eventIdentifier, `"delivery"`},
	"previousTypeId":         {eventIdentifier, `"bug"`},
	"businessLineId":         {eventIdentifier, `"studio"`},
	"displayCode":            {eventDisplayCode, `"REQ-1042"`},
	"previousBusinessLineId": {eventNullableIdentifier, `null`},
	"roleIds":                {eventIdentifiers, `["reviewer"]`},
	"activatedRoleIds":       {eventIdentifiers, `["advisor"]`},
	"deactivatedRoleIds":     {eventIdentifiers, `["reviewer"]`},
	"ownerId":                {eventIdentifier, `"work-item-123"`},
	"relationId":             {eventIdentifier, `"implements"`},
	"sourceId":               {eventIdentifier, `"requirement-123"`},
	"targetId":               {eventIdentifier, `"task-456"`},
	"sourceProjectId":        {eventIdentifier, `"planning"`},
	"sourceRecordId":         {eventIdentifier, `"shot-123"`},
	"targetProjectId":        {eventIdentifier, `"production"`},
	"targetRecordId":         {eventIdentifier, `"asset-456"`},
	"workflowId":             {eventIdentifier, `"delivery-flow"`},
	"previousWorkflowId":     {eventIdentifier, `"bug-flow"`},
	"titleChanged":           {eventBoolean, `true`},
	"fieldIds":               {eventIdentifiers, `["priority"]`},
	"droppedFieldIds":        {eventIdentifiers, `["severity"]`},
	"previousStatus":         {eventIdentifier, `"in_progress"`},
	"status":                 {eventIdentifier, `"completed"`},
	"statusCategory":         {eventIdentifier, `"in_progress"`},
	"archivedAt":             {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"previousArchivedAt":     {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"terminatedAt":           {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"previousTerminatedAt":   {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"reasonId":               {eventIdentifier, `"duplicate"`},
	"frozenAt":               {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"previousFrozenAt":       {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"deletedAt":              {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"previousDeletedAt":      {eventTimestamp, `"2026-10-20T15:30:00Z"`},
	"nodeId":                 {eventIdentifier, `"review"`},
	"deliverableId":          {eventWorkItemID, `"019b76b1-5d7d-703e-8113-4eba4b56b34c"`},
	"issueRecordId":          {eventWorkItemID, `"019b76b1-5d7d-703e-8113-4eba4b56b34d"`},
	"attempt":                {eventInteger, `1`},
	"completed":              {eventBoolean, `true`},
	"confirmationOverridden": {eventBoolean, `true`},
	"completionTrigger":      {eventIdentifier, `"deliverables"`},
	"delegated":              {eventBoolean, `true`},
	"selectedSuccessorIds":   {eventIdentifiers, `["ship"]`},
	"targetNodeId":           {eventIdentifier, `"build"`},
	"targetAttempt":          {eventInteger, `2`},
	"attempts":               {eventAttempts, `[{"nodeId":"review","attempt":1}]`},
	"conclusionId":           {eventIdentifier, `"go"`},
	"conclusionOutcome":      {eventIdentifier, `"passed"`},
	"conclusionSource":       {eventIdentifier, `"rule"`},
	"conclusionRevised":      {eventBoolean, `true`},
	"conclusionBlocked":      {eventBoolean, `true`},
	"baselineId":             {eventIdentifier, `"019b76da-a801-7a87-858d-5ed207400010"`},
	"origin":                 {eventIdentifier, `"import"`},
	"importId":               {eventWorkItemID, `"019b76b1-5d7d-703e-8113-4eba4b56b34e"`},
	"mode":                   {eventIdentifier, `"update"`},
	"totalRows":              {eventNonNegativeInteger, `100`},
	"createdRows":            {eventNonNegativeInteger, `0`},
	"updatedRows":            {eventNonNegativeInteger, `93`},
	"unchangedRows":          {eventNonNegativeInteger, `5`},
	"failedRows":             {eventNonNegativeInteger, `2`},
	"skippedRows":            {eventNonNegativeInteger, `0`},
}

func EventCatalog() []EventType {
	items := make([]EventType, 0, len(subscriptionEventTypes))
	for eventType, definition := range subscriptionEventTypes {
		fields := definition.fields
		properties := make(map[string]any, len(fields))
		example := make(map[string]json.RawMessage, len(fields))
		for _, field := range fields {
			spec := subscriptionEventFieldSpecs[field]
			properties[field] = subscriptionEventFieldSchema(subscriptionEventFieldKind(eventType, field))
			example[field] = json.RawMessage(spec.example)
		}
		dataSchema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
		if configRevisionField := projectConfigEventRevisionField(eventType); configRevisionField != "" {
			dataSchema["required"] = []string{configRevisionField}
		} else if eventType == RecordImportCompletedEvent {
			dataSchema["required"] = slices.Clone(requiredImportEventFields)
			properties["mode"] = map[string]any{"type": "string", "enum": []string{"create", "update"}}
			example["status"] = json.RawMessage(`"partially_succeeded"`)
		} else if isRecordLinkEvent(eventType) || IsCrossSpaceLinkEvent(eventType) ||
			IsRecordRecycleEvent(eventType) || IsRecordReviewElementEvent(eventType) ||
			eventType == RecordReviewIssueRaisedEvent ||
			eventType == RecordBusinessLineChangedEvent || eventType == RecordRolesChangedEvent ||
			eventType == RecordRoleAppearanceChangedEvent || eventType == RecordNodeAssigneesChangedEvent ||
			eventType == RecordPlanBaselineCreatedEvent || eventType == RecordPlanBaselineDeletedEvent {
			dataSchema["required"] = slices.Clone(fields)
		}
		if eventType == RecordRolesChangedEvent {
			roleIDs := properties["roleIds"].(map[string]any)
			roleIDs["minItems"], roleIDs["maxItems"], roleIDs["uniqueItems"] = 1, 80, true
		}
		items = append(items, EventType{Type: eventType, SchemaVersion: 1, Fields: slices.Clone(fields),
			RequiredScope: "events:read", Description: definition.description, DataSchema: dataSchema, Example: example})
	}
	slices.SortFunc(items, func(a, b EventType) int {
		return cmp.Compare(a.Type, b.Type)
	})
	return items
}

func isRecordLinkEvent(eventType string) bool {
	return eventType == "work_item.linked" || eventType == "work_item.unlinked"
}

func IsCrossSpaceLinkEvent(eventType string) bool {
	return eventType == "work_item.cross_space_linked" || eventType == "work_item.cross_space_unlinked"
}

func IsRecordRecycleEvent(eventType string) bool {
	return eventType == RecordDeletedEvent || eventType == RecordRecoveredEvent
}

func IsRecordReviewElementEvent(eventType string) bool {
	return eventType == RecordReviewElementTrimmedEvent || eventType == RecordReviewElementAddedEvent
}

func projectConfigEventRevisionField(eventType string) string {
	switch eventType {
	case "project.config_published":
		return "revision"
	default:
		return ""
	}
}

func subscriptionEventFieldKind(eventType, field string) eventFieldKind {
	if eventType == RecordBusinessLineChangedEvent && field == "businessLineId" {
		return eventNullableIdentifier
	}
	return subscriptionEventFieldSpecs[field].kind
}

func subscriptionEventFieldSchema(kind eventFieldKind) map[string]any {
	switch kind {
	case eventIdentifier:
		return map[string]any{"type": "string", "pattern": configIdentifier.String()}
	case eventWorkItemID:
		return map[string]any{"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"}
	case eventNullableIdentifier:
		return map[string]any{"type": []string{"string", "null"}, "pattern": configIdentifier.String()}
	case eventInteger:
		return map[string]any{"type": "integer", "minimum": 1}
	case eventNonNegativeInteger:
		return map[string]any{"type": "integer", "minimum": 0}
	case eventBoolean:
		return map[string]any{"type": "boolean"}
	case eventTimestamp:
		return map[string]any{"type": "string", "format": "date-time"}
	case eventDisplayCode:
		return map[string]any{"type": "string", "pattern": validate.RecordDisplayCodePattern.String(), "maxLength": 32}
	case eventIdentifiers:
		return map[string]any{"type": "array", "items": subscriptionEventFieldSchema(eventIdentifier)}
	case eventAttempts:
		return map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "required": []string{"nodeId", "attempt"}, "additionalProperties": false,
			"properties": map[string]any{"nodeId": subscriptionEventFieldSchema(eventIdentifier), "attempt": subscriptionEventFieldSchema(eventInteger)},
		}}
	default:
		return nil
	}
}

func NormalizeSubscriptionEventTypes(types []string) ([]string, error) {
	if len(types) == 0 || len(types) > len(subscriptionEventTypes) {
		return nil, errs.Invalid("invalid_event_types", "请选择要订阅的公开事件类型")
	}
	eventTypes := slices.Clone(types)
	slices.Sort(eventTypes)
	for index, eventType := range eventTypes {
		if _, supported := subscriptionEventTypes[eventType]; !supported || (index > 0 && eventType == eventTypes[index-1]) {
			return nil, errs.Invalid("invalid_event_types", "订阅事件类型无效或重复")
		}
	}
	return eventTypes, nil
}

func ProjectSubscriptionEvent(payload []byte) (SubscriptionEvent, error) {
	var event SubscriptionEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return SubscriptionEvent{}, errors.New("invalid subscription event envelope")
	}
	definition, supported := subscriptionEventTypes[event.Type]
	configRevisionField := projectConfigEventRevisionField(event.Type)
	resourceType := "work_item"
	if configRevisionField != "" {
		resourceType = "project_config"
	} else if isRecordLinkEvent(event.Type) {
		resourceType = "record_link"
	} else if IsCrossSpaceLinkEvent(event.Type) {
		resourceType = "cross_space_link"
	} else if event.Type == RecordImportCompletedEvent {
		resourceType = "record_import"
	}
	if !supported || event.SchemaVersion != 1 || event.Resource.Type != resourceType ||
		!configIdentifier.MatchString(event.ID) || !configIdentifier.MatchString(event.Resource.ID) ||
		!configIdentifier.MatchString(event.TenantID) || !configIdentifier.MatchString(event.ProjectID) || event.OccurredAt.IsZero() {
		return SubscriptionEvent{}, errors.New("unsupported subscription event envelope")
	}
	if configRevisionField != "" {
		var revision int64
		if event.Resource.ID != event.ProjectID || event.Resource.Revision < 1 ||
			json.Unmarshal(event.Data[configRevisionField], &revision) != nil || revision != event.Resource.Revision {
			return SubscriptionEvent{}, errors.New("invalid project configuration event revision")
		}
	}
	if resourceType == "record_link" {
		var link struct{ RelationID, SourceID, TargetID string }
		if json.Unmarshal(event.Data["relationId"], &link.RelationID) != nil ||
			json.Unmarshal(event.Data["sourceId"], &link.SourceID) != nil || json.Unmarshal(event.Data["targetId"], &link.TargetID) != nil ||
			!configIdentifier.MatchString(link.RelationID) || !configIdentifier.MatchString(link.SourceID) ||
			!configIdentifier.MatchString(link.TargetID) || link.SourceID == link.TargetID || event.Resource.Revision != 0 ||
			event.Resource.ID != RecordLinkResourceID(event.TenantID, event.ProjectID, link.RelationID, link.SourceID, link.TargetID) {
			return SubscriptionEvent{}, errors.New("invalid record link event resource")
		}
	}
	if resourceType == "cross_space_link" {
		if err := validateCrossSpaceLinkEvent(event); err != nil {
			return SubscriptionEvent{}, err
		}
	}
	if event.Actor != nil {
		switch event.Actor.Kind {
		case "member":
			event.Actor = &SubscriptionEventActor{Kind: "member"}
		case "application":
			if !configIdentifier.MatchString(event.Actor.ApplicationID) || !configIdentifier.MatchString(event.Actor.InstallationID) {
				event.Actor = nil
			}
		default:
			event.Actor = nil
		}
	}
	public := make(map[string]json.RawMessage, len(definition.fields))
	for _, field := range definition.fields {
		if raw, ok := projectSubscriptionEventField(subscriptionEventFieldKind(event.Type, field), event.Data[field]); ok {
			public[field] = raw
		}
	}
	if event.Type == RecordBusinessLineChangedEvent && len(public) != len(definition.fields) {
		return SubscriptionEvent{}, errors.New("invalid business line change event data")
	}
	if (event.Type == RecordAssigneesChangedEvent || event.Type == RecordFollowedEvent ||
		event.Type == RecordUnfollowedEvent || event.Type == RecordCommentMentionedEvent) && event.Resource.Revision < 1 {
		return SubscriptionEvent{}, errors.New("invalid work item event resource revision")
	}
	if event.Type == RecordRolesChangedEvent {
		var roles []string
		if event.Resource.Revision < 1 || json.Unmarshal(public["roleIds"], &roles) != nil || len(roles) == 0 || !validRoleIDs(roles) {
			return SubscriptionEvent{}, errors.New("invalid role assignment change event data")
		}
	}
	if event.Type == RecordRoleAppearanceChangedEvent && (event.Resource.Revision < 1 || len(public) != len(definition.fields)) {
		return SubscriptionEvent{}, errors.New("invalid role appearance change event data")
	}
	if event.Type == RecordNodeAssigneesChangedEvent && (event.Resource.Revision < 1 || len(public) != len(definition.fields)) {
		return SubscriptionEvent{}, errors.New("invalid node assignee change event data")
	}
	if (event.Type == RecordPlanBaselineCreatedEvent || event.Type == RecordPlanBaselineDeletedEvent) &&
		(event.Resource.Revision < 1 || len(public) != len(definition.fields)) {
		return SubscriptionEvent{}, errors.New("invalid plan baseline event data")
	}
	if IsRecordReviewElementEvent(event.Type) {
		var deliverableID string
		if event.Resource.Revision < 1 || !platformid.IsValidUUIDv7(event.Resource.ID) ||
			len(public) != len(definition.fields) || json.Unmarshal(public["deliverableId"], &deliverableID) != nil ||
			deliverableID == event.Resource.ID {
			return SubscriptionEvent{}, errors.New("invalid review element event data")
		}
	}
	if event.Type == RecordReviewIssueRaisedEvent {
		var issueID string
		if event.Resource.Revision < 1 || !platformid.IsValidUUIDv7(event.Resource.ID) ||
			len(public) != len(definition.fields) || json.Unmarshal(public["issueRecordId"], &issueID) != nil ||
			issueID == event.Resource.ID {
			return SubscriptionEvent{}, errors.New("invalid review issue event data")
		}
	}
	if event.Type == RecordImportCompletedEvent {
		var importID, status, mode string
		for _, field := range requiredImportEventFields {
			if _, ok := public[field]; !ok {
				return SubscriptionEvent{}, errors.New("invalid record import event data")
			}
		}
		if rawMode, ok := public["mode"]; ok {
			if json.Unmarshal(rawMode, &mode) != nil || (mode != "create" && mode != "update") {
				return SubscriptionEvent{}, errors.New("invalid record import event data")
			}
		}
		if event.Resource.Revision != 0 || !platformid.IsValidUUIDv7(event.Resource.ID) ||
			json.Unmarshal(public["importId"], &importID) != nil || importID != event.Resource.ID ||
			json.Unmarshal(public["status"], &status) != nil ||
			(status != "succeeded" && status != "partially_succeeded" &&
				status != "failed" && status != "canceled") {
			return SubscriptionEvent{}, errors.New("invalid record import event data")
		}
	}
	if IsRecordRecycleEvent(event.Type) {
		if event.Resource.Revision < 1 || len(public) != len(definition.fields) {
			return SubscriptionEvent{}, errors.New("invalid work item recycle event data")
		}
		event.Actor = nil
	}
	event.Data = public
	return event, nil
}

func validateCrossSpaceLinkEvent(event SubscriptionEvent) error {
	invalidEvent := errors.New("invalid cross-space link event resource")
	if event.Resource.Revision != 0 {
		return invalidEvent
	}
	ids := make(map[string]string, len(crossSpaceLinkEventFields))
	for _, field := range crossSpaceLinkEventFields {
		var id string
		if json.Unmarshal(event.Data[field], &id) != nil || !configIdentifier.MatchString(id) {
			return invalidEvent
		}
		ids[field] = id
	}
	source, target := ids["sourceProjectId"], ids["targetProjectId"]
	if source == target || (event.ProjectID != source && event.ProjectID != target) {
		return invalidEvent
	}
	return nil
}

func ProjectScopedSubscriptionEvent(payload []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	event, err := ProjectSubscriptionEvent(payload)
	if err != nil {
		return SubscriptionEvent{}, err
	}
	if event.ID != id || event.Type != eventType || event.TenantID != tenantID || event.ProjectID != projectID {
		return SubscriptionEvent{}, errors.New("subscription outbox scope mismatch")
	}
	return event, nil
}

// ProjectCustomerSubscriptionEvent keeps internal record metadata out of customer feeds.
func ProjectCustomerSubscriptionEvent(payload []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	event, err := ProjectScopedSubscriptionEvent(payload, tenantID, projectID, id, eventType)
	if err != nil {
		return SubscriptionEvent{}, err
	}
	if event.Resource.Type == "work_item" {
		event.Resource.Revision = 0
	}
	// Only imports expose their creation origin in the subscription contract.
	if event.Type == "work_item.created" {
		var origin string
		if json.Unmarshal(event.Data["origin"], &origin) == nil && origin == "move" {
			delete(event.Data, "origin")
		}
	}
	return event, nil
}

func projectSubscriptionEventField(kind eventFieldKind, raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	switch kind {
	case eventIdentifier:
		var value string
		return raw, json.Unmarshal(raw, &value) == nil && configIdentifier.MatchString(value)
	case eventWorkItemID:
		var value string
		return raw, json.Unmarshal(raw, &value) == nil && platformid.IsValidUUIDv7(value)
	case eventNullableIdentifier:
		var value *string
		return raw, json.Unmarshal(raw, &value) == nil && (value == nil || configIdentifier.MatchString(*value))
	case eventInteger:
		var value int64
		return raw, json.Unmarshal(raw, &value) == nil && value > 0
	case eventNonNegativeInteger:
		var value int64
		return raw, json.Unmarshal(raw, &value) == nil && value >= 0
	case eventBoolean:
		var value *bool
		return raw, json.Unmarshal(raw, &value) == nil && value != nil
	case eventTimestamp:
		var value time.Time
		return raw, json.Unmarshal(raw, &value) == nil && !value.IsZero()
	case eventDisplayCode:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, false
		}
		_, _, ok := validate.ParseRecordDisplayCode(value)
		return raw, ok
	case eventIdentifiers:
		var identifiers []string
		if json.Unmarshal(raw, &identifiers) != nil || identifiers == nil {
			return nil, false
		}
		for _, id := range identifiers {
			if !configIdentifier.MatchString(id) {
				return nil, false
			}
		}
		return raw, true
	case eventAttempts:
		var attempts []struct {
			NodeID  string `json:"nodeId"`
			Attempt int    `json:"attempt"`
		}
		if json.Unmarshal(raw, &attempts) != nil || attempts == nil {
			return nil, false
		}
		for _, attempt := range attempts {
			if !configIdentifier.MatchString(attempt.NodeID) || attempt.Attempt < 1 {
				return nil, false
			}
		}
		sanitized, err := json.Marshal(attempts)
		return sanitized, err == nil
	default:
		return nil, false
	}
}
