package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/google/uuid"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/workitemkit"
)

func loadTaskTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]TaskTemplate, error) {
	items := []TaskTemplate{}
	if revision == 0 {
		return items, nil
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(snapshot->'taskTemplates', 'null'::jsonb), '[]'::jsonb)
		FROM project_config_revisions WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`,
		tenantID, projectID, revision).Scan(&raw); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func loadVisibleTaskTemplates(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, revision int64) ([]TaskTemplate, error) {
	items, err := loadTaskTemplates(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return nil, err
	}
	return filterVisibleTaskTemplates(ctx, tx, actor, projectID, items)
}

func filterVisibleTaskTemplates(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, items []TaskTemplate) ([]TaskTemplate, error) {
	if len(items) == 0 {
		return items, nil
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return nil, err
	}
	if access.admin {
		return items, nil
	}
	types, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM entity_types WHERE tenant_id = $1 AND project_id = $2
		AND (NOT $4::boolean OR visibility = 'project')
		AND (cardinality(read_group_ids) = 0 OR `+authzsql.ActivePermissionGroup(authzsql.Ref("entity_types.tenant_id"), authzsql.Ref("entity_types.project_id"), authzsql.Param(3), authzsql.UnqualifiedGroupIDsColumn())+`)`,
		actor.TenantID, projectID, access.memberID(), actor.IsApplication())
	if err != nil {
		return nil, err
	}
	visible := indexBy(types, func(id string) string { return id })
	return slices.DeleteFunc(items, func(template TaskTemplate) bool {
		return visible[template.ParentTypeID] == "" || slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool {
			return visible[item.TypeID] == "" || (actor.IsApplication() && item.AssigneeRoleID != "")
		})
	}), nil
}

func (s *Store) TaskTemplates(ctx context.Context, principal Principal, projectID string) ([]TaskTemplate, error) {
	catalog, err := s.TaskTemplateCatalog(ctx, principal, projectID)
	return catalog.Items, err
}

func (s *Store) TaskTemplateCatalog(ctx context.Context, principal Principal, projectID string) (TaskTemplateCatalog, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TaskTemplateCatalog{}, err
	}
	defer tx.Rollback()
	revision, err := projectRevisionForScope(ctx, tx, principal, projectID, ApplicationScopeWorkItemsRead, false)
	if err != nil {
		return TaskTemplateCatalog{}, err
	}
	items, err := loadVisibleTaskTemplates(ctx, tx, principal, projectID, revision)
	if err != nil {
		return TaskTemplateCatalog{}, err
	}
	access, err := loadRecordAccess(ctx, tx, principal, projectID)
	if err != nil {
		return TaskTemplateCatalog{}, err
	}
	catalog := TaskTemplateCatalog{Items: items, ConfigRevision: revision}
	if len(items) == 0 {
		return catalog, tx.Commit()
	}
	disabledTypes, err := loadDisabledProjectTypes(ctx, tx, principal.TenantID, projectID)
	if err != nil {
		return TaskTemplateCatalog{}, err
	}
	var definition *ProjectDefinition
	for i := range items {
		if condition := items[i].CreateCondition; condition != nil {
			allowed, err := access.canReadTaskTemplateSelector(ctx, Record{TypeID: items[i].ParentTypeID}, condition.FieldID, false)
			if err != nil {
				return TaskTemplateCatalog{}, err
			}
			if !allowed {
				items[i].CreateCondition = nil
			}
		}
		unavailable := hasDisabledTaskTemplateTarget(items[i], disabledTypes)
		for j := range items[i].Items {
			entry := &items[i].Items[j]
			draft := Record{TypeID: entry.TypeID}
			presets := entry.Values
			if !access.admin {
				entry.ResourceID = ""
			}
			entry.Values, err = access.projectFieldValues(ctx, draft, entry.Values)
			if err != nil {
				return TaskTemplateCatalog{}, err
			}
			if !access.admin && len(entry.InputFieldIDs) != 0 {
				fields, err := access.fieldPolicies(ctx, entry.TypeID)
				if err != nil {
					return TaskTemplateCatalog{}, err
				}
				allowedIDs := make([]string, 0, len(entry.InputFieldIDs))
				for _, id := range entry.InputFieldIDs {
					field, exists := fields[id]
					if !exists {
						continue
					}
					allowed, err := access.allowsFieldWrite(ctx, draft, field, false)
					if err != nil {
						return TaskTemplateCatalog{}, err
					}
					if allowed {
						allowedIDs = append(allowedIDs, id)
					}
				}
				if !unavailable && len(allowedIDs) != len(entry.InputFieldIDs) {
					if definition == nil {
						loaded, err := loadProjectDefinition(ctx, tx, principal.TenantID, projectID, revision)
						if err != nil {
							return TaskTemplateCatalog{}, err
						}
						definition = &loaded
					}
					unavailable = hasBlockedTaskTemplateInput(*definition, *entry, presets, allowedIDs)
				}
				entry.InputFieldIDs = allowedIDs
			}
		}
		if unavailable {
			catalog.UnavailableTemplateIDs = append(catalog.UnavailableTemplateIDs, items[i].ID)
		}
	}
	return catalog, tx.Commit()
}

func loadDisabledProjectTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (map[string]bool, error) {
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM entity_types WHERE (tenant_id, project_id) = ($1, $2) AND disabled`, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	disabled := make(map[string]bool, len(ids))
	for _, id := range ids {
		disabled[id] = true
	}
	return disabled, nil
}

func hasDisabledTaskTemplateTarget(template TaskTemplate, disabled map[string]bool) bool {
	return slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool { return disabled[item.TypeID] })
}

func hasBlockedTaskTemplateInput(definition ProjectDefinition, entry TaskTemplateItem, presets map[string]json.RawMessage, allowed []string) bool {
	var formFields map[string]ProjectFormField
	values := make(map[string]json.RawMessage, len(presets))
	kind, err := configuredProjectType(definition, entry.TypeID)
	if err != nil {
		return true
	}
	fields := projectTypeFields(definition, kind)
	for _, binding := range kind.FieldBindings {
		values[binding.FieldID] = binding.DefaultValue
	}
	if form := definitionRecordForm(definition, kind.CreateFormID); form != nil {
		formFields = indexBy(form.Fields, func(field ProjectFormField) string { return field.FieldID })
	}
	maps.Copy(values, presets)
	return slices.ContainsFunc(entry.InputFieldIDs, func(id string) bool {
		if slices.Contains(allowed, id) {
			return false
		}
		if len(presets[id]) > 0 {
			return true
		}
		field, formField := fields[id], formFields[id]
		condition := formField.RequiredWhen
		requiredByCondition := condition != nil && !slices.Contains(allowed, condition.FieldID) && projectFormConditionMatches(condition, values)
		return (field.Required || formField.Required || requiredByCondition) && !recordFormHasRequiredValue(field, values[id])
	})
}

func (s *Store) ApplyTaskTemplate(ctx context.Context, principal Principal, projectID, recordID, templateID string, input ApplyTaskTemplateInput) (ApplyTaskTemplateResult, error) {
	ctx = s.withNotificationWriter(ctx)
	input, err := normalizeTaskTemplateInput(principal, input)
	if err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	digest, err := taskTemplateRequestDigest(input)
	if err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	var result ApplyTaskTemplateResult
	// A matching template can bind children using the current eligible node owners.
	err = s.writeProjectWithTenantGuard(ctx, principal, projectID, ApplicationScopeWorkItemsWrite, true, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, principal, projectID)
		if err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, recordID, principal.IsApplication()); err != nil {
			return err
		}
		var previousHash, previousResponse []byte
		var canReplay bool
		err = tx.QueryRowContext(ctx, `SELECT applied.request_hash, applied.response,
			CASE WHEN $5 <> '' THEN COALESCE(origin.actor_installation_id = $5, false)
				WHEN origin.details @> '{"hasRuntimeValues":true}'::jsonb THEN COALESCE(origin.actor_member_id = $6, false)
				ELSE true END
			FROM task_template_applications applied
			LEFT JOIN LATERAL (
				SELECT actor_member_id, actor_installation_id, details FROM audit_events
				WHERE (tenant_id, project_id, resource_type, resource_id) =
					(applied.tenant_id, applied.project_id, 'task_template_application', applied.id)
				AND event_type = 'task_template.applied'
				ORDER BY occurred_at DESC LIMIT 1
			) origin ON true
			WHERE applied.tenant_id = $1 AND applied.project_id = $2 AND applied.parent_id = $3 AND applied.template_id = $4`,
			principal.TenantID, projectID, recordID, templateID, principal.InstallationID, principal.MemberID).
			Scan(&previousHash, &previousResponse, &canReplay)
		if err == nil {
			if err := checkTaskTemplateReplayNodeAccess(ctx, access, recordID, templateID, true); err != nil {
				return err
			}
			if !canReplay {
				return taskTemplateAlreadyApplied()
			}
			var previous ApplyTaskTemplateResult
			if err := json.Unmarshal(previousResponse, &previous); err != nil {
				return err
			}
			result.Items = make([]Record, 0, len(previous.Items))
			result.CalendarRevision = previous.CalendarRevision
			pipeline, err := recordPipelineFrom(ctx)
			if err != nil {
				return err
			}
			accessCtx, err := workItemAccessFromRecordAccess(access)
			if err != nil {
				return err
			}
			for _, receipt := range previous.Items {
				record, err := pipeline.ProjectRecordReplayTx(ctx, tx, accessCtx, workItemRecordFrom(receipt), principal.IsApplication(), "")
				if err != nil {
					return err
				}
				result.Items = append(result.Items, storeRecordFromWorkItem(record))
			}
			if !bytes.Equal(previousHash, digest[:]) {
				return taskTemplateAlreadyApplied()
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != revision {
			return conflict("stale_config_revision", "项目配置已更新，请重新加载任务模板预览后再套用")
		}
		parent, err := findRecord(ctx, tx, principal.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		templates, err := loadVisibleTaskTemplates(ctx, tx, principal, projectID, revision)
		if err != nil {
			return err
		}
		template, found := indexBy(templates, func(item TaskTemplate) string { return item.ID })[templateID]
		if !found {
			return taskTemplateNotFound()
		}
		if err := access.checkExpectedRoleDefaultsRevision(ctx, input.ExpectedRoleDefaultsRevision); err != nil {
			return err
		}
		result, err = s.applyTaskTemplateInTransaction(ctx, tx, access, principal, projectID, parent, revision, template, input, digest, false)
		return err
	})
	if err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	return result, nil
}

func taskTemplateRequestDigest(input ApplyTaskTemplateInput) ([32]byte, error) {
	// The revision guards a first application; matching retries keep their original request hash.
	input.ExpectedConfigRevision = nil
	input.ExpectedRoleDefaultsRevision = nil
	input.ExpectedCalendarRevision = nil
	input.ExpectedBusinessLineDirectoryRevision = nil
	body, err := json.Marshal(input)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(body), nil
}

func taskTemplateNotFound() error {
	return missing("task_template_not_found", "任务模板不存在或已从项目配置移除")
}

func taskTemplateAlreadyApplied() error {
	return conflict("task_template_already_applied", "此工作项已应用该任务模板，无法重复应用")
}

func (s *Store) applyTaskTemplateInTransaction(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal, projectID string, parent Record, revision int64, template TaskTemplate, input ApplyTaskTemplateInput, digest [32]byte, newParent bool) (ApplyTaskTemplateResult, error) {
	if template.ParentTypeID != parent.TypeID {
		return ApplyTaskTemplateResult{}, invalid("task_template_parent_type", "此任务模板不适用于该工作项类型")
	}
	if !newParent && template.ChangesParentPlan() {
		var err error
		ctx, err = authorizePlanTopology(ctx, tx, principal, true)
		if err != nil {
			return ApplyTaskTemplateResult{}, err
		}
	}
	if err := validateTaskTemplateParentWorkflow(ctx, access, parent, template, !newParent); err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	parentAffected := template.TargetsParentNode()
	if err := validateTaskTemplateInput(template, input); err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	if err := pipeline.CheckTaskTemplateBusinessLineDirectoryTx(ctx, tx, principal.TenantID, projectID, input.ExpectedBusinessLineDirectoryRevision); err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	var calendarRevision *int64
	var schedules []TaskTemplateScheduleItem
	if input.ScheduleDirection != "" {
		calendar, err := s.loadTenantWorkCalendar(ctx, tx, principal.TenantID)
		if err != nil {
			return ApplyTaskTemplateResult{}, err
		}
		if expected := input.ExpectedCalendarRevision; expected != nil && *expected != calendar.Revision {
			return ApplyTaskTemplateResult{}, conflict("stale_work_calendar_revision", "工作日日历已更新，请重新预览排期")
		}
		schedules, err = planTaskTemplateSchedule(ctx, calendar, template, TaskTemplateScheduleInput{
			AnchorDate: input.AnchorDate, ScheduleDirection: input.ScheduleDirection,
		})
		if err != nil {
			return ApplyTaskTemplateResult{}, err
		}
		calendarRevision = &calendar.Revision
	}
	items, err := instantiateTaskTemplate(ctx, tx, access, principal, projectID, parent, revision, template, input, schedules, newParent)
	if err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	if expected := input.ExpectedBusinessLineDirectoryRevision; expected != nil && *expected == 0 {
		// An empty directory has no head to lock before staging the children.
		if err := pipeline.CheckTaskTemplateBusinessLineDirectoryTx(ctx, tx, principal.TenantID, projectID, expected); err != nil {
			return ApplyTaskTemplateResult{}, err
		}
	}
	if parentAffected && !newParent {
		if err := bumpPlanDependencyRevision(ctx, tx, principal.TenantID, projectID, &parent); err != nil {
			return ApplyTaskTemplateResult{}, err
		}
	}
	if parentAffected {
		if err := reconcileRecordNodeStartAttempts(ctx, tx, principal, projectID, parent.ID, true); err != nil {
			return ApplyTaskTemplateResult{}, err
		}
	}
	var changed map[string]bool
	if !newParent {
		seeds := make([]string, 0, len(items)+1)
		seeds = append(seeds, parent.ID)
		for _, item := range items {
			seeds = append(seeds, item.ID)
		}
		changed, err = reconcileDeliverableAutomaticNodes(ctx, tx, principal, projectID, seeds...)
		if err != nil {
			return ApplyTaskTemplateResult{}, err
		}
	}
	result := ApplyTaskTemplateResult{Items: make([]Record, 0, len(items)), CalendarRevision: calendarRevision}
	receipt := taskTemplateApplicationReceipt{ApplyTaskTemplateResult: ApplyTaskTemplateResult{
		Items: make([]Record, 0, len(items)), CalendarRevision: calendarRevision,
	}}
	receipt.ScheduleRuleNodes = taskTemplateScheduleRuleNodeIDs(template.ScheduleRules)
	if len(receipt.ScheduleRuleNodes) != 0 || slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool { return item.OwnerNodeID != "" }) {
		pin, err := loadTaskTemplateOwnerNodeWorkflow(ctx, access, parent.ID)
		if err != nil {
			return ApplyTaskTemplateResult{}, err
		}
		receipt.OwnerNodeWorkflow = &pin
	}
	taskIDs := make([]string, 0, len(items))
	for i, item := range items {
		if len(changed) != 0 {
			item, err = findRecord(ctx, tx, principal.TenantID, projectID, item.ID)
			if err != nil {
				return ApplyTaskTemplateResult{}, err
			}
		}
		if err := access.requireVisible(ctx, item.ID); err != nil {
			return ApplyTaskTemplateResult{}, err
		}
		items[i] = item
		result.Items = append(result.Items, item)
		taskIDs = append(taskIDs, item.ID)
	}
	if err := access.projectRecords(ctx, result.Items); err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	for i, item := range result.Items {
		receipt.Items = append(receipt.Items, storeRecordFromWorkItem(pipeline.RecordReceipt(workItemRecordFrom(item), items[i].Values)))
	}
	response, err := json.Marshal(receipt)
	if err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	id := uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_template_applications
		(tenant_id, project_id, parent_id, template_id, id, config_revision, request_hash, response)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		principal.TenantID, projectID, parent.ID, template.ID, id, revision, digest[:], string(response)); err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	if err := insertTaskTemplateScheduleRules(ctx, access, parent, template, items); err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	details := map[string]any{"parentId": parent.ID, "templateId": template.ID, "taskIds": taskIDs, "configRevision": revision}
	if calendarRevision != nil {
		details["calendarRevision"] = *calendarRevision
		details["scheduleDirection"] = input.ScheduleDirection
	}
	if len(input.ItemValues) != 0 {
		details["hasRuntimeValues"] = true
	}
	err = appendEvent(ctx, tx, principal, projectID, "task_template.applied",
		eventResource{Type: "task_template_application", ID: id, Revision: 1}, details)
	return result, err
}

func normalizeTaskTemplateItemAssignments(input map[string]TaskTemplateItemAssignments) (map[string]TaskTemplateItemAssignments, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > 50 {
		return nil, invalid("invalid_task_template_item_assignments", "最多为 50 个模板子任务设置人员")
	}
	result := make(map[string]TaskTemplateItemAssignments, len(input))
	for id, assignment := range input {
		if !configIdentifier.MatchString(id) {
			return nil, invalid("invalid_task_template_item_assignments", "子任务标识无效")
		}
		if assignment.AssigneeIDs != nil {
			for _, memberID := range *assignment.AssigneeIDs {
				if !configIdentifier.MatchString(memberID) {
					return nil, invalid("invalid_assignee", "执行人员标识无效")
				}
			}
			assignees, err := normalizeAssignees(*assignment.AssigneeIDs)
			if err != nil {
				return nil, err
			}
			assignment.AssigneeIDs = &assignees
		}
		roles, err := normalizeRecordRoles(assignment.RoleAssignments)
		if err != nil {
			return nil, err
		}
		assignment.RoleAssignments = roles
		result[id] = assignment
	}
	return result, nil
}

func instantiateTaskTemplate(ctx context.Context, tx *sql.Tx, access recordAccess, principal Principal, projectID string, parent Record, revision int64, template TaskTemplate, input ApplyTaskTemplateInput, schedules []TaskTemplateScheduleItem, newParent bool) ([]Record, error) {
	inherited, err := activeTaskTemplateRoleAssignees(ctx, tx, principal, projectID, parent, template, input)
	if err != nil {
		return nil, err
	}
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return nil, err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return nil, err
	}
	items := make([]Record, 0, len(template.Items))
	ids := make(map[string]string, len(template.Items))
	var staged []workitemkit.StagedRecordCreation
	if slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool { return len(item.InitialLinks) != 0 }) {
		staged = make([]workitemkit.StagedRecordCreation, 0, len(template.Items))
	}
	for i, entry := range template.Items {
		requestedSchedule := Schedule{StartDate: input.AnchorDate, EstimateMinutes: entry.EstimateMinutes}
		if schedules != nil {
			requestedSchedule = schedules[i].Schedule
		}
		schedule, err := normalizeSchedule(&requestedSchedule)
		if err != nil {
			return nil, err
		}
		values := make(map[string]json.RawMessage, len(entry.Values)+len(input.ItemValues[entry.ID]))
		maps.Copy(values, entry.Values)
		maps.Copy(values, input.ItemValues[entry.ID])
		assignment := input.ItemAssignments[entry.ID]
		assignees := input.AssigneeIDs
		if assignment.AssigneeIDs != nil {
			assignees = *assignment.AssigneeIDs
		} else if members := inherited[entry.AssigneeRoleID]; len(members) != 0 {
			assignees = members
		}
		req := workitemkit.CreateRecordTxRequest{
			Access:         accessCtx,
			ConfigRevision: revision,
			Input: workitemkit.CreateWorkItemInput{
				TypeID: entry.TypeID, Title: entry.Title, Values: values, OwnerID: parent.ID, OwnerNodeID: entry.OwnerNodeID, WorkflowID: entry.WorkflowID,
				AssigneeIDs: assignees, RoleAssignments: assignment.RoleAssignments, Schedule: (*workitemkit.Schedule)(schedule),
			},
			TaskTemplateBaseDuration: entry.DurationWorkdays,
			TaskTemplateNewParent:    newParent,
		}
		var record Record
		if staged != nil {
			creation, err := pipeline.StageRecordCreationTx(ctx, tx, req, false)
			if err != nil {
				return nil, err
			}
			staged = append(staged, creation)
			record = storeRecordFromWorkItem(creation.Record)
		} else {
			created, err := pipeline.CreateRecordTx(ctx, tx, req)
			if err != nil {
				return nil, err
			}
			record = storeRecordFromWorkItem(created)
		}
		if err := validateTaskTemplateInitialStatus(entry, record.Workflow.Statuses, record.Status); err != nil {
			return nil, err
		}
		ids[entry.ID] = record.ID
		items = append(items, record)
	}
	if staged != nil {
		if err := finishLinkedTaskTemplate(ctx, access, pipeline, accessCtx, parent.ID, newParent, template.Items, ids, staged); err != nil {
			return nil, err
		}
	}
	for i, entry := range template.Items {
		for _, before := range entry.DependsOn {
			item := &items[i]
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id, schedule_linked)
				VALUES ($1, $2, $3, $4, $5)`, principal.TenantID, projectID, item.ID, ids[before], entry.ScheduleLinksPredecessor(before)); err != nil {
				return nil, err
			}
			item.PredecessorIDs = append(item.PredecessorIDs, ids[before])
		}
		slices.Sort(items[i].PredecessorIDs)
	}
	if err := insertTaskTemplateNodeDependencies(ctx, tx, principal.TenantID, projectID, parent, template, items, newParent); err != nil {
		return nil, err
	}
	return items, nil
}

