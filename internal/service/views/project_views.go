package views

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

type savedViewJSONOperation uint8

const (
	savedViewCreate savedViewJSONOperation = iota
	savedViewUpdate
	savedViewTemplate
)

func (h *WriteHandler) CreateView(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	var input viewsmodel.ViewInput
	if !h.hooks.ReadJSON(ctx, h.hooks.RecordValueJSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateSavedViewJSON(raw, savedViewCreate)
	}) {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	projectID := ctx.Vars().Get("projectId")
	result, err := h.service.CreateView(ctx, actor, projectID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/projects/"+url.PathEscape(projectID)+"/views/"+url.PathEscape(result.ID))
	return ctx.JSON(http.StatusCreated, result.Settings())
}

func (h *WriteHandler) UpdateView(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	var input viewsmodel.ProjectViewEditInput
	if !h.hooks.ReadJSON(ctx, h.hooks.RecordValueJSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateSavedViewJSON(raw, savedViewUpdate)
	}) {
		return nil
	}
	if !viewsmodel.ValidProjectViewSettingsRevision(input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view settings revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.UpdateView(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result.Settings())
}

func (h *WriteHandler) UpdateFixedViewMembership(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	var input viewsmodel.FixedViewMembershipInput
	if !h.hooks.ReadJSON(ctx, h.hooks.RecordValueJSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "addRecordIds", "removeRecordIds")
	}) {
		return nil
	}
	if !viewsmodel.ValidProjectViewMembershipRevision(input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current fixed membership revision")
	}
	if len(input.AddRecordIDs)+len(input.RemoveRecordIDs) == 0 || !h.hooks.validFixedViewRecordIDs(input.AddRecordIDs, input.RemoveRecordIDs) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_fixed_view_membership", "supply 1 to 500 distinct work item identifiers across addRecordIds and removeRecordIds")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.UpdateFixedViewMembership(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result.Settings())
}

func (h *WriteHandler) DeleteView(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	values := ctx.Query()["revision"]
	if len(values) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current view revision")
	}
	revision := viewsmodel.ProjectViewLifecycleRevision(values[0])
	if !viewsmodel.ValidProjectViewLifecycleRevision(revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "invalid view lifecycle revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	if err := h.service.DeleteView(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *WriteHandler) ProjectViewAccess(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	access, err := h.service.ProjectViewAccess(ctx, actor, vars.Get("projectId"), vars.Get("viewId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (h *WriteHandler) UpdateProjectViewAccess(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	var input viewsmodel.ViewAccessInput
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateViewAccessJSON(raw, "project", true)
	}) {
		return nil
	}
	if input.Revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	access, err := h.service.UpdateProjectViewAccess(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (h *WriteHandler) ViewRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	page, err := h.service.ViewRecycleBin(ctx, actor, ctx.Vars().Get("projectId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []viewsmodel.ViewRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *WriteHandler) RestoreViewFromRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	var input struct {
		Revision *viewsmodel.ProjectViewLifecycleRevision `json:"revision"`
	}
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision")
	}) {
		return nil
	}
	if input.Revision == nil {
		h.hooks.WriteJSONError(ctx, errors.New("revision is required"))
		return nil
	}
	if !viewsmodel.ValidProjectViewLifecycleRevision(*input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current deleted view revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	entry, err := h.service.RestoreViewFromRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), *input.Revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

// ValidateTemplateSavedViewJSON validates a shared view object inside a
// project template draft payload.
func (hooks Hooks) ValidateTemplateSavedViewJSON(raw []byte) error {
	return hooks.validateSavedViewJSON(raw, savedViewTemplate)
}

