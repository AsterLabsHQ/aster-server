package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

// AuthoringValidation applies the same strict transport rules to project
// automation rules and presets embedded in project or template configuration.
type AuthoringValidation struct {
	ValidateObjectProperties     func([]byte, ...string) error
	ValidateObjectMembers        func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateFieldAssignments     func([]byte) error
	ValidateIdentifierList       func(json.RawMessage, int, int, func(string) bool) error
	DecodeMetricChartRef         func(json.RawMessage) (notificationmodel.MetricChartRef, error)
	ValidateRecipients           func(automationmodel.AutomationTrigger, []automationmodel.AutomationNotificationRecipient) error
	ValidateNotificationTemplate func(*notificationmodel.NotificationTemplate) error
}

const automationCollectionScheduled = "automation.collection_scheduled"

const automationSendNotification = "send_notification"

const automationSendChannelMessage = "send_channel_message"

const automationRecurringScheduled = "automation.recurring_scheduled"

const automationSendMetricDigest = "send_metric_digest"

const automationSetDates = "set_dates"

func (v AuthoringValidation) Templates(value json.RawMessage) error {
	var presets []json.RawMessage
	if err := json.Unmarshal(value, &presets); err != nil {
		return err
	}
	for _, preset := range presets {
		if err := v.template(preset); err != nil {
			return err
		}
	}
	return nil
}

func (v AuthoringValidation) template(raw []byte) error {
	if err := v.ValidateObjectProperties(raw, "id", "name", "trigger", "conditionMatch", "conditions", "action", "actions"); err != nil {
		return err
	}
	var trigger, conditionMatch, matchConditions, action, actions json.RawMessage
	if err := v.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "trigger":
			trigger = value
		case "conditionMatch":
			conditionMatch = value
		case "conditions":
			matchConditions = value
		case "action":
			action = value
		case "actions":
			actions = value
		}
		return nil
	}); err != nil {
		return err
	}
	return v.authoring(trigger, conditionMatch, matchConditions, action, actions, true)
}

func (v AuthoringValidation) rule(raw []byte) error {
	if err := v.ValidateObjectProperties(raw, "expectedRevision", "name", "installationId", "enabled", "trigger", "conditionMatch", "conditions", "action", "actions"); err != nil {
		return err
	}
	var trigger, conditionMatch, conditions, action, actions json.RawMessage
	if err := v.ValidateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		switch name {
		case "trigger":
			trigger = value
		case "conditionMatch":
			conditionMatch = value
		case "conditions":
			conditions = value
		case "action":
			action = value
		case "actions":
			actions = value
		}
		return nil
	}); err != nil {
		return err
	}
	return v.authoring(trigger, conditionMatch, conditions, action, actions, false)
}

func (v AuthoringValidation) authoring(trigger, conditionMatch, conditions, action, actions json.RawMessage, templateAction bool) error {
	var origin struct {
		EventType string `json:"eventType"`
	}
	if trigger != nil {
		if err := json.Unmarshal(trigger, &origin); err != nil {
			return err
		}
	}
	if conditionMatch != nil {
		var mode string
		if err := json.Unmarshal(conditionMatch, &mode); err != nil ||
			(mode != automationmodel.ConditionMatchAll && mode != automationmodel.ConditionMatchAny) {
			return errors.New("conditionMatch must be all or any")
		}
	}
	if action != nil && actions != nil {
		return errors.New("action and actions are mutually exclusive")
	}
	if conditions != nil {
		if err := v.conditions(conditions); err != nil {
			return err
		}
	}
	recurring := origin.EventType == automationRecurringScheduled
	if recurring && (templateAction || (action == nil && actions == nil)) {
		return errors.New("recurring schedules require a project metric digest action")
	}
	if action != nil {
		if err := v.action(action, trigger, templateAction, recurring); err != nil {
			return err
		}
	}
	if actions != nil {
		var steps []json.RawMessage
		if err := json.Unmarshal(actions, &steps); err != nil || len(steps) < 1 || len(steps) > automationmodel.MaxAutomationActions {
			return errors.New("actions must be an array of 1 to 10 steps")
		}
		if recurring && len(steps) != 1 {
			return errors.New("recurring schedules allow only one metric digest action")
		}
		for _, step := range steps {
			if err := v.action(step, trigger, templateAction, recurring); err != nil {
				return err
			}
		}
	}
	if trigger == nil {
		return nil
	}
	return v.trigger(trigger, conditionMatch, conditions)
}

