package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type ProjectPermissionPreviewInput struct {
	MemberID string `json:"memberId"`
	TypeID   string `json:"typeId"`
	RecordID string `json:"recordId,omitempty"`
}

type ProjectPermissionPreview struct {
	ConfigRevision int64                           `json:"configRevision"`
	MemberID       string                          `json:"memberId"`
	ProjectRole    string                          `json:"projectRole,omitempty"`
	TypeID         string                          `json:"typeId"`
	RecordID       string                          `json:"recordId,omitempty"`
	Modules        []ProjectPermissionModule       `json:"modules"`
	Create         ProjectPermissionDecision       `json:"create"`
	Record         *ProjectRecordPermissionPreview `json:"record,omitempty"`
}

type ProjectPermissionModule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Visible bool   `json:"visible"`
	Reason  string `json:"reason,omitempty"`
}

type ProjectPermissionDecision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

type ProjectRecordPermissionPreview struct {
	Read         ProjectPermissionDecision `json:"read"`
	Update       ProjectPermissionDecision `json:"update"`
	BatchUpdate  ProjectPermissionDecision `json:"batchUpdate"`
	Export       ProjectPermissionDecision `json:"export"`
	TeamWorkTime ProjectPermissionDecision `json:"teamWorkTime"`
	TeamWorkload ProjectPermissionDecision `json:"teamWorkload"`
	Transition   ProjectPermissionDecision `json:"transition"`
	Archive      ProjectPermissionDecision `json:"archive"`
	Restore      ProjectPermissionDecision `json:"restore"`
	Delete       ProjectPermissionDecision `json:"delete"`
	Fields       []ProjectPermissionField  `json:"fields"`
}

type ProjectPermissionField struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Readable    bool   `json:"readable"`
	Writable    bool   `json:"writable"`
	ReadReason  string `json:"readReason,omitempty"`
	WriteReason string `json:"writeReason,omitempty"`
}

// PreviewProjectPermissions evaluates a member's current policies in a read-only transaction.
// Individual transition and data validation still run when a work item command is submitted.
func (s *Store) PreviewProjectPermissions(ctx context.Context, admin Principal, projectID string, input ProjectPermissionPreviewInput) (ProjectPermissionPreview, error) {
	if !configIdentifier.MatchString(input.MemberID) || !configIdentifier.MatchString(input.TypeID) ||
		(input.RecordID != "" && !configIdentifier.MatchString(input.RecordID)) {
		return ProjectPermissionPreview{}, invalid("invalid_permission_preview", "请提供有效的成员、工作项类型和工作项标识")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectPermissionPreview{}, err
	}
	defer tx.Rollback()
	authorization, err := recordAuthorizationContext(tx, admin, projectID, "permission_preview.explain")
	if err != nil {
		return ProjectPermissionPreview{}, err
	}
	revision, err := requireConfigAdmin(ctx, authorization.Transaction(), admin, authorization.ProjectID(), false)
	if err != nil {
		return ProjectPermissionPreview{}, err
	}
	subject := Principal{TenantID: admin.TenantID, MemberID: input.MemberID}
	role, denied, err := permissionPreviewMember(ctx, tx, subject, projectID)
	if err != nil {
		return ProjectPermissionPreview{}, err
	}
	kinds, err := loadProjectTypes(ctx, tx, subject.TenantID, projectID)
	if err != nil {
		return ProjectPermissionPreview{}, err
	}
	index := slices.IndexFunc(kinds, func(kind Type) bool { return kind.ID == input.TypeID })
	if index < 0 {
		return ProjectPermissionPreview{}, invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	kind := kinds[index]
	var record Record
	if input.RecordID != "" {
		record, err = findRecordIncludingArchived(ctx, tx, subject.TenantID, projectID, input.RecordID)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
		if record.TypeID != kind.ID {
			return ProjectPermissionPreview{}, invalid("permission_preview_type_mismatch", "请选择该类型下的工作项")
		}
	}
	var access recordAccess
	if denied == "" {
		access, err = loadRecordAccess(ctx, tx, subject, projectID)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
	}
	modules, err := previewPermissionModules(ctx, tx, subject, projectID, kind, access, denied)
	if err != nil {
		return ProjectPermissionPreview{}, err
	}
	result := ProjectPermissionPreview{ConfigRevision: revision, MemberID: input.MemberID, ProjectRole: role,
		TypeID: kind.ID, RecordID: input.RecordID, Modules: modules}
	switch {
	case denied != "":
		result.Create.Reason = denied
	case role == "viewer":
		result.Create.Reason = "project_read_only"
	default:
		_, _, err := access.loadCreatableRecordType(ctx, kind.ID, false)
		result.Create, err = permissionPreviewDecision(err)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
	}
	if input.RecordID != "" {
		result.Record, err = previewRecordPermissions(ctx, access, kind, record, role, denied)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
	}
	return result, tx.Commit()
}

func permissionPreviewMember(ctx context.Context, tx *sql.Tx, subject Principal, projectID string) (role, denied string, err error) {
	var disabled bool
	err = tx.QueryRowContext(ctx, `SELECT NOT (`+tenantMemberActiveSQL+`), COALESCE(pm.role, '')
		FROM tenant_members tm LEFT JOIN project_members pm ON
		(pm.tenant_id, pm.project_id, pm.member_id) = (tm.tenant_id, $3, tm.id)
		WHERE (tm.tenant_id, tm.id) = ($1, $2)`, subject.TenantID, subject.MemberID, projectID).Scan(&disabled, &role)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", missing("tenant_member_not_found", "组织成员不存在或无法访问")
	case err != nil:
		return "", "", err
	case disabled:
		return "", "member_disabled", nil
	case role == "":
		return "", "project_membership_required", nil
	default:
		return role, "", nil
	}
}