func (hooks Hooks) validateSavedViewJSON(raw []byte, operation savedViewJSONOperation) error {
	if err := hooks.ValidateObject(raw); err != nil {
		return err
	}
	var typeID json.RawMessage
	var visibility json.RawMessage
	noncanonicalVisibility := false
	var scope, mode string
	hasBoard := false
	hasRecordIDs := false
	hasAccess := false
	requiresType := false
	err := hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch {
		case strings.EqualFold(name, "revision"):
			if name != "revision" || operation != savedViewUpdate {
				return errors.New("revision can only be specified when updating project view settings")
			}
			var revision viewsmodel.ProjectViewSettingsRevision
			if json.Unmarshal(value, &revision) != nil || !viewsmodel.ValidProjectViewSettingsRevision(revision) {
				return errors.New("invalid project view settings revision")
			}
		case strings.EqualFold(name, "replaceCriteria"):
			if name != "replaceCriteria" || operation != savedViewUpdate || (string(value) != "true" && string(value) != "false") {
				return errors.New("replaceCriteria can only be specified as a boolean when updating view settings")
			}
		case strings.EqualFold(name, "typeId"):
			typeID = value
		case strings.EqualFold(name, "visibility"):
			if name == "visibility" {
				visibility = value
			} else {
				noncanonicalVisibility = true
			}
		case strings.EqualFold(name, "access"):
			if name != "access" || operation != savedViewCreate {
				return errors.New("access can only be specified when creating a shared project view")
			}
			hasAccess = true
			return hooks.validateViewAccessJSON(value, "project", false)
		case strings.EqualFold(name, "scope"):
			if name != "scope" || json.Unmarshal(value, &scope) != nil ||
				(scope != "condition" && scope != "fixed") || (scope == "fixed" && operation == savedViewTemplate) {
				return errors.New("invalid saved view scope")
			}
		case strings.EqualFold(name, "tree"):
			if name != "tree" {
				return errors.New("use the tree saved view property")
			}
			requiresType = true
			return hooks.ValidateTreeSettings(value)
		case strings.EqualFold(name, "schedule"):
			if name != "schedule" {
				return errors.New("use the schedule saved view property")
			}
			return hooks.ValidateScheduleSettings(value, operation == savedViewTemplate)
		case strings.EqualFold(name, "recordIds"):
			if name != "recordIds" || operation != savedViewCreate {
				return errors.New("recordIds can only seed a new fixed view")
			}
			var ids []string
			if json.Unmarshal(value, &ids) != nil || !hooks.validFixedViewRecordIDs(ids, nil) {
				return errors.New("recordIds must contain up to 500 distinct work item identifiers")
			}
			hasRecordIDs = true
		case strings.EqualFold(name, "businessLineFilter"):
			if name != "businessLineFilter" {
				return errors.New("invalid business line filter property")
			}
			return hooks.ValidateBusinessLine(value)
		case strings.EqualFold(name, "filter"):
			if name != "filter" {
				return errors.New("invalid saved view filter property")
			}
			requiresType = true
			return hooks.ValidateRecordFilter(value)
		case strings.EqualFold(name, "quickFilters"):
			if name != "quickFilters" {
				return errors.New("invalid saved view quickFilters property")
			}
			return hooks.validateSavedViewQuickFiltersJSON(value)
		case strings.EqualFold(name, "groupBy"):
			if name != "groupBy" {
				return errors.New("invalid saved view groupBy property")
			}
			return ValidateViewGroupByJSON(hooks.ValidateObjectProperties, hooks.ValidIdentifier, value)
		case strings.EqualFold(name, "mode"):
			if name != "mode" || json.Unmarshal(value, &mode) != nil {
				return errors.New("invalid saved view mode")
			}
		case strings.EqualFold(name, "board"):
			hasBoard = true
			if name != "board" || operation == savedViewTemplate {
				return errors.New("看板设置仅用于项目视图")
			}
			return hooks.validateSavedViewBoardJSON(value)
		case strings.EqualFold(name, "formulaSort"):
			if name != "formulaSort" {
				return errors.New("invalid saved view formulaSort property")
			}
			requiresType = true
			return hooks.ValidateFormulaSort(value)
		case strings.EqualFold(name, "fieldSorts"):
			if name != "fieldSorts" {
				return errors.New("invalid saved view fieldSorts property")
			}
			return hooks.ValidateFieldSorts(value)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if operation == savedViewUpdate && mode == "board" && !hasBoard {
		return errors.New("board settings are required when editing a board view")
	}
	if hasRecordIDs && scope != "fixed" {
		return errors.New("recordIds requires a fixed view scope")
	}
	if hasAccess {
		var visibilityValue string
		if noncanonicalVisibility || json.Unmarshal(visibility, &visibilityValue) != nil || visibilityValue != "shared" {
			return errors.New("access requires shared visibility")
		}
	}
	if requiresType || scope == "fixed" {
		var selectedType string
		if json.Unmarshal(typeID, &selectedType) != nil || !hooks.ValidIdentifier(selectedType) {
			return errors.New("a saved filter, formulaSort, or fixed scope requires a valid typeId")
		}
	}
	return nil
}

// ValidateViewGroupByJSON checks a field or a built-in property that groups or colors items.
func ValidateViewGroupByJSON(validateProperties func([]byte, ...string) error, validIdentifier func(string) bool, raw json.RawMessage) error {
	if err := validateProperties(raw, "property", "fieldId"); err != nil {
		return err
	}
	var by viewsmodel.ViewGroupBy
	if json.Unmarshal(raw, &by) != nil || !by.Valid() || by.FieldID != "" && !validIdentifier(by.FieldID) {
		return errors.New("请选择状态、类型、负责人或一个字段")
	}
	return nil
}

func (hooks Hooks) validateSavedViewBoardJSON(raw json.RawMessage) error {
	return hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "swimlaneBy":
			if err := hooks.ValidateObjectProperties(value, "property", "fieldId"); err != nil {
				return err
			}
			var by map[string]string
			if json.Unmarshal(value, &by) != nil || len(by) != 1 || by["property"] != "assignee" && !hooks.ValidIdentifier(by["fieldId"]) {
				return errors.New("请选择负责人或一个字段作为泳道")
			}
		case "columnLimits":
			var items []json.RawMessage
			if json.Unmarshal(value, &items) != nil || items == nil || len(items) > viewsmodel.MaxBoardColumnLimits {
				return errors.New("请提交最多 1000 个状态的在制品上限")
			}
			for _, item := range items {
				if err := hooks.ValidateObjectProperties(item, "statusId", "limit"); err != nil {
					return err
				}
				var column viewsmodel.BoardColumnLimit
				if json.Unmarshal(item, &column) != nil || !hooks.ValidIdentifier(column.StatusID) || column.Limit < 1 {
					return errors.New("请提供状态标识和正整数上限")
				}
			}
		default:
			return errors.New("未知看板设置")
		}
		return nil
	})
}

