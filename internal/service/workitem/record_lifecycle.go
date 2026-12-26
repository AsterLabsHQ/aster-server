package workitem

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// CreateWorkItem handles POST /open/v1/projects/{projectId}/records.
func (h *Handler) CreateWorkItem(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.CreateWorkItemInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, h.hooks.ValidateCreateRecordJSON)
	if !ok {
		return nil
	}
	if !h.hooks.ValidIdentifier(input.TypeID) ||
		(input.OwnerID != "" && !workitembiz.ValidWorkItemID(input.OwnerID)) ||
		(input.WorkflowID != "" && !h.hooks.ValidIdentifier(input.WorkflowID)) ||
		!h.hooks.ValidIdentifiers(input.AssigneeIDs) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid record type, workflow, owner or member identifier")
	}
	if input.OwnerNodeID != "" && input.OwnerID == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_task_owner_node", "an owner work item is required for a task's node")
	}
	if !h.hooks.ValidRoleAssignments(input.RoleAssignments) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_role_assignments", "use role identifiers and arrays of member identifiers")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision")
	}
	if input.ExpectedRoleDefaultsRevision != nil && *input.ExpectedRoleDefaultsRevision < 0 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a nonnegative role defaults revision")
	}
	if input.ExpectedCrossSpaceFieldBindingsRevision != nil && *input.ExpectedCrossSpaceFieldBindingsRevision < 0 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a nonnegative cross-space field bindings revision")
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	projectID := ctx.Vars().Get("projectId")
	if guard := input.CrossSpaceRelatedView; guard != nil {
		if err := guard.ValidateForProject(projectID); err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		if key == "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply Idempotency-Key for a cross-space view creation")
		}
		if input.ExpectedConfigRevision == nil {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the peer project's expected config revision")
		}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.CreateWorkItem(ctx, actor, projectID, input, key)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, workitembiz.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision})
}

// CopyWorkItem handles POST /open/v1/projects/{projectId}/records/{recordId}:copy.
func (h *Handler) CopyWorkItem(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.CopyWorkItemInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "title", "includeSubtasks")
	})
	if !ok {
		return nil
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	result, err := h.service.CopyWorkItem(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input, key)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

type recordTypeChangeRequest struct {
	workitembiz.RecordTypeChangeInput
	PreviewHash string `json:"previewHash"`
}

// PreviewRecordTypeChange handles POST /open/v1/projects/{projectId}/records/{recordId}:preview-type-change.
func (h *Handler) PreviewRecordTypeChange(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.readRecordTypeChange(ctx, false)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	preview, err := h.service.PreviewRecordTypeChange(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input.RecordTypeChangeInput)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

// ChangeRecordType handles POST /open/v1/projects/{projectId}/records/{recordId}:change-type.
func (h *Handler) ChangeRecordType(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.readRecordTypeChange(ctx, true)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	record, err := h.service.ChangeRecordType(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input.RecordTypeChangeInput, input.PreviewHash)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: record, Revision: record.WorkItemRevision})
}

func (h *Handler) readRecordTypeChange(ctx kratoshttp.Context, apply bool) (recordTypeChangeRequest, bool) {
	input, ok := readJSON[recordTypeChangeRequest](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		fields := []string{"targetTypeId", "targetWorkflowId", "targetStatusId", "fieldMappings", "values", "expectedRevision"}
		if apply {
			fields = append(fields, "previewHash")
		}
		if err := h.hooks.ValidateObjectProperties(raw, fields...); err != nil {
			return err
		}
		return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			switch key {
			case "fieldMappings":
				var items []json.RawMessage
				if err := json.Unmarshal(value, &items); err != nil {
					return err
				}
				for _, item := range items {
					if err := h.hooks.ValidateObjectProperties(item, "sourceFieldId", "targetFieldId"); err != nil {
						return err
					}
				}
				return nil
			case "values":
				return h.hooks.ValidateFieldAssignmentsJSON(value)
			default:
				return nil
			}
		})
	})
	if !ok {
		return input, false
	}
	if !h.hooks.ValidIdentifier(input.TargetTypeID) ||
		(input.TargetWorkflowID != "" && !h.hooks.ValidIdentifier(input.TargetWorkflowID)) ||
		(input.TargetStatusID != "" && !h.hooks.ValidIdentifier(input.TargetStatusID)) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid target type, workflow or status identifier")
		return input, false
	}
	if !input.ExpectedRevision.Valid() {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
		return input, false
	}
	for _, mapping := range input.FieldMappings {
		if !h.hooks.ValidIdentifier(mapping.SourceFieldID) || !h.hooks.ValidIdentifier(mapping.TargetFieldID) {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_type_change_field_mapping", "invalid field mapping identifier")
			return input, false
		}
	}
	for fieldID := range input.Values {
		if !h.hooks.ValidIdentifier(fieldID) {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid field identifier")
			return input, false
		}
	}
	if apply && input.PreviewHash == "" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_workflow_migration_preview", "supply the type change preview hash")
		return input, false
	}
	return input, true
}