func (v AuthoringValidation) action(raw, trigger []byte, templateAction, recurring bool) error {
	if err := v.ValidateObjectProperties(raw, "kind", "typeId", "title", "values", "workflowId", "fromStatusId", "toStatusId", "startDate", "dueDate", "recipients", "channelId", "notificationTemplate", "charts", "memberIds", "assignees"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var kind string
	if value := fields["kind"]; value != nil {
		if err := json.Unmarshal(value, &kind); err != nil {
			return err
		}
	}
	if recurring != (kind == automationSendMetricDigest) || (templateAction && kind == automationSendMetricDigest) {
		return errors.New("metric digest actions require a recurring schedule on a project rule")
	}
	if kind != automationmodel.AutomationSetAssignees && fields["assignees"] != nil {
		return errors.New("仅指派负责人动作可设置指派对象")
	}
	switch kind {
	case automationmodel.AutomationSetAssignees:
		if len(fields) != 2 || fields["assignees"] == nil {
			return errors.New("指派负责人动作须且只能填写 kind 和 assignees")
		}
		var target automationmodel.AutomationAssignees
		if err := json.Unmarshal(fields["assignees"], &target); err != nil {
			return err
		}
		properties := []string{"kind", "mode", "onlyIfUnassigned"}
		switch target.Kind {
		case "members":
			properties = append(properties, "memberIds")
		case "role":
			properties = append(properties, "roleId")
		}
		if err := v.ValidateObjectProperties(fields["assignees"], properties...); err != nil {
			return err
		}
		return (automationmodel.AutomationAction{Kind: kind, Assignees: &target}).ValidateAssignees()
	case automationSendMetricDigest:
		return v.metricDigestAction(fields)
	case automationSendNotification:
		if len(fields) != 3 || fields["recipients"] == nil || fields["notificationTemplate"] == nil {
			return errors.New("notification actions require only kind, recipients and notificationTemplate")
		}
		if err := v.recipients(fields["recipients"], trigger); err != nil {
			return err
		}
		return v.notificationTemplate(fields["notificationTemplate"])
	case automationSendChannelMessage:
		if templateAction {
			return errors.New("space-scoped channel actions require a project rule")
		}
		var channelID string
		if len(fields) != 3 || fields["notificationTemplate"] == nil ||
			json.Unmarshal(fields["channelId"], &channelID) != nil || !platformid.IsValidUUIDv7(channelID) {
			return errors.New("channel actions require only kind, a valid channelId and notificationTemplate")
		}
		return v.notificationTemplate(fields["notificationTemplate"])
	case automationSetDates:
		if fields["startDate"] == nil && fields["dueDate"] == nil {
			return errors.New("set_dates requires startDate or dueDate")
		}
		for key, value := range fields {
			switch key {
			case "kind":
			case "startDate", "dueDate":
				var date string
				if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || json.Unmarshal(value, &date) != nil {
					return errors.New("set_dates date values must be strings")
				}
			default:
				return errors.New("set_dates accepts only kind, startDate and dueDate")
			}
		}
		return nil
	}
	if fields["recipients"] != nil || fields["channelId"] != nil || fields["notificationTemplate"] != nil ||
		fields["charts"] != nil || fields["memberIds"] != nil || fields["startDate"] != nil || fields["dueDate"] != nil {
		return errors.New("action properties do not match the selected action kind")
	}
	if values := fields["values"]; values != nil {
		return v.ValidateFieldAssignments(values)
	}
	return nil
}

func (v AuthoringValidation) metricDigestAction(fields map[string]json.RawMessage) error {
	members, channel := fields["memberIds"], fields["channelId"]
	if len(fields) != 3 || (members == nil) == (channel == nil) {
		return errors.New("metric digests require charts and either memberIds or channelId")
	}
	var charts []json.RawMessage
	if err := json.Unmarshal(fields["charts"], &charts); err != nil || len(charts) < 1 || len(charts) > automationmodel.MaxMetricDigestCharts {
		return errors.New("metric digests require one to ten charts")
	}
	seen := make(map[string]struct{}, len(charts))
	for _, raw := range charts {
		ref, err := v.DecodeMetricChartRef(raw)
		if err != nil {
			return err
		}
		if ref.Kind == "work_item_type_detail" {
			return errors.New("metric digests accept panorama, project view and metric board charts")
		}
		if _, duplicate := seen[ref.ChartID]; duplicate {
			return errors.New("metric digest charts must be unique")
		}
		seen[ref.ChartID] = struct{}{}
	}
	if members != nil {
		return v.ValidateIdentifierList(members, 1, automationmodel.MaxMetricDigestMembers, automationmodel.ValidIdentifier)
	}
	var channelID string
	if err := json.Unmarshal(channel, &channelID); err != nil || !platformid.IsValidUUIDv7(channelID) {
		return errors.New("supply a valid notification channel ID")
	}
	return nil
}

func (v AuthoringValidation) recipients(recipientJSON, trigger []byte) error {
	var selectors []json.RawMessage
	if err := json.Unmarshal(recipientJSON, &selectors); err != nil {
		return err
	}
	for _, selector := range selectors {
		if err := v.ValidateObjectProperties(selector, "kind", "memberIds", "roleIds", "addedOnly"); err != nil {
			return err
		}
	}
	var recipients []automationmodel.AutomationNotificationRecipient
	if err := json.Unmarshal(recipientJSON, &recipients); err != nil {
		return err
	}
	var source automationmodel.AutomationTrigger
	if len(trigger) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(trigger))
		decoder.UseNumber()
		if err := decoder.Decode(&source); err != nil {
			return err
		}
	}
	return v.ValidateRecipients(source, recipients)
}

