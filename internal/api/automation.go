package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const automationCollectionScheduled = "automation.collection_scheduled"
const automationSendNotification = "send_notification"
const automationSendChannelMessage = "send_channel_message"
const automationRecurringScheduled = "automation.recurring_scheduled"
const automationSendMetricDigest = "send_metric_digest"

func (s service) recordRollups(ctx kratoshttp.Context, actor store.Principal) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or record identifier")
	}
	result, err := s.storage.RecordRollups(ctx, actor, projectID, recordID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) listAutomationRules(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	items, err := s.storage.ListAutomationRules(ctx, actor, projectID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []store.AutomationRule `json:"items"`
	}{Items: items})
}

func (s service) getAutomationRule(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.GetAutomationRule(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) getAutomationRuleRevision(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive rule revision")
	}
	result, err := s.storage.GetAutomationRuleRevision(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) putAutomationRule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		store.AutomationRuleInput
		Enabled *bool `json:"enabled"`
	}](ctx, maxRecordValueJSONBody, validateAutomationRuleJSON)
	if !ok {
		return nil
	}
	if input.Enabled == nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_automation_definition", "specify whether the rule is enabled")
	}
	input.AutomationRuleInput.Enabled = *input.Enabled
	vars := ctx.Vars()
	result, err := s.storage.PutAutomationRule(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), input.AutomationRuleInput)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateAutomationRuleJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "name", "installationId", "enabled", "trigger", "conditions", "action"); err != nil {
		return err
	}
	var trigger, conditions, action json.RawMessage
	if err := validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		switch name {
		case "trigger":
			trigger = value
		case "conditions":
			conditions = value
		case "action":
			action = value
		}
		return nil
	}); err != nil {
		return err
	}
	return validateAutomationAuthoringJSON(trigger, conditions, action, false)
}

func validateAutomationAuthoringJSON(trigger, conditions, action json.RawMessage, templateAction bool) error {
	var origin struct {
		EventType string `json:"eventType"`
	}
	if trigger != nil {
		if err := json.Unmarshal(trigger, &origin); err != nil {
			return err
		}
	}
	recurring := origin.EventType == automationRecurringScheduled
	if recurring && (templateAction || action == nil) {
		return errors.New("recurring schedules require a project metric digest action")
	}
	if action != nil {
		if err := validateAutomationActionJSON(action, trigger, templateAction, recurring); err != nil {
			return err
		}
	}
	if trigger == nil {
		return nil
	}
	return validateAutomationTriggerJSON(trigger, conditions)
}

func validateAutomationActionJSON(raw, trigger []byte, templateAction, recurring bool) error {
	if err := validateObjectProperties(raw, "kind", "typeId", "title", "values", "workflowId", "fromStatusId", "toStatusId", "recipients", "channelId", "notificationTemplate", "charts", "memberIds"); err != nil {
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
	switch kind {
	case automationSendMetricDigest:
		return validateAutomationMetricDigestActionJSON(fields)
	case automationSendNotification:
		if len(fields) != 3 || fields["recipients"] == nil || fields["notificationTemplate"] == nil {
			return errors.New("notification actions require only kind, recipients and notificationTemplate")
		}
		if err := validateAutomationRecipientsJSON(fields["recipients"], trigger); err != nil {
			return err
		}
		return validateAutomationNotificationTemplateJSON(fields["notificationTemplate"])
	case automationSendChannelMessage:
		if templateAction {
			return errors.New("space-scoped channel actions require a project rule")
		}
		var channelID string
		if len(fields) != 3 || fields["notificationTemplate"] == nil ||
			json.Unmarshal(fields["channelId"], &channelID) != nil || !store.ValidNotificationChannelID(channelID) {
			return errors.New("channel actions require only kind, a valid channelId and notificationTemplate")
		}
		return validateAutomationNotificationTemplateJSON(fields["notificationTemplate"])
	}
	if fields["recipients"] != nil || fields["channelId"] != nil || fields["notificationTemplate"] != nil ||
		fields["charts"] != nil || fields["memberIds"] != nil {
		return errors.New("notification settings require a matching notification action")
	}
	if values := fields["values"]; values != nil {
		return validateFieldAssignmentsJSON(values)
	}
	return nil
}

func validateAutomationMetricDigestActionJSON(fields map[string]json.RawMessage) error {
	members, channel := fields["memberIds"], fields["channelId"]
	if len(fields) != 3 || (members == nil) == (channel == nil) {
		return errors.New("metric digests require charts and either memberIds or channelId")
	}
	var charts []json.RawMessage
	if err := json.Unmarshal(fields["charts"], &charts); err != nil || len(charts) < 1 || len(charts) > store.MaxMetricDigestCharts {
		return errors.New("metric digests require one to ten charts")
	}
	seen := make(map[string]struct{}, len(charts))
	for _, raw := range charts {
		ref, err := decodeMetricChartRefJSON(raw)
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
		return validatePlanningIdentifierList(members, 1, store.MaxMetricDigestMembers, validIdentifier)
	}
	var channelID string
	if err := json.Unmarshal(channel, &channelID); err != nil || !store.ValidNotificationChannelID(channelID) {
		return errors.New("supply a valid notification channel ID")
	}
	return nil
}

func validateAutomationRecipientsJSON(recipientJSON, trigger []byte) error {
	var selectors []json.RawMessage
	if err := json.Unmarshal(recipientJSON, &selectors); err != nil {
		return err
	}
	for _, selector := range selectors {
		if err := validateObjectProperties(selector, "kind", "memberIds", "roleIds", "addedOnly"); err != nil {
			return err
		}
	}
	var recipients []store.AutomationNotificationRecipient
	if err := json.Unmarshal(recipientJSON, &recipients); err != nil {
		return err
	}
	var source store.AutomationTrigger
	if len(trigger) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(trigger))
		decoder.UseNumber()
		if err := decoder.Decode(&source); err != nil {
			return err
		}
	}
	return store.ValidateAutomationNotificationRecipients(source, recipients)
}