func finishLinkedTaskTemplate(ctx context.Context, access recordAccess, pipeline workitemkit.RecordPipeline, accessCtx workitemkit.AccessContext, parentID string, newParent bool, items []TaskTemplateItem, ids map[string]string, staged []workitemkit.StagedRecordCreation) error {
	newRecords := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		newRecords[id] = struct{}{}
	}
	// All sibling IDs are assigned before resolving edges, regardless of declaration order.
	var links []Link
	for _, item := range items {
		for _, link := range item.InitialLinks {
			peer := parentID
			if link.TargetItemID != "" {
				peer = ids[link.TargetItemID]
				if peer == "" {
					return invalidTaskTemplateInitialLinks(item, "关联目标工序不存在")
				}
			}
			links = append(links, directedInitialLink(link.RelationID, link.Direction, ids[item.ID], peer))
		}
	}
	// A parent created in this same request has no existing edges outside
	// the transaction. Its ordinary endpoint read check still applies.
	var newParentID string
	if newParent {
		newParentID = parentID
	}
	inserted, err := insertInitialRecordLinks(ctx, access, links, newRecords, newParentID, 0)
	if err != nil {
		return err
	}
	// Audience rules may depend on more than one new edge. Evaluate the finished graph.
	for _, creation := range staged {
		if err := access.requireRecordAudienceAfterWrite(ctx, creation.Record.ID); err != nil {
			return err
		}
	}
	for _, creation := range staged {
		if err := pipeline.FinishRecordCreationTx(ctx, access.tx, accessCtx, creation, false); err != nil {
			return err
		}
	}
	for _, link := range inserted {
		if err := appendLinkEvent(ctx, access.tx, access.actor, access.projectID, "work_item.linked", link); err != nil {
			return err
		}
	}
	return nil
}