func (v AuthoringValidation) notificationTemplate(templateJSON []byte) error {
	if err := v.ValidateObjectProperties(templateJSON, "title", "paragraphs", "fields"); err != nil {
		return err
	}
	var templateFields struct {
		Fields []json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(templateJSON, &templateFields); err != nil {
		return err
	}
	for _, field := range templateFields.Fields {
		if err := v.ValidateObjectProperties(field, "label", "fieldId"); err != nil {
			return err
		}
	}
	var template notificationmodel.NotificationTemplate
	if err := json.Unmarshal(templateJSON, &template); err != nil {
		return err
	}
	return v.ValidateNotificationTemplate(&template)
}

func (v AuthoringValidation) trigger(raw, conditionMatch, conditions []byte) error {
	if err := v.ValidateObjectProperties(raw, "eventType", "typeId", "fieldId", "statusId", "nodeId", "nodeIds", "workflowId", "includeImported", "deadline", "dwell", "collection", "schedule"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var eventType string
	_ = json.Unmarshal(fields["eventType"], &eventType)
	if fields["includeImported"] != nil {
		var includeImported bool
		if err := json.Unmarshal(fields["includeImported"], &includeImported); err != nil {
			return errors.New("includeImported must be a boolean")
		}
		if eventType != "work_item.created" {
			return errors.New("includeImported is only supported for work_item.created triggers")
		}
	}
	if eventType == automationCollectionScheduled {
		return v.collectionTrigger(raw, conditions, fields)
	}
	if eventType == automationRecurringScheduled {
		return v.recurringTrigger(raw, conditionMatch, conditions, fields["schedule"])
	}
	if fields["schedule"] != nil {
		return errors.New("schedule settings require a recurring trigger")
	}
	if fields["collection"] != nil {
		return errors.New("collection settings require a collection schedule trigger")
	}
	if deadline := fields["deadline"]; deadline != nil {
		if err := v.deadline(deadline); err != nil {
			return err
		}
	}
	if dwell := fields["dwell"]; dwell != nil {
		if err := v.ValidateObjectProperties(dwell, "source", "durationMinutes"); err != nil {
			return err
		}
	}
	if fields["nodeIds"] != nil {
		if err := v.nodeIDs(fields, eventType); err != nil {
			return err
		}
	}
	if eventType == "work_item.dwell_elapsed" {
		return v.dwellSelector(fields)
	}
	return nil
}

func (v AuthoringValidation) recurringTrigger(raw, conditionMatch, conditions, calendar json.RawMessage) error {
	if err := v.ValidateObjectProperties(raw, "eventType", "schedule"); err != nil {
		return err
	}
	if err := v.ValidateObjectProperties(calendar, "frequency", "every", "startDate", "endDate", "localTime", "timeZone", "weekday", "monthDay"); err != nil {
		return err
	}
	if conditionMatch != nil {
		var mode string
		if json.Unmarshal(conditionMatch, &mode) != nil || mode != automationmodel.ConditionMatchAll {
			return errors.New("recurring schedules do not use work item condition match modes")
		}
	}
	var matches []json.RawMessage
	if conditions != nil && (json.Unmarshal(conditions, &matches) != nil || len(matches) != 0) {
		return errors.New("recurring schedules do not use work item conditions")
	}
	var schedule automationCalendarJSON
	if err := json.Unmarshal(calendar, &schedule); err != nil {
		return err
	}
	return validateAutomationCalendar(schedule)
}

type automationCalendarJSON struct {
	Frequency string            `json:"frequency"`
	Every     int               `json:"every"`
	StartDate string            `json:"startDate"`
	EndDate   *string           `json:"endDate"`
	LocalTime string            `json:"localTime"`
	TimeZone  string            `json:"timeZone"`
	Weekday   *int              `json:"weekday"`
	MonthDay  *int              `json:"monthDay"`
	Filters   []json.RawMessage `json:"filters"`
}

func (v AuthoringValidation) collectionTrigger(raw, conditions []byte, fields map[string]json.RawMessage) error {
	if err := v.ValidateObjectProperties(raw, "eventType", "typeId", "collection"); err != nil {
		return err
	}
	var typeID string
	if json.Unmarshal(fields["typeId"], &typeID) != nil || !automationmodel.ValidIdentifier(typeID) {
		return errors.New("collection schedule requires a valid work item type")
	}
	collection := fields["collection"]
	if err := v.ValidateObjectProperties(collection, "frequency", "every", "startDate", "endDate", "localTime", "timeZone", "weekday", "monthDay", "filters"); err != nil {
		return err
	}
	var schedule automationCalendarJSON
	if err := json.Unmarshal(collection, &schedule); err != nil {
		return err
	}
	if err := validateAutomationCalendar(schedule); err != nil {
		return err
	}
	var matches []json.RawMessage
	if conditions != nil {
		if err := json.Unmarshal(conditions, &matches); err != nil {
			return err
		}
	}
	if count := len(matches) + len(schedule.Filters); count < 1 || count > 20 {
		return errors.New("collection schedules require 1 to 20 combined conditions and filters")
	}
	if err := v.collectionFilters(schedule.Filters); err != nil {
		return err
	}
	return v.conditionList(matches)
}

func validateAutomationCalendar(schedule automationCalendarJSON) error {
	switch schedule.Frequency {
	case "day":
		if schedule.Weekday != nil || schedule.MonthDay != nil {
			return errors.New("daily schedules do not accept weekday or monthDay")
		}
	case "week":
		if schedule.Weekday == nil || *schedule.Weekday < 1 || *schedule.Weekday > 7 || schedule.MonthDay != nil {
			return errors.New("weekly schedules require an ISO weekday and do not accept monthDay")
		}
	case "month":
		if schedule.MonthDay == nil || (*schedule.MonthDay != -1 && (*schedule.MonthDay < 1 || *schedule.MonthDay > 31)) || schedule.Weekday != nil {
			return errors.New("monthly schedules require a month day and do not accept weekday")
		}
	default:
		return errors.New("unknown schedule frequency")
	}
	if schedule.Every < 1 || schedule.Every > 365 {
		return errors.New("schedule interval must be an integer from 1 to 365")
	}
	if !validAutomationCollectionDate(schedule.StartDate) || (schedule.EndDate != nil &&
		(!validAutomationCollectionDate(*schedule.EndDate) || *schedule.EndDate < schedule.StartDate)) {
		return errors.New("schedule requires ordered calendar dates")
	}
	clock, err := time.Parse("15:04", schedule.LocalTime)
	if err != nil || clock.Format("15:04") != schedule.LocalTime {
		return errors.New("schedule requires HH:MM local time")
	}
	if schedule.TimeZone == "" || len(schedule.TimeZone) > 128 || strings.TrimSpace(schedule.TimeZone) != schedule.TimeZone {
		return errors.New("schedule requires a time zone")
	}
	return nil
}

func validAutomationCollectionDate(value string) bool {
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}

func (v AuthoringValidation) deadline(raw []byte) error {
	if err := v.ValidateObjectProperties(raw, "source", "offsetDays", "localTime", "timeZone", "recurrence"); err != nil {
		return err
	}
	var deadline struct {
		Recurrence json.RawMessage `json:"recurrence"`
	}
	if err := json.Unmarshal(raw, &deadline); err != nil {
		return err
	}
	if deadline.Recurrence == nil {
		return nil
	}
	if err := v.ValidateObjectProperties(deadline.Recurrence, "everyDays", "stopWhen"); err != nil {
		return err
	}
	var recurrence struct {
		EveryDays int               `json:"everyDays"`
		StopWhen  []json.RawMessage `json:"stopWhen"`
	}
	if err := json.Unmarshal(deadline.Recurrence, &recurrence); err != nil {
		return err
	}
	if recurrence.EveryDays < 1 || recurrence.EveryDays > 365 {
		return errors.New("recurrence.everyDays must be an integer from 1 to 365")
	}
	if recurrence.StopWhen != nil && (len(recurrence.StopWhen) == 0 || len(recurrence.StopWhen) > 20) {
		return errors.New("recurrence.stopWhen must contain 1 to 20 conditions")
	}
	return v.conditionList(recurrence.StopWhen)
}

func (v AuthoringValidation) conditions(raw json.RawMessage) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("conditions must be an array")
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	return v.conditionList(list)
}

func (v AuthoringValidation) conditionList(conditions []json.RawMessage) error {
	if len(conditions) > automationmodel.MaxAutomationConditions {
		return errors.New("automation conditions exceed maximum count")
	}
	for _, rawCondition := range conditions {
		if err := v.ValidateObjectProperties(rawCondition, "fieldId", "property", "operator", "equals", "value"); err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rawCondition, &fields); err != nil {
			return err
		}
		hasField := fields["fieldId"] != nil
		hasProperty := fields["property"] != nil
		if hasField == hasProperty {
			return errors.New("automation condition requires either fieldId or property")
		}
		if hasField {
			var fieldID string
			if err := json.Unmarshal(fields["fieldId"], &fieldID); err != nil || !automationmodel.ValidIdentifier(fieldID) {
				return errors.New("automation condition requires a valid fieldId")
			}
		} else {
			var property string
			if err := json.Unmarshal(fields["property"], &property); err != nil || !validConditionProperty(property) {
				return errors.New("automation condition requires a supported property")
			}
		}
		op := automationmodel.ConditionOperatorEquals
		if rawOp := fields["operator"]; rawOp != nil {
			var parsed string
			if err := json.Unmarshal(rawOp, &parsed); err != nil || parsed == "" {
				return errors.New("automation condition operator must be a non-empty string")
			}
			op = parsed
		}
		hasEquals := fields["equals"] != nil
		hasValue := fields["value"] != nil
		if hasEquals && hasValue {
			return errors.New("automation condition cannot specify both equals and value")
		}
		switch op {
		case automationmodel.ConditionOperatorIsEmpty, automationmodel.ConditionOperatorIsSet:
			if hasEquals || hasValue {
				return errors.New("presence condition operators do not accept an operand")
			}
		case automationmodel.ConditionOperatorEquals:
			operand := fields["equals"]
			if !hasEquals {
				operand = fields["value"]
			}
			if !validConditionScalar(operand) {
				return errors.New("automation condition equals must be a scalar")
			}
		case automationmodel.ConditionOperatorNotEquals, automationmodel.ConditionOperatorGreater,
			automationmodel.ConditionOperatorLess, automationmodel.ConditionOperatorContains:
			if hasEquals || !validConditionScalar(fields["value"]) {
				return errors.New("automation condition operator requires a scalar value")
			}
		case automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			if hasEquals || !hasValue {
				return errors.New("set condition operator requires a value array")
			}
			var rawItems []json.RawMessage
			if err := json.Unmarshal(fields["value"], &rawItems); err != nil ||
				len(rawItems) == 0 || len(rawItems) > automationmodel.MaxAutomationConditionListItems {
				return errors.New("set condition operator requires a non-empty string array")
			}
			for _, item := range rawItems {
				var text string
				if bytes.Equal(bytes.TrimSpace(item), []byte("null")) || !validate.ValidFieldJSON(item) ||
					json.Unmarshal(item, &text) != nil || text == "" || strings.ContainsRune(text, 0) ||
					utf8.RuneCountInString(text) > automationmodel.MaxAutomationConditionListItemRunes {
					return errors.New("set condition operator requires a non-empty string array")
				}
			}
		default:
			return errors.New("unsupported automation condition operator")
		}
	}
	return nil
}