type recordMoveRequest struct {
	workitembiz.RecordMoveInput
	PreviewHash string                       `json:"previewHash"`
	Revision    workitembiz.WorkItemRevision `json:"revision"`
}

// PreviewRecordMove handles POST /open/v1/projects/{projectId}/records/{recordId}:preview-move.
func (h *Handler) PreviewRecordMove(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.readRecordMove(ctx, false)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	preview, err := h.service.PreviewRecordMove(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input.RecordMoveInput)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

// MoveRecord handles POST /open/v1/projects/{projectId}/records/{recordId}:move.
func (h *Handler) MoveRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := h.readRecordMove(ctx, true)
	if !ok {
		return nil
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	record, err := h.service.MoveRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input.RecordMoveInput, input.Revision, input.PreviewHash, key)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, workitembiz.WorkItemSnapshot{Record: record, Revision: record.WorkItemRevision})
}

func (h *Handler) readRecordMove(ctx kratoshttp.Context, apply bool) (recordMoveRequest, bool) {
	input, ok := readJSON[recordMoveRequest](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		fields := []string{"targetProjectId", "typeId", "fieldMapping", "optionMapping", "includeComments"}
		if apply {
			fields = append(fields, "previewHash", "revision")
		}
		if err := h.hooks.ValidateObjectProperties(raw, fields...); err != nil {
			return err
		}
		return h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
			switch key {
			case "fieldMapping":
				var items []json.RawMessage
				if err := json.Unmarshal(value, &items); err != nil {
					return err
				}
				for _, item := range items {
					if err := h.hooks.ValidateObjectProperties(item, "sourceFieldId", "targetFieldId"); err != nil {
						return err
					}
				}
				return nil
			case "optionMapping":
				var items []json.RawMessage
				if err := json.Unmarshal(value, &items); err != nil {
					return err
				}
				for _, item := range items {
					if err := h.hooks.ValidateObjectProperties(item, "sourceFieldId", "sourceOptionId", "targetOptionId"); err != nil {
						return err
					}
				}
				return nil
			default:
				return nil
			}
		})
	})
	if !ok {
		return input, false
	}
	if !h.hooks.ValidIdentifier(input.TargetProjectID) ||
		(input.TypeID != "" && !h.hooks.ValidIdentifier(input.TypeID)) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid target project or type identifier")
		return input, false
	}
	for _, mapping := range input.FieldMapping {
		if !h.hooks.ValidIdentifier(mapping.SourceFieldID) || !h.hooks.ValidIdentifier(mapping.TargetFieldID) {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_move_field_mapping", "invalid field mapping identifier")
			return input, false
		}
	}
	for _, mapping := range input.OptionMapping {
		if !h.hooks.ValidIdentifier(mapping.SourceFieldID) || !h.hooks.ValidIdentifier(mapping.SourceOptionID) || !h.hooks.ValidIdentifier(mapping.TargetOptionID) {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_move_option_mapping", "invalid option mapping identifier")
			return input, false
		}
	}
	if apply {
		if !input.Revision.Valid() {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
			return input, false
		}
		if input.PreviewHash == "" {
			_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_move_preview", "supply the record move preview hash")
			return input, false
		}
	}
	return input, true
}

// UpdateWorkItem handles PATCH /open/v1/projects/{projectId}/records/{recordId}.
func (h *Handler) UpdateWorkItem(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.UpdateWorkItemInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, h.hooks.ValidateUpdateRecordJSON)
	if !ok {
		return nil
	}
	if !input.Revision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the scoped work item revision")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision")
	}
	if !h.hooks.ValidIdentifiers(input.AssigneeIDs) || (input.Status != nil && !h.hooks.ValidIdentifier(*input.Status)) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid status or member identifier")
	}
	if input.BusinessLineID != nil && *input.BusinessLineID != "" && !h.hooks.ValidIdentifier(*input.BusinessLineID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid business line identifier")
	}
	if !h.hooks.ValidRoleAssignments(input.RoleAssignments) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_role_assignments", "use role identifiers and arrays of member identifiers")
	}
	for fieldID := range input.TransitionValues {
		if !h.hooks.ValidIdentifier(fieldID) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid transition field identifier")
		}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	result, err := h.service.UpdateWorkItem(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision})
}

// UpdateRecordFieldGroup handles POST /open/v1/projects/{projectId}/records/{recordId}:update-field-group.
func (h *Handler) UpdateRecordFieldGroup(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.UpdateRecordFieldGroupInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		return h.validateUpdateRecordFieldGroupJSON(raw)
	})
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	result, err := h.service.UpdateRecordFieldGroup(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: result, Revision: result.WorkItemRevision})
}

