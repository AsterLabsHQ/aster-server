package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"

	"github.com/google/uuid"

	"ones.local/backend/internal/planningkit"
)

const (
	crossProjectAccessibleProjectsMemberSQL = `accessible_projects AS NOT MATERIALIZED (
		SELECT p.id, p.name, p.space_id, p.current_config_revision, m.role = 'admin' AS admin, m.role IN ('admin', 'editor') AS editor
		FROM active_projects p JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND m.member_id = $2 AND p.current_config_revision IS NOT NULL)`

	crossProjectAccessibleProjectsAppSQL = `accessible_projects AS NOT MATERIALIZED (
		SELECT p.id, p.name, p.space_id, p.current_config_revision, false AS admin, g.role = 'editor' AS editor
		FROM active_projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND g.installation_id = $2 AND p.current_config_revision IS NOT NULL)`

	crossProjectPlanDependencyIncidentSelectSQL = `, incident AS (
		SELECT * FROM cross_project_plan_dependencies
		WHERE (tenant_id,target_project_id,target_root_record_id)=($1,$3,$4)
			AND ($5::uuid IS NULL OR id > $5)
		UNION ALL
		SELECT * FROM cross_project_plan_dependencies
		WHERE (tenant_id,predecessor_project_id,predecessor_root_record_id)=($1,$3,$4)
			AND ($5::uuid IS NULL OR id > $5)
	)
	SELECT d.id::text,d.kind,d.schedule_linked,
		d.target_project_id,d.target_root_record_id,d.target_record_id,d.target_node_id,
		d.predecessor_project_id,d.predecessor_root_record_id,d.predecessor_record_id,d.predecessor_node_id,
		target.admin, predecessor.admin
	FROM incident d JOIN accessible_projects target ON target.id=d.target_project_id
	JOIN accessible_projects predecessor ON predecessor.id=d.predecessor_project_id
	ORDER BY d.id LIMIT $6`
)

type crossProjectPlanDependencyPosition struct {
	Scope string `json:"scope"`
	ID    string `json:"id"`
}

func planPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func planQueryChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

func actorScopeParts(actor Actor) (tenantID, memberID, appID, installationID string) {
	tenantID = actor.TenantID()
	memberID = actorMemberID(actor)
	if actor.IsApplication() {
		appID = actor.ApplicationID()
		installationID = actor.InstallationID()
	}
	return
}

func crossProjectPlanDependencyScope(actor Actor, projectID, rootID string) string {
	tenantID, memberID, appID, installationID := actorScopeParts(actor)
	raw, _ := json.Marshal([]string{"cross_project_plan_dependencies", tenantID, memberID, appID, installationID, projectID, rootID})
	return planQueryChecksum(raw)
}

func readCrossProjectPlanDependencyPosition(cursor, scope string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	badCursor := invalid("invalid_cursor", "跨项目计划依赖分页标识无效或不属于此计划")
	if len(cursor) > 512 {
		return "", badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return "", badCursor
	}
	var position crossProjectPlanDependencyPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope {
		return "", badCursor
	}
	id, err := uuid.Parse(position.ID)
	if err != nil || id.String() != position.ID {
		return "", badCursor
	}
	return position.ID, nil
}