func validConditionProperty(property string) bool {
	switch property {
	case automationmodel.ConditionPropertyStatus, automationmodel.ConditionPropertyAssignee,
		automationmodel.ConditionPropertyType, automationmodel.ConditionPropertyDueDate:
		return true
	default:
		return false
	}
}

func validConditionScalar(raw json.RawMessage) bool {
	if len(raw) == 0 || !validate.ValidFieldJSON(raw) {
		return false
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return false
	}
	switch typed := value.(type) {
	case bool, json.Number:
		return true
	case string:
		return !strings.ContainsRune(typed, 0) && utf8.RuneCountInString(typed) <= automationmodel.MaxAutomationConditionTextRunes
	default:
		return false
	}
}

func (v AuthoringValidation) nodeIDs(fields map[string]json.RawMessage, eventType string) error {
	if fields["nodeId"] != nil {
		return errors.New("nodeId and nodeIds are mutually exclusive")
	}
	if fields["fieldId"] != nil || fields["statusId"] != nil {
		return errors.New("nodeIds does not accept fieldId or statusId")
	}
	var source struct {
		Source string `json:"source"`
	}
	switch eventType {
	case "work_item.date_reached":
		if fields["dwell"] != nil {
			return errors.New("node date triggers do not accept dwell")
		}
		if err := json.Unmarshal(fields["deadline"], &source); err != nil {
			return err
		}
		if source.Source != "node_planned_start" && source.Source != "node_planned_due" {
			return errors.New("nodeIds requires a node date source")
		}
	case "work_item.dwell_elapsed":
		if fields["deadline"] != nil {
			return errors.New("node dwell triggers do not accept deadline")
		}
		if err := json.Unmarshal(fields["dwell"], &source); err != nil {
			return err
		}
		if source.Source != "node" {
			return errors.New("nodeIds requires a node dwell source")
		}
	default:
		return errors.New("nodeIds is limited to node date and node dwell triggers")
	}
	var workflowID string
	if json.Unmarshal(fields["workflowId"], &workflowID) != nil || !automationmodel.ValidIdentifier(workflowID) {
		return errors.New("nodeIds requires a valid workflow identifier")
	}
	var ids []string
	if json.Unmarshal(fields["nodeIds"], &ids) != nil || len(ids) < 1 || len(ids) > 50 {
		return errors.New("nodeIds requires 1 to 50 identifiers")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !automationmodel.ValidIdentifier(id) || seen[id] {
			return errors.New("nodeIds requires unique, valid node identifiers")
		}
		seen[id] = true
	}
	return nil
}

func (v AuthoringValidation) dwellSelector(fields map[string]json.RawMessage) error {
	if fields["fieldId"] != nil || fields["deadline"] != nil {
		return errors.New("dwell triggers do not accept fieldId or deadline")
	}
	var dwell struct {
		Source string `json:"source"`
	}
	if raw := fields["dwell"]; raw != nil {
		if err := json.Unmarshal(raw, &dwell); err != nil {
			return err
		}
	}
	var allowed []string
	switch dwell.Source {
	case "status":
		if fields["nodeId"] != nil {
			return errors.New("status dwell triggers do not accept nodeId")
		}
		allowed = []string{"statusId", "workflowId"}
	case "node":
		if fields["statusId"] != nil {
			return errors.New("node dwell triggers do not accept statusId")
		}
		allowed = []string{"workflowId", "nodeId"}
	}
	for _, name := range allowed {
		if raw := fields[name]; raw != nil {
			var id string
			if json.Unmarshal(raw, &id) != nil || !automationmodel.ValidIdentifier(id) {
				return errors.New("invalid dwell trigger selector identifier")
			}
		}
	}
	return nil
}