func (hooks Hooks) validateSavedViewQuickFiltersJSON(raw json.RawMessage) error {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > viewsmodel.MaxViewQuickFilters {
		return errors.New("quickFilters must be an array of up to 10 quick filters")
	}
	seenIDs := make(map[string]struct{}, len(items))
	seenNames := make(map[string]struct{}, len(items))
	for _, item := range items {
		var hasID, hasName, hasFilter bool
		err := hooks.ValidateObjectMembers(item, false, func(name string, value json.RawMessage) error {
			switch name {
			case "id":
				var id string
				if json.Unmarshal(value, &id) != nil || !hooks.ValidIdentifier(id) {
					return errors.New("quickFilter id must be a valid identifier")
				}
				if _, dup := seenIDs[id]; dup {
					return errors.New("duplicate quickFilter id")
				}
				seenIDs[id] = struct{}{}
				hasID = true
			case "name":
				var label string
				if !utf8.Valid(value) || json.Unmarshal(value, &label) != nil {
					return errors.New("quickFilter name must be a string")
				}
				label = strings.TrimSpace(label)
				runes := utf8.RuneCountInString(label)
				if runes < 1 || runes > viewsmodel.MaxViewQuickFilterNameRunes || strings.ContainsRune(label, 0) {
					return errors.New("quickFilter name must be 1 to 60 characters")
				}
				if _, dup := seenNames[label]; dup {
					return errors.New("duplicate quickFilter name")
				}
				seenNames[label] = struct{}{}
				hasName = true
			case "filter":
				if err := hooks.ValidateRecordFilter(value); err != nil {
					return err
				}
				hasFilter = true
			default:
				return errors.New("unknown quickFilter property")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !hasID || !hasName || !hasFilter {
			return errors.New("quickFilter requires id, name, and filter")
		}
	}
	return nil
}

func (hooks Hooks) validFixedViewRecordIDs(first, second []string) bool {
	count := len(first) + len(second)
	if count > 500 {
		return false
	}
	seen := make(map[string]struct{}, count)
	for _, ids := range [][]string{first, second} {
		for _, id := range ids {
			if _, exists := seen[id]; exists || !hooks.ValidIdentifier(id) {
				return false
			}
			seen[id] = struct{}{}
		}
	}
	return true
}

func (hooks Hooks) validateViewAccessJSON(raw []byte, defaultMode string, update bool) error {
	properties := []string{"mode", "grants", "groupGrants"}
	if update {
		properties = append(properties, "revision")
	}
	if err := hooks.ValidateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var settings struct {
		Mode        string            `json:"mode"`
		Grants      []json.RawMessage `json:"grants"`
		GroupGrants []json.RawMessage `json:"groupGrants"`
	}
	if json.Unmarshal(raw, &settings) != nil || settings.Grants == nil || len(settings.Grants)+len(settings.GroupGrants) > 200 ||
		(settings.Mode != defaultMode && settings.Mode != "restricted") {
		return errors.New("supply a view access mode and up to 200 member and permission group grants combined")
	}
	if err := hooks.validateViewAccessGrants(settings.Grants, "memberId"); err != nil {
		return err
	}
	if update && settings.GroupGrants == nil {
		return errors.New("supply the complete list of permission group grants")
	}
	return hooks.validateViewAccessGrants(settings.GroupGrants, "groupId")
}

func (hooks Hooks) validateViewAccessGrants(grants []json.RawMessage, idProperty string) error {
	seen := make(map[string]struct{}, len(grants))
	for _, rawGrant := range grants {
		if err := hooks.ValidateObjectProperties(rawGrant, idProperty, "role"); err != nil {
			return err
		}
		var grant map[string]string
		if err := json.Unmarshal(rawGrant, &grant); err != nil {
			return err
		}
		id, role := grant[idProperty], grant["role"]
		if !hooks.ValidIdentifier(id) || (role != "viewer" && role != "collaborator") {
			return errors.New("supply a valid view access grant identifier and role")
		}
		if _, ok := seen[id]; ok {
			return errors.New("duplicate view access grant identifier")
		}
		seen[id] = struct{}{}
	}
	return nil
}