func activeTaskTemplateRoleAssignees(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, parent Record, template TaskTemplate, input ApplyTaskTemplateInput) (map[string][]string, error) {
	if actor.IsApplication() || len(parent.RoleAssignments) == 0 {
		return nil, nil
	}
	roleIDs := make(map[string]bool)
	for _, item := range template.Items {
		id := item.AssigneeRoleID
		if len(parent.RoleAssignments[id]) != 0 && input.ItemAssignments[item.ID].AssigneeIDs == nil {
			roleIDs[id] = true
		}
	}
	if len(roleIDs) == 0 {
		return nil, nil
	}
	assignments := make(map[string][]string, len(roleIDs))
	rows, err := tx.QueryContext(ctx, `SELECT assigned.role_id, assigned.member_id
		FROM record_role_assignments assigned
		JOIN project_members pm ON (pm.tenant_id, pm.project_id, pm.member_id) =
			(assigned.tenant_id, assigned.project_id, assigned.member_id)
		JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (pm.tenant_id, pm.member_id)
		WHERE (assigned.tenant_id, assigned.project_id, assigned.record_id) = ($1, $2, $3)
		AND assigned.role_id = ANY($4::text[]) AND tm.disabled_at IS NULL
		ORDER BY assigned.role_id, assigned.member_id`, actor.TenantID, projectID, parent.ID, slices.Collect(maps.Keys(roleIDs)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var roleID, memberID string
		if err := rows.Scan(&roleID, &memberID); err != nil {
			return nil, err
		}
		assignments[roleID] = append(assignments[roleID], memberID)
	}
	return assignments, rows.Err()
}

func checkRecordTransitionPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, current Record,
	nextStatus string, collectCause bool) (automationCause, error) {
	before, after := statusCategory(current.Workflow, current.Status), statusCategory(current.Workflow, nextStatus)
	checkStart, checkFinish := before == "todo" && after != "todo", before != "done" && after == "done"
	taskCause, err := checkTaskPredecessors(ctx, tx, tenantID, projectID, current, checkStart, checkFinish, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	activityCause, err := checkPlanActivityPredecessors(ctx, tx, tenantID, projectID, current.ID, "", checkStart, checkFinish, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	return mergeAutomationCause(taskCause, activityCause), nil
}

func checkTaskPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, current Record,
	checkStart, checkFinish, collectCause bool) (automationCause, error) {
	if len(current.PredecessorIDs) == 0 || (!checkStart && !checkFinish) {
		return automationCause{}, nil
	}
	type predecessor struct {
		kind  string
		found bool
		done  bool
		cause automationCause
	}
	dependencies, err := queryRows(ctx, tx, func(row scanner) (predecessor, error) {
		var entry predecessor
		err := row.Scan(&entry.kind, &entry.found, &entry.done, &entry.cause.ProjectID, &entry.cause.RunID)
		return entry, err
	}, `SELECT dependency.kind, r.id IS NOT NULL AND flow.snapshot IS NOT NULL, readiness.done,
		COALESCE(origin.project_id, ''), COALESCE(origin.run_id, '')
		FROM task_dependencies dependency LEFT JOIN records r
		ON (r.tenant_id,r.project_id,r.id)=(dependency.tenant_id,dependency.project_id,dependency.predecessor_id)
		`+planActivityPredecessorFlowSQL+`
		CROSS JOIN LATERAL (SELECT `+planActivityDoneSQL("''::text")+` AS done) readiness
		LEFT JOIN LATERAL (`+automationStatusOriginSelectSQL("r", "$6::boolean AND readiness.done")+`) origin ON true
		WHERE (dependency.tenant_id,dependency.project_id,dependency.task_id)=($1,$2,$3)
		AND (($4 AND dependency.kind='finish_to_start') OR ($5 AND dependency.kind='finish_to_finish'))
		ORDER BY dependency.predecessor_id`, tenantID, projectID, current.ID, checkStart, checkFinish, collectCause)
	if err != nil {
		return automationCause{}, err
	}
	var cause automationCause
	for _, dependency := range dependencies {
		if !dependency.found {
			return automationCause{}, missing("record_not_found", "工作项不存在或无法访问")
		}
		if !dependency.done {
			return automationCause{}, incompleteTaskDependency(dependency.kind)
		}
		cause = mergeAutomationCause(cause, dependency.cause)
	}
	return cause, nil
}

func checkTaskDependencyKind(kind string, checkStart, checkFinish bool) bool {
	return (kind == taskDependencyFinishToStart && checkStart) || (kind == taskDependencyFinishToFinish && checkFinish)
}

func incompleteTaskDependency(kind string) *Error {
	if kind == taskDependencyFinishToFinish {
		return &Error{Status: 409, Code: "task_predecessors_incomplete_for_finish", Message: "前置任务完成后才能完成此任务"}
	}
	return &Error{Status: 409, Code: "task_predecessors_incomplete", Message: "前置任务完成后才能开始此任务"}
}