func (h *Handler) validateUpdateRecordFieldGroupJSON(raw []byte) error {
	var fieldID, action string
	var hasIndex, hasExpected, hasGroup bool
	err := h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "fieldId":
			if json.Unmarshal(value, &fieldID) != nil || !h.hooks.ValidIdentifier(fieldID) {
				return errors.New("fieldId must be a valid identifier")
			}
		case "action":
			if json.Unmarshal(value, &action) != nil {
				return errors.New("action must be a string")
			}
			switch action {
			case workitembiz.RecordFieldGroupAppend, workitembiz.RecordFieldGroupReplace, workitembiz.RecordFieldGroupRemove:
			default:
				return errors.New("action must be append, replace, or remove")
			}
		case "index":
			var idx int
			if json.Unmarshal(value, &idx) != nil || idx < 0 {
				return errors.New("index must be a non-negative integer")
			}
			hasIndex = true
		case "expected":
			if _, err := workitembiz.ParseCompoundGroupCells(value, true); err != nil {
				return err
			}
			hasExpected = true
		case "group":
			if _, err := workitembiz.ParseCompoundGroupCells(value, false); err != nil {
				return err
			}
			hasGroup = true
		default:
			return errors.New("unknown update field group property")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if fieldID == "" || action == "" {
		return errors.New("fieldId and action are required")
	}
	switch action {
	case workitembiz.RecordFieldGroupAppend:
		if hasIndex || hasExpected || !hasGroup {
			return errors.New("append requires group and forbids index and expected")
		}
	case workitembiz.RecordFieldGroupReplace:
		if !hasIndex || !hasExpected || !hasGroup {
			return errors.New("replace requires index, expected, and group")
		}
	case workitembiz.RecordFieldGroupRemove:
		if !hasIndex || !hasExpected || hasGroup {
			return errors.New("remove requires index and expected and forbids group")
		}
	}
	return nil
}

// ArchiveRecord handles POST /open/v1/projects/{projectId}/records/{recordId}:archive.
func (h *Handler) ArchiveRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.setRecordArchived(ctx, actor, true)
}

// RestoreArchivedRecord handles POST /open/v1/projects/{projectId}/records/{recordId}:restore.
func (h *Handler) RestoreArchivedRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.setRecordArchived(ctx, actor, false)
}

// TerminateRecord handles POST /open/v1/projects/{projectId}/records/{recordId}:terminate.
func (h *Handler) TerminateRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.TerminateRecordInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "reasonId", "note")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
	}
	if input.ReasonID != "" && !h.hooks.ValidIdentifier(input.ReasonID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_termination_reason", "supply a valid termination reason identifier")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	record, err := h.service.TerminateRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: record, Revision: record.WorkItemRevision})
}

// ResumeRecord handles POST /open/v1/projects/{projectId}/records/{recordId}:resume.
func (h *Handler) ResumeRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.ResumeRecordInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "note")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	record, err := h.service.ResumeRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: record, Revision: record.WorkItemRevision})
}

// FreezeRecord handles POST /open/v1/projects/{projectId}/records/{recordId}:freeze.
func (h *Handler) FreezeRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.FreezeRecordInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "note")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	record, err := h.service.FreezeRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: record, Revision: record.WorkItemRevision})
}

// UnfreezeRecord handles POST /open/v1/projects/{projectId}/records/{recordId}:unfreeze.
func (h *Handler) UnfreezeRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.UnfreezeRecordInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "note")
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	record, err := h.service.UnfreezeRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: record, Revision: record.WorkItemRevision})
}

func (h *Handler) setRecordArchived(ctx kratoshttp.Context, actor workitembiz.Actor, archived bool) error {
	revision, ok := h.readWorkItemLifecycleRevision(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	record, err := h.service.SetRecordArchived(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), revision, archived)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, workitembiz.WorkItemSnapshot{Record: record, Revision: record.WorkItemRevision})
}

func (h *Handler) readWorkItemLifecycleRevision(ctx kratoshttp.Context) (workitembiz.WorkItemRevision, bool) {
	input, ok := readJSON[struct {
		Revision workitembiz.WorkItemRevision `json:"revision"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision")
	})
	if !ok {
		return "", false
	}
	if !input.Revision.Valid() {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
		return "", false
	}
	return input.Revision, true
}

// DeleteRecord handles DELETE /open/v1/projects/{projectId}/records/{recordId}.
func (h *Handler) DeleteRecord(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	query, err := routeauth.Query(ctx)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current work item revision")
	}
	revision := workitembiz.WorkItemRevision(query.Get("revision"))
	if !revision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work item revision")
	}
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a work item takes no request body")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	if err := h.service.DeleteRecord(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

// RecordRecycleBin handles GET /open/v1/projects/{projectId}/record-recycle-bin.
func (h *Handler) RecordRecycleBin(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	page, err := h.service.RecordRecycleBin(ctx, actor, ctx.Vars().Get("projectId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []workitembiz.RecordRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

// RestoreRecordFromRecycleBin handles POST /open/v1/projects/{projectId}/record-recycle-bin/{recordId}:restore.
func (h *Handler) RestoreRecordFromRecycleBin(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	revision, ok := h.readWorkItemLifecycleRevision(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	entry, err := h.service.RestoreRecordFromRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}