func validateAutomationNotificationTemplateJSON(templateJSON []byte) error {
	if err := validateObjectProperties(templateJSON, "title", "paragraphs", "fields"); err != nil {
		return err
	}
	var templateFields struct {
		Fields []json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(templateJSON, &templateFields); err != nil {
		return err
	}
	for _, field := range templateFields.Fields {
		if err := validateObjectProperties(field, "label", "fieldId"); err != nil {
			return err
		}
	}
	var template store.NotificationTemplate
	if err := json.Unmarshal(templateJSON, &template); err != nil {
		return err
	}
	return store.ValidateNotificationTemplate(&template)
}

func validateAutomationTriggerJSON(raw, conditions []byte) error {
	if err := validateObjectProperties(raw, "eventType", "typeId", "fieldId", "statusId", "nodeId", "nodeIds", "workflowId", "includeImported", "deadline", "dwell", "collection", "schedule"); err != nil {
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
		return validateAutomationCollectionTriggerJSON(raw, conditions, fields)
	}
	if eventType == automationRecurringScheduled {
		return validateAutomationRecurringTriggerJSON(raw, conditions, fields["schedule"])
	}
	if fields["schedule"] != nil {
		return errors.New("schedule settings require a recurring trigger")
	}
	if fields["collection"] != nil {
		return errors.New("collection settings require a collection schedule trigger")
	}
	if deadline := fields["deadline"]; deadline != nil {
		if err := validateAutomationDeadlineJSON(deadline); err != nil {
			return err
		}
	}
	if dwell := fields["dwell"]; dwell != nil {
		if err := validateObjectProperties(dwell, "source", "durationMinutes"); err != nil {
			return err
		}
	}
	if fields["nodeIds"] != nil {
		if err := validateAutomationNodeIDsJSON(fields, eventType); err != nil {
			return err
		}
	}
	if eventType == "work_item.dwell_elapsed" {
		return validateDwellSelectorJSON(fields)
	}
	return nil
}

func validateAutomationRecurringTriggerJSON(raw, conditions, calendar json.RawMessage) error {
	if err := validateObjectProperties(raw, "eventType", "schedule"); err != nil {
		return err
	}
	if err := validateObjectProperties(calendar, "frequency", "every", "startDate", "endDate", "localTime", "timeZone", "weekday", "monthDay"); err != nil {
		return err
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

func validateAutomationCollectionTriggerJSON(raw, conditions []byte, fields map[string]json.RawMessage) error {
	if err := validateObjectProperties(raw, "eventType", "typeId", "collection"); err != nil {
		return err
	}
	var typeID string
	if json.Unmarshal(fields["typeId"], &typeID) != nil || !validIdentifier(typeID) {
		return errors.New("collection schedule requires a valid work item type")
	}
	collection := fields["collection"]
	if err := validateObjectProperties(collection, "frequency", "every", "startDate", "endDate", "localTime", "timeZone", "weekday", "monthDay", "filters"); err != nil {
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
	if err := validateAutomationCollectionFiltersJSON(schedule.Filters); err != nil {
		return err
	}
	return validateAutomationScalarConditionsJSON(matches)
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

func validateAutomationDeadlineJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "source", "offsetDays", "localTime", "timeZone", "recurrence"); err != nil {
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
	if err := validateObjectProperties(deadline.Recurrence, "everyDays", "stopWhen"); err != nil {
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
	return validateAutomationScalarConditionsJSON(recurrence.StopWhen)
}

func validateAutomationScalarConditionsJSON(conditions []json.RawMessage) error {
	for _, rawCondition := range conditions {
		if err := validateObjectProperties(rawCondition, "fieldId", "equals"); err != nil {
			return err
		}
		var condition struct {
			FieldID string `json:"fieldId"`
			Equals  any    `json:"equals"`
		}
		decoder := json.NewDecoder(bytes.NewReader(rawCondition))
		decoder.UseNumber()
		if err := decoder.Decode(&condition); err != nil {
			return err
		}
		if !validIdentifier(condition.FieldID) {
			return errors.New("automation condition requires a valid fieldId")
		}
		switch condition.Equals.(type) {
		case bool, string, json.Number:
		default:
			return errors.New("automation condition equals must be a scalar")
		}
	}
	return nil
}

func validateAutomationNodeIDsJSON(fields map[string]json.RawMessage, eventType string) error {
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
	if json.Unmarshal(fields["workflowId"], &workflowID) != nil || !validIdentifier(workflowID) {
		return errors.New("nodeIds requires a valid workflow identifier")
	}
	var ids []string
	if json.Unmarshal(fields["nodeIds"], &ids) != nil || len(ids) < 1 || len(ids) > 50 {
		return errors.New("nodeIds requires 1 to 50 identifiers")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validIdentifier(id) || seen[id] {
			return errors.New("nodeIds requires unique, valid node identifiers")
		}
		seen[id] = true
	}
	return nil
}

func validateDwellSelectorJSON(fields map[string]json.RawMessage) error {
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
			if json.Unmarshal(raw, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid dwell trigger selector identifier")
			}
		}
	}
	return nil
}

func (s service) deleteAutomationRule(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readLifecycleDeleteRevision(ctx, "automation rule")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	if err := s.storage.DeleteAutomationRule(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) pauseAutomationRule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		ExpectedRevision int64 `json:"expectedRevision"`
	}](ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.PauseAutomationRule(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), input.ExpectedRevision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) previewAutomationRule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		store.AutomationPreviewInput
		EventID  *string `json:"eventId"`
		RecordID *string `json:"recordId"`
		NodeID   *string `json:"nodeId"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "eventId", "recordId", "nodeId", "expectedRevision")
	})
	if !ok {
		return nil
	}
	if input.EventID != nil && input.RecordID != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_automation_preview_selector", "supply either an event identifier or a work item identifier")
	}
	if input.NodeID != nil {
		if input.RecordID == nil {
			return writeError(ctx, http.StatusBadRequest, "invalid_automation_preview_selector", "supply a work item identifier with the node identifier")
		}
		if !validIdentifier(*input.NodeID) {
			return writeError(ctx, http.StatusBadRequest, "invalid_node_id", "supply a valid node identifier")
		}
		input.AutomationPreviewInput.NodeID = *input.NodeID
	}
	if input.EventID != nil {
		if *input.EventID == "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_event_id", "supply a valid event identifier")
		}
		input.AutomationPreviewInput.EventID = *input.EventID
	}
	if input.RecordID != nil {
		if *input.RecordID == "" {
			return writeError(ctx, http.StatusBadRequest, "invalid_record_id", "supply a valid work item identifier")
		}
		input.AutomationPreviewInput.RecordID = *input.RecordID
	}
	vars := ctx.Vars()
	result, err := s.storage.PreviewAutomationRule(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), input.AutomationPreviewInput)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) listAutomationRuns(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readRecordPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.ListAutomationRuns(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) previewAutomationCollection(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	var expectedRevision *int64
	if revisions := query["expectedRevision"]; len(revisions) != 0 {
		revision, err := strconv.ParseInt(revisions[0], 10, 64)
		if len(revisions) != 1 || err != nil || revision < 1 {
			return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one positive expected rule revision")
		}
		expectedRevision = &revision
	}
	vars := ctx.Vars()
	result, err := s.storage.PreviewAutomationCollection(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), expectedRevision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) listAutomationCollectionBatches(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readRecordPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.ListAutomationCollectionBatches(ctx, actor, vars.Get("projectId"), vars.Get("ruleId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}
