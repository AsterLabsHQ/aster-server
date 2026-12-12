package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/platform/errs"
)

type dateRuleBindingsWriter struct {
	events planningcontract.ProjectEventWriter
	nodes  workitemcontract.RecordNodeReader
}

// NewDateRuleBindingsWriter returns a transaction-bound
// planningkit.DateRuleBindingsWriter for peer endpoint verification and
// binding writes inside the caller's *sql.Tx.
func NewDateRuleBindingsWriter(events planningcontract.ProjectEventWriter, nodes workitemcontract.RecordNodeReader) planningcontract.DateRuleBindingsWriter {
	return dateRuleBindingsWriter{events: events, nodes: nodes}
}

// DateRuleBindingsWriter returns a transaction-bound writer backed by s's
// configured project event emitter.
func (s *Service) DateRuleBindingsWriter() planningcontract.DateRuleBindingsWriter {
	return NewDateRuleBindingsWriter(s.projectEvents, s.workItemWriter().RecordNodeReads)
}

// LockPeerProjects locks the tenant directory and all referenced projects in
// deterministic ID order inside tx, verifying active membership, edit access,
// and published configuration.
func (w dateRuleBindingsWriter) LockPeerProjects(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, bindings []planningcontract.CrossProjectDateRuleBinding) error {
	return lockPeerProjectsTx(ctx, tx, actor, projectID, bindings)
}

// PersistBindings upserts project_cross_project_date_rule_bindings and emits
// the project.cross_project_date_rule_bindings_updated event inside tx.
func (w dateRuleBindingsWriter) PersistBindings(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, revision int64, bindings []planningcontract.CrossProjectDateRuleBinding) error {
	return persistDateRuleBindingsTx(ctx, tx, w.events, actor, projectID, revision, bindings)
}

// VerifyEndpoint checks peer project authorization, endpoint existence, and
// update policy inside tx without performing any SQL writes.
func (w dateRuleBindingsWriter) VerifyEndpoint(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, endpoint planningcontract.CrossProjectPlanEndpoint, write bool) (planningcontract.DateRuleBindingVersion, error) {
	return verifyCrossProjectDateRuleBindingEndpointTx(ctx, tx, w.nodes, actor, endpoint, write)
}

// VerifyEndpoint implements planningkit.DateRuleBindingsWriter on Service.
func (s *Service) VerifyEndpoint(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, endpoint planningcontract.CrossProjectPlanEndpoint, write bool) (planningcontract.DateRuleBindingVersion, error) {
	return verifyCrossProjectDateRuleBindingEndpointTx(ctx, tx, s.workItemWriter().RecordNodeReads, actor, endpoint, write)
}

func verifyCrossProjectDateRuleBindingEndpointTx(ctx context.Context, tx *sql.Tx, nodes workitemcontract.RecordNodeReader, actor planningcontract.Actor, ref planningcontract.CrossProjectPlanEndpoint, write bool) (planningcontract.DateRuleBindingVersion, error) {
	var result planningcontract.DateRuleBindingVersion
	endpoint, valid := planningcontract.ParseActivityEndpoint(ref.ActivityID)
	if !valid {
		return result, planningcontract.ProjectCrossProjectDateRuleBindingUnavailable()
	}
	form, err := authorizeRecordFormAccess(ctx, tx, actor, ref.ProjectID, applicationScopeWorkItemsWrite, true)
	if err != nil {
		return result, err
	}
	if form.revision == 0 {
		return result, planningcontract.ProjectCrossProjectDateRuleBindingUnavailable()
	}
	access := newPlanAccess(tx, actor, ref.ProjectID, workitemcontract.Writer{RecordNodeReads: nodes}, nil, nil)
	access.admin, access.projectEditor, access.writing = form.role == "admin", form.role == "editor", write
	if err := requireCrossProjectPlanEndpoint(ctx, access, ref.RootRecordID, endpoint); err != nil {
		return result, err
	}
	root, err := requireRecordPlanScheduleRoot(ctx, access, ref.RootRecordID)
	if err != nil {
		return result, err
	}
	activity := root
	if endpoint.RecordID != root.ID {
		activity, err = findRecord(ctx, tx, actor.TenantID(), ref.ProjectID, endpoint.RecordID)
		if err != nil {
			return result, err
		}
		action, err := access.loadRecordActionAccess(ctx, activity.ID)
		if err != nil {
			return result, err
		}
		if err := action.require(ctx, access, activity, action.policy.Update, write); err != nil {
			return result, err
		}
	}
	plan, err := loadRecordPlanSettings(ctx, tx, actor.TenantID(), ref.ProjectID, ref.RootRecordID)
	if err != nil {
		return result, err
	}
	return planningcontract.DateRuleBindingVersion{
		ConfigRevision:   form.revision,
		RootRevision:     root.Revision,
		PlanRevision:     plan.Revision,
		ActivityRevision: activity.Revision,
	}, nil
}

