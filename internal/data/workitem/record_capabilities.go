package workitem

import (
	"context"
	"database/sql"
	"maps"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const maxRecordCapabilityItems = 100

// RecordCapabilities tells which actions the caller may take on each work item
// and which of its fields the caller may change, so that a table can lock cells
// before an edit. Commands check the same rules again, and the values as well.
func (s *Service) RecordCapabilities(ctx context.Context, actor workitembiz.Actor, projectID string, recordIDs []string) (workitembiz.RecordCapabilities, error) {
	if actor.IsApplication() {
		return workitembiz.RecordCapabilities{}, applicationOperationForbidden()
	}
	if len(recordIDs) == 0 || len(recordIDs) > maxRecordCapabilityItems {
		return workitembiz.RecordCapabilities{}, invalid("invalid_record_capabilities", "请选择 1 至 100 条工作项")
	}
	result := workitembiz.RecordCapabilities{Items: make([]workitembiz.RecordCapabilityItem, 0, len(recordIDs))}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, canEdit, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access, err = access.loadRecordFacts(ctx, recordIDs, authzsql.NotDeleted, factRequest{capabilities: true})
		if err != nil {
			return err
		}
		check := recordCapabilityCheck{access: access, configRevision: revision, canEdit: canEdit}
		result.ConfigRevision = revision
		for _, id := range recordIDs {
			item, err := check.item(ctx, id)
			if err != nil {
				return err
			}
			result.Items = append(result.Items, item)
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordCapabilities{}, err
	}
	return result, nil
}

type recordCapabilityCheck struct {
	access         recordAccess
	configRevision int64
	canEdit        bool
}

func (check recordCapabilityCheck) item(ctx context.Context, id string) (workitembiz.RecordCapabilityItem, error) {
	item := workitembiz.RecordCapabilityItem{ID: id, Actions: []string{}, WritableFieldIDs: []string{}}
	var err error
	item.Code, item.Message, err = rejectionReason(check.load(ctx, &item))
	return item, err
}

func (check recordCapabilityCheck) load(ctx context.Context, item *workitembiz.RecordCapabilityItem) error {
	access := check.access
	if err := access.requireVisible(ctx, item.ID); err != nil {
		return err
	}
	record, err := access.fullRecord(ctx, item.ID)
	if err != nil {
		return err
	}
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	item.Actions, err = action.lifecycleActions(ctx, access, record)
	if err != nil {
		return err
	}
	// An archived item can only be restored or deleted.
	if record.ArchivedAt != nil {
		return nil
	}
	mutable := record.Termination == nil && record.Freeze == nil
	canEdit := check.canEdit && mutable
	allowed := make(map[string]bool)
	for _, candidate := range []struct {
		name       string
		rule       *configmodel.WorkItemActionRule
		applicable bool
		readers    bool
	}{
		{workitemmodel.RecordCapabilityUpdate, action.policy.Update, canEdit, false},
		{workitemmodel.RecordCapabilityBatchUpdate, action.policy.BatchUpdate, canEdit, false},
		{workitemmodel.RecordCapabilityTransition, action.policy.Transition, canEdit && !record.HasNodeFlow, false},
		{workitemmodel.RecordCapabilityExport, action.policy.Export, true, true},
	} {
		if !candidate.applicable {
			continue
		}
		permitted, err := action.allowsAction(ctx, access, record, candidate.rule, false, candidate.readers)
		if err != nil {
			return err
		}
		// A batch update also needs the permission to update each item.
		if permitted && (candidate.name != workitemmodel.RecordCapabilityBatchUpdate || allowed[workitemmodel.RecordCapabilityUpdate]) {
			allowed[candidate.name] = true
			item.Actions = append(item.Actions, candidate.name)
		}
	}
	if !allowed[workitemmodel.RecordCapabilityUpdate] {
		return nil
	}
	canChange, err := access.canChangeRecordType(ctx, check.configRevision, record, true)
	if err != nil {
		return err
	}
	if canChange {
		item.Actions = append(item.Actions, workitemmodel.RecordCapabilityChangeType)
	}
	item.WritableFieldIDs, err = check.writableFieldIDs(ctx, record)
	return err
}

func (check recordCapabilityCheck) writableFieldIDs(ctx context.Context, record workitembiz.Record) ([]string, error) {
	access := check.access
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, check.configRevision)
	if err != nil {
		return nil, err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return nil, err
	}
	fields := maps.Clone(access.facts.typeFields(definition, kind))
	// Skip business-line lookups when no detail form can lock a cell.
	if hasDetailFieldConditions(definition, kind.ID) {
		formID, err := access.facts.detailFormID(ctx, access.tx, access.actor.TenantID(), access.projectID, kind, access.memberID(), record)
		if err != nil {
			return nil, err
		}
		if form := definitionRecordForm(definition, formID); form != nil {
			for _, field := range form.Fields {
				if !workitemmodel.RecordFormFieldWritable(field, record.Values) {
					delete(fields, field.FieldID)
				}
			}
		}
	}
	result := make([]string, 0, len(fields))
	for _, binding := range kind.FieldBindings {
		if field, exists := fields[binding.FieldID]; exists && field.Kind != formulaFieldKind {
			result = append(result, field.ID)
		}
	}
	if access.admin {
		return result, nil
	}
	policies, err := access.fieldPoliciesFor(ctx, record.TypeID, result)
	if err != nil {
		return nil, err
	}
	writable := result[:0]
	for _, id := range result {
		policy, exists := policies[id]
		if !exists {
			continue
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, record, policy, false)
		if err != nil {
			return nil, err
		}
		if allowed {
			writable = append(writable, id)
		}
	}
	return writable, nil
}

func hasDetailFieldConditions(definition configmodel.ProjectDefinition, typeID string) bool {
	for _, form := range definition.Forms {
		if form.TypeID == typeID && form.Context == "detail" && workitemmodel.HasRecordFormEditRules(&form) {
			return true
		}
	}
	return false
}