func encodeCrossProjectPlanDependencyPosition(scope, id string) string {
	raw, _ := json.Marshal(crossProjectPlanDependencyPosition{Scope: scope, ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

type crossProjectPlanDependencyCandidate struct {
	dependency                    CrossProjectPlanDependency
	target, predecessor           planningkit.PlanActivityEndpoint
	targetAdmin, predecessorAdmin bool
}

func projectRecordReadAccessTx(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) (int64, bool, error) {
	if actor.IsApplication() {
		revision, err := applicationProjectRevision(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
		return revision, false, err
	}
	revision, role, err := projectRoleAccessTx(ctx, tx, actor, projectID, false)
	if err != nil {
		return 0, false, err
	}
	return revision, role == "admin", nil
}

// ListCrossProjectPlanDependencies lists incident cross-project dependencies visible to actor.
func (s *Service) ListCrossProjectPlanDependencies(ctx context.Context, actor Actor, projectID, rootID string, input CrossProjectPlanDependencyQuery) (CrossProjectPlanDependencyPage, error) {
	ctx = planningkit.WithWriter(ctx, s.Writer())
	if automationExecutionForActor(ctx, actor) != nil {
		return CrossProjectPlanDependencyPage{}, applicationOperationForbidden()
	}
	if !validWorkItemID(rootID) {
		return CrossProjectPlanDependencyPage{}, invisibleRecord()
	}
	limit, err := planPageLimit(input.Limit)
	if err != nil {
		return CrossProjectPlanDependencyPage{}, err
	}
	scope := crossProjectPlanDependencyScope(actor, projectID, rootID)
	afterID, err := readCrossProjectPlanDependencyPosition(input.Cursor, scope)
	if err != nil {
		return CrossProjectPlanDependencyPage{}, err
	}
	var page CrossProjectPlanDependencyPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		_, admin, err := projectRecordReadAccessTx(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access := newPlanAccess(tx, actor, projectID, s.workItemWriter(), s.projectEvents)
		access.admin = admin
		if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
			return err
		}
		page = CrossProjectPlanDependencyPage{Items: make([]CrossProjectPlanDependency, 0, limit)}
		reader := crossProjectPlanEndpointReader{
			tx: tx, actor: actor, workItem: s.workItemWriter(), events: s.projectEvents,
			visibility: make(map[CrossProjectPlanEndpoint]bool),
		}
		const batchSize = 100
		cursor := afterID
		for {
			candidates, err := crossProjectPlanDependencyCandidates(ctx, tx, actor, projectID, rootID, cursor, batchSize)
			if err != nil {
				return err
			}
			for _, candidate := range candidates {
				dependency := candidate.dependency
				visible, err := reader.visible(ctx, dependency.Target, candidate.target, candidate.targetAdmin)
				if err != nil {
					return err
				}
				if !visible {
					continue
				}
				visible, err = reader.visible(ctx, dependency.Predecessor, candidate.predecessor, candidate.predecessorAdmin)
				if err != nil {
					return err
				}
				if !visible {
					continue
				}
				if len(page.Items) == limit {
					page.NextCursor = encodeCrossProjectPlanDependencyPosition(scope, page.Items[limit-1].ID)
					return nil
				}
				page.Items = append(page.Items, dependency)
			}
			if len(candidates) < batchSize {
				return nil
			}
			clear(reader.visibility)
			cursor = candidates[len(candidates)-1].dependency.ID
		}
	})
	return page, err
}

func crossProjectPlanDependencyCandidates(ctx context.Context, tx *sql.Tx, actor Actor, projectID, rootID, afterID string, limit int) ([]crossProjectPlanDependencyCandidate, error) {
	var qRows *sql.Rows
	var qErr error
	if actor.IsApplication() {
		qRows, qErr = tx.QueryContext(ctx, `WITH `+crossProjectAccessibleProjectsAppSQL+crossProjectPlanDependencyIncidentSelectSQL,
			actor.TenantID(), actor.InstallationID(), projectID, rootID, sql.NullString{String: afterID, Valid: afterID != ""}, limit)
	} else {
		qRows, qErr = tx.QueryContext(ctx, `WITH `+crossProjectAccessibleProjectsMemberSQL+crossProjectPlanDependencyIncidentSelectSQL,
			actor.TenantID(), actor.MemberID(), projectID, rootID, sql.NullString{String: afterID, Valid: afterID != ""}, limit)
	}
	return scanRows(qRows, qErr, func(row scanner) (crossProjectPlanDependencyCandidate, error) {
		var candidate crossProjectPlanDependencyCandidate
		dependency := &candidate.dependency
		err := row.Scan(&dependency.ID, &dependency.Kind, &dependency.ScheduleLinked,
			&dependency.Target.ProjectID, &dependency.Target.RootRecordID, &candidate.target.RecordID, &candidate.target.NodeID,
			&dependency.Predecessor.ProjectID, &dependency.Predecessor.RootRecordID, &candidate.predecessor.RecordID, &candidate.predecessor.NodeID,
			&candidate.targetAdmin, &candidate.predecessorAdmin)
		dependency.Target.ActivityID = candidate.target.ID()
		dependency.Predecessor.ActivityID = candidate.predecessor.ID()
		return candidate, err
	})
}