// LockPeerProjects implements planningkit.DateRuleBindingsWriter on Service.
func (s *Service) LockPeerProjects(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, bindings []planningcontract.CrossProjectDateRuleBinding) error {
	return lockPeerProjectsTx(ctx, tx, actor, projectID, bindings)
}

// PersistBindings implements planningkit.DateRuleBindingsWriter on Service.
func (s *Service) PersistBindings(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, revision int64, bindings []planningcontract.CrossProjectDateRuleBinding) error {
	return persistDateRuleBindingsTx(ctx, tx, s.projectEvents, actor, projectID, revision, bindings)
}

// ProjectCrossProjectDateRuleBindings returns the caller's authorized view of
// a project's cross-project date-rule default bindings and definition slots.
func (s *Service) ProjectCrossProjectDateRuleBindings(ctx context.Context, actor planningcontract.Actor, projectID string) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	if actor.IsApplication() {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, applicationOperationForbidden()
	}
	if s.dateRuleBindings.VerifyEndpoint == nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, errors.New("planning date-rule bindings endpoint verifier is not configured")
	}
	var result planningcontract.ProjectCrossProjectDateRuleBindings
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = readProjectCrossProjectDateRuleBindingsTx(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		active := make(map[planningcontract.ProjectCrossProjectDateRuleSlot]bool, len(result.Slots))
		for _, slot := range result.Slots {
			active[slot] = true
		}
		visible := make([]planningcontract.CrossProjectDateRuleBinding, 0, len(result.Bindings))
		availability := make(map[planningcontract.CrossProjectPlanEndpoint]bool)
		for _, binding := range result.Bindings {
			slot := binding.Slot()
			if !active[slot] {
				result.Unavailable = append(result.Unavailable, slot)
				continue
			}
			allowed, cached := availability[binding.CrossProjectPlanEndpoint]
			if !cached {
				_, verifyErr := s.dateRuleBindings.VerifyEndpoint(ctx, tx, actor, binding.CrossProjectPlanEndpoint, false)
				if verifyErr != nil && !planningcontract.IsProjectCrossProjectDateRuleBindingUnavailable(verifyErr) {
					return verifyErr
				}
				allowed = verifyErr == nil
				availability[binding.CrossProjectPlanEndpoint] = allowed
			}
			if allowed {
				visible = append(visible, binding)
			} else {
				result.Unavailable = append(result.Unavailable, slot)
			}
		}
		result.Bindings = visible
		return nil
	})
	if err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	return result, nil
}

// ReplaceProjectCrossProjectDateRuleBindings validates, locks peer projects in
// canonical order, verifies endpoints, and replaces a project's cross-project
// date-rule default bindings atomically.
func (s *Service) ReplaceProjectCrossProjectDateRuleBindings(ctx context.Context, actor planningcontract.Actor, projectID string,
	input planningcontract.ReplaceProjectCrossProjectDateRuleBindingsInput,
) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	if actor.IsApplication() {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, applicationOperationForbidden()
	}
	if input.ExpectedRevision < 0 || input.Bindings == nil || (input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1) {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, errs.Invalid(planningcontract.InvalidProjectCrossProjectDateRuleBindingsCode, "请提供有效的修订号及流程绑定列表")
	}
	bindings, err := planningcontract.NormalizeCrossProjectDateRuleBindings(projectID, input.Bindings)
	if err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	if s.dateRuleBindings.VerifyEndpoint == nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, errors.New("planning date-rule bindings endpoint verifier is not configured")
	}
	var result planningcontract.ProjectCrossProjectDateRuleBindings
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Check the local role before evaluating any peer provided in the request, then
		// recheck it under the canonical project locks used by record and rule writes.
		if _, err := requireConfigAdminTx(ctx, tx, actor, projectID, false); err != nil {
			return err
		}
		if err := lockPeerProjectsTx(ctx, tx, actor, projectID, bindings); err != nil {
			return err
		}
		var err error
		result, err = readProjectCrossProjectDateRuleBindingsTx(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != result.ConfigRevision {
			return errs.Conflict("stale_config_revision", "项目配置已更新，请刷新后再保存日期规则绑定")
		}
		if input.ExpectedRevision != result.Revision {
			return errs.Conflict("stale_project_cross_project_date_rule_bindings_revision", "项目日期规则绑定已更新，请刷新后重试")
		}
		if err := planningcontract.ValidateCrossProjectDateRuleBindingSlots(bindings, result.Slots); err != nil {
			return err
		}
		if err := verifyDateRuleBindingEndpointsTx(ctx, tx, s.dateRuleBindings, actor, bindings, true); err != nil {
			return err
		}
		if !slices.Equal(bindings, result.Bindings) {
			result.Revision++
			result.Bindings = bindings
			if err := persistDateRuleBindingsTx(ctx, tx, s.projectEvents, actor, projectID, result.Revision, bindings); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	return result, nil
}

func readProjectCrossProjectDateRuleBindingsTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, write bool) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	configRevision, err := requireConfigAdminTx(ctx, tx, actor, projectID, write)
	if err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	result, err := loadProjectCrossProjectDateRuleBindingsTx(ctx, tx, actor.TenantID(), projectID)
	if err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	result.ConfigRevision = configRevision
	slots, err := loadProjectCrossProjectDateRuleSlotsTx(ctx, tx, actor.TenantID(), projectID, configRevision)
	if err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	result.Slots = slots
	return result, nil
}

func loadProjectCrossProjectDateRuleBindingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	result := planningcontract.ProjectCrossProjectDateRuleBindings{
		Bindings: []planningcontract.CrossProjectDateRuleBinding{},
		Slots:    []planningcontract.ProjectCrossProjectDateRuleSlot{},
	}
	var data []byte
	err := tx.QueryRowContext(ctx, `SELECT revision, bindings FROM project_cross_project_date_rule_bindings WHERE (tenant_id, project_id)=($1,$2)`, tenantID, projectID).Scan(&result.Revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	if err := json.Unmarshal(data, &result.Bindings); err != nil {
		return planningcontract.ProjectCrossProjectDateRuleBindings{}, err
	}
	result.Bindings = sliceOrEmpty(result.Bindings)
	return result, nil
}

func loadProjectCrossProjectDateRuleSlotsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64) ([]planningcontract.ProjectCrossProjectDateRuleSlot, error) {
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, configRevision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return nil, err
	}
	var definition struct {
		Workflows []struct {
			ID       string `json:"id"`
			NodeFlow *struct {
				CrossProjectDateRulePresets []struct {
					PeerKey string `json:"peerKey"`
				} `json:"crossProjectDateRulePresets"`
			} `json:"nodeFlow"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return nil, err
	}
	keys := make(map[planningcontract.ProjectCrossProjectDateRuleSlot]bool)
	for _, workflow := range definition.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		for _, preset := range workflow.NodeFlow.CrossProjectDateRulePresets {
			keys[planningcontract.ProjectCrossProjectDateRuleSlot{WorkflowID: workflow.ID, Key: preset.PeerKey}] = true
		}
	}
	return sliceOrEmpty(slices.SortedFunc(maps.Keys(keys), planningcontract.CompareCrossProjectDateRuleSlots)), nil
}

func lockPeerProjectsTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, bindings []planningcontract.CrossProjectDateRuleBinding) error {
	projects := make(map[string]bool)
	if projectID != "" {
		projects[projectID] = true
	}
	for _, binding := range bindings {
		projects[binding.ProjectID] = true
	}
	if len(projects) == 0 {
		return nil
	}
	if actor.IsApplication() {
		return planningcontract.ProjectCrossProjectDateRuleBindingUnavailable()
	}
	if err := lockTenantDirectoryTx(ctx, tx, actor.TenantID(), false); err != nil {
		if planningcontract.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
			return planningcontract.ProjectCrossProjectDateRuleBindingUnavailable()
		}
		return err
	}
	projectIDs := slices.Sorted(maps.Keys(projects))
	for _, id := range projectIDs {
		revision, _, err := projectAccessWithRoleTx(ctx, tx, actor, id, true)
		if err != nil {
			if planningcontract.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
				return planningcontract.ProjectCrossProjectDateRuleBindingUnavailable()
			}
			return err
		}
		if revision == 0 {
			return planningcontract.ProjectCrossProjectDateRuleBindingUnavailable()
		}
	}
	return nil
}

func verifyDateRuleBindingEndpointsTx(ctx context.Context, tx *sql.Tx, collaborators planningcontract.DateRuleBindingsCollaborators, actor planningcontract.Actor,
	bindings []planningcontract.CrossProjectDateRuleBinding, write bool,
) error {
	seen := make(map[planningcontract.CrossProjectPlanEndpoint]bool, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		if seen[ref] {
			continue
		}
		if _, err := collaborators.VerifyEndpoint(ctx, tx, actor, ref, write); err != nil {
			if planningcontract.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
				return planningcontract.ProjectCrossProjectDateRuleBindingUnavailable()
			}
			return err
		}
		seen[ref] = true
	}
	return nil
}

func persistDateRuleBindingsTx(ctx context.Context, tx *sql.Tx, events planningcontract.ProjectEventWriter, actor planningcontract.Actor, projectID string,
	revision int64, bindings []planningcontract.CrossProjectDateRuleBinding,
) error {
	if events == nil {
		return errors.New("planning project event writer is not configured")
	}
	encoded, err := json.Marshal(sliceOrEmpty(bindings))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_cross_project_date_rule_bindings(tenant_id,project_id,revision,bindings)
		VALUES ($1,$2,$3,$4) ON CONFLICT (tenant_id,project_id) DO UPDATE SET revision=EXCLUDED.revision, bindings=EXCLUDED.bindings`,
		actor.TenantID(), projectID, revision, string(encoded)); err != nil {
		return err
	}
	return events.AppendProjectEvent(ctx, tx, actor, projectID, "project.cross_project_date_rule_bindings_updated",
		"project", projectID, 0, map[string]any{"revision": revision, "bindingCount": len(bindings)})
}