func previewPermissionModules(ctx context.Context, tx *sql.Tx, subject Principal, projectID string, kind Type, access recordAccess, denied string) ([]ProjectPermissionModule, error) {
	modules, err := loadProjectModules(ctx, tx, subject.TenantID, projectID)
	if err != nil {
		return nil, err
	}
	modules = keepModulesForTypes(modules, []Type{kind})
	var visible []Module
	if denied == "" && len(modules) != 0 {
		allowed, err := access.canReadTypeGroups(ctx, kind.ReadGroupIDs, false)
		if err != nil {
			return nil, err
		}
		if !allowed {
			denied = "record_type_access_forbidden"
		} else {
			visible = modules
			if !access.admin {
				visible, err = filterModuleVisibility(ctx, tx, subject, permissionGroupScope{projectID: projectID}, visible)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	byID := indexBy(visible, func(module Module) string { return module.ID })
	result := make([]ProjectPermissionModule, 0, len(modules))
	for _, module := range modules {
		item := ProjectPermissionModule{ID: module.ID, Name: module.Name}
		switch {
		case denied != "":
			item.Reason = denied
		case module.Hidden:
			item.Reason = "module_hidden"
		case byID[module.ID].ID == "":
			item.Reason = "module_group_required"
		case kind.Disabled:
			item.Reason = workItemTypeDisabledCode
		default:
			item.Visible = true
		}
		result = append(result, item)
	}
	return result, nil
}

func previewRecordPermissions(ctx context.Context, access recordAccess, kind Type, record Record, role, denied string) (*ProjectRecordPermissionPreview, error) {
	read := ProjectPermissionDecision{Reason: denied}
	var err error
	if denied == "" {
		read, err = permissionPreviewDecision(access.requireVisible(ctx, record.ID))
		if err != nil {
			return nil, err
		}
		if read.Reason == "record_not_found" {
			allowed, err := access.canReadTypeGroups(ctx, kind.ReadGroupIDs, false)
			if err != nil {
				return nil, err
			}
			switch {
			case !allowed:
				read.Reason = "record_type_access_forbidden"
			default:
				read.Reason, err = access.describeRecordAudienceDenial(ctx, record.ID, kind.Visibility == participantsRecordVisibility)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	result := &ProjectRecordPermissionPreview{Read: read, Update: read, BatchUpdate: read, Export: read,
		TeamWorkTime: read, TeamWorkload: read, Transition: read, Archive: read, Restore: read, Delete: read,
		Fields: make([]ProjectPermissionField, len(kind.Fields))}
	if read.Allowed {
		if err := previewRecordActionPermissions(ctx, access, record, role, result); err != nil {
			return nil, err
		}
		result.TeamWorkTime, err = permissionPreviewDecision(access.requireTeamWorkTime(ctx, record))
		if err != nil {
			return nil, err
		}
		result.TeamWorkload.Allowed, err = access.allowsTeamWorkload(ctx, record)
		if err != nil {
			return nil, err
		}
		if !result.TeamWorkload.Allowed {
			result.TeamWorkload.Reason = "team_workload_forbidden"
		}
	}
	var canReadFormula func(string) bool
	if read.Allowed && slices.ContainsFunc(kind.Fields, func(field Field) bool { return field.Kind == formulaFieldKind }) {
		readable, err := access.readableFieldIDs(ctx, record)
		if err != nil {
			return nil, err
		}
		canReadFormula = formulaReadability(indexBy(kind.Fields, func(field Field) string { return field.ID }),
			func(id string) bool { return fieldReadableByID(readable, id) })
	}
	for i, field := range kind.Fields {
		grants := fieldDefinitionAccess(field)
		item := ProjectPermissionField{ID: field.ID, Name: field.Name}
		if !read.Allowed {
			item.ReadReason = read.Reason
		} else if field.Kind == formulaFieldKind {
			item.Readable = canReadFormula(field.ID)
			if !item.Readable {
				item.ReadReason = "field_read_forbidden"
			}
		} else {
			item.Readable, err = access.allowsField(ctx, record, grants.read, false)
			if err != nil {
				return nil, err
			}
			if !item.Readable {
				item.ReadReason = "field_read_forbidden"
			}
		}
		switch {
		case !item.Readable:
			item.WriteReason = item.ReadReason
		case field.Kind == formulaFieldKind:
			item.WriteReason = "field_write_forbidden"
		case !result.Update.Allowed:
			item.WriteReason = result.Update.Reason
		default:
			item.Writable, err = access.allowsField(ctx, record, grants.write, false)
			if err != nil {
				return nil, err
			}
			if !item.Writable {
				item.WriteReason = "field_write_forbidden"
			}
		}
		result.Fields[i] = item
	}
	return result, nil
}

func previewRecordActionPermissions(ctx context.Context, access recordAccess, record Record, role string, result *ProjectRecordPermissionPreview) error {
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	for _, check := range []struct {
		decision *ProjectPermissionDecision
		rule     *WorkItemActionRule
		restore  bool
	}{
		{&result.Update, action.policy.Update, false},
		{&result.Transition, action.policy.Transition, false},
		{&result.Archive, action.policy.Archive, false},
		{&result.Restore, action.policy.Restore, true},
	} {
		var decision ProjectPermissionDecision
		switch {
		case role == "viewer":
			decision.Reason = "project_read_only"
		case record.ArchivedAt != nil && !check.restore:
			decision.Reason = "record_archived"
		case record.ArchivedAt == nil && check.restore:
			decision.Reason = "record_not_archived"
		default:
			var err error
			decision, err = permissionPreviewDecision(action.require(ctx, access, record, check.rule, false))
			if err != nil {
				return err
			}
		}
		if decision.Allowed && (check.decision == &result.Archive || check.decision == &result.Restore) {
			lifecycleAction := "archive"
			if check.restore {
				lifecycleAction = "restore"
			}
			decision, err = permissionPreviewDecision(access.requireRecordLifecycleTopology(ctx, record, lifecycleAction))
			if err != nil {
				return err
			}
		}
		*check.decision = decision
	}
	result.BatchUpdate = result.Update
	if result.Update.Allowed {
		result.BatchUpdate, err = permissionPreviewDecision(action.require(ctx, access, record, action.policy.BatchUpdate, false))
		if err != nil {
			return err
		}
	}
	if err := access.requireRecordRecycleRole(); err != nil {
		result.Delete, err = permissionPreviewDecision(err)
		if err != nil {
			return err
		}
	} else {
		result.Delete, err = permissionPreviewDecision(access.requireRecordRecycleAction(ctx, record, recordDeleteAction, false))
		if err != nil {
			return err
		}
	}
	if result.Delete.Allowed {
		result.Delete, err = permissionPreviewDecision(access.requireCompleteRecordLifecycleTopology(ctx))
		if err != nil {
			return err
		}
	}
	if record.ArchivedAt != nil {
		result.Export = ProjectPermissionDecision{Reason: "record_archived"}
		return nil
	}
	allowed, err := action.allowsExport(ctx, access, record)
	if err != nil {
		return err
	}
	result.Export = ProjectPermissionDecision{Allowed: allowed}
	if !allowed {
		result.Export.Reason = "record_action_forbidden"
	}
	return nil
}

func permissionPreviewDecision(err error) (ProjectPermissionDecision, error) {
	if err == nil {
		return ProjectPermissionDecision{Allowed: true}, nil
	}
	var domain *Error
	if errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404 || domain.Code == workItemTypeDisabledCode) {
		return ProjectPermissionDecision{Reason: domain.Code}, nil
	}
	return ProjectPermissionDecision{}, err
}
