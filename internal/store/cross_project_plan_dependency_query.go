package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
)

type CrossProjectPlanDependencyQuery struct {
	Limit  int
	Cursor string
}

type CrossProjectPlanDependencyPage struct {
	Items      []CrossProjectPlanDependency `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

type crossProjectPlanDependencyPosition struct {
	Scope string `json:"scope"`
	ID    string `json:"id"`
}

func crossProjectPlanDependencyScope(actor Principal, projectID, rootID string) string {
	raw, _ := json.Marshal([]string{"cross_project_plan_dependencies", actor.TenantID,
		actor.MemberID, actor.AppID, actor.InstallationID, projectID, rootID})
	return recordQueryChecksum(raw)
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

// The write path supplies writing access so existing ancestry checks also lock permission groups.
func requireCrossProjectPlanEndpoint(ctx context.Context, access recordAccess, rootID string, endpoint planActivityEndpoint) error {
	if !ValidWorkItemID(rootID) {
		return missingCrossProjectPlanDependency()
	}
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return err
	}
	var rootHasOwner bool
	if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks
		WHERE (tenant_id,project_id,id)=($1,$2,$3) AND owner_id IS NOT NULL)`,
		access.actor.TenantID, access.projectID, rootID).Scan(&rootHasOwner); err != nil {
		return err
	}
	if endpoint.nodeID != "" {
		if rootHasOwner {
			topRoot, err := visiblePlanTaskRoot(ctx, access, rootID)
			if err != nil {
				return err
			}
			if topRoot == "" {
				return missingCrossProjectPlanDependency()
			}
			if err := access.requireRecordVisibility(ctx, topRoot, true); err != nil {
				return err
			}
			if err := access.requirePlanTaskEndpoints(ctx, topRoot, []string{rootID}); err != nil {
				return err
			}
		}
		return access.requirePlanActivityEndpoints(ctx, rootID, []planActivityEndpoint{endpoint})
	}
	if rootHasOwner {
		return missingCrossProjectPlanDependency()
	}
	return access.requirePlanTaskEndpoints(ctx, rootID, []string{endpoint.recordID})
}

type crossProjectPlanDependencyCandidate struct {
	dependency                    CrossProjectPlanDependency
	target, predecessor           planActivityEndpoint
	targetAdmin, predecessorAdmin bool
}

type crossProjectPlanEndpointReader struct {
	tx         *sql.Tx
	actor      Principal
	visibility map[CrossProjectPlanEndpoint]bool
}

func (reader crossProjectPlanEndpointReader) visible(ctx context.Context, ref CrossProjectPlanEndpoint, endpoint planActivityEndpoint, admin bool) (bool, error) {
	if visible, cached := reader.visibility[ref]; cached {
		return visible, nil
	}
	access := recordAccess{tx: reader.tx, actor: reader.actor, projectID: ref.ProjectID, admin: admin}
	err := requireCrossProjectPlanEndpoint(ctx, access, ref.RootRecordID, endpoint)
	var domain *Error
	if err != nil && (!errors.As(err, &domain) || domain.Status != http.StatusNotFound) {
		return false, err
	}
	reader.visibility[ref] = err == nil
	return err == nil, nil
}

func (s *Store) ListCrossProjectPlanDependencies(ctx context.Context, actor Principal, projectID, rootID string, input CrossProjectPlanDependencyQuery) (CrossProjectPlanDependencyPage, error) {
	ctx = s.withPlanningWriter(ctx)
	if automationExecutionForActor(ctx, actor) != nil {
		return CrossProjectPlanDependencyPage{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(rootID) {
		return CrossProjectPlanDependencyPage{}, invisibleRecord()
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return CrossProjectPlanDependencyPage{}, err
	}
	scope := crossProjectPlanDependencyScope(actor, projectID, rootID)
	afterID, err := readCrossProjectPlanDependencyPosition(input.Cursor, scope)
	if err != nil {
		return CrossProjectPlanDependencyPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossProjectPlanDependencyPage{}, err
	}
	defer tx.Rollback()
	_, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return CrossProjectPlanDependencyPage{}, err
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: admin}
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return CrossProjectPlanDependencyPage{}, err
	}
	page := CrossProjectPlanDependencyPage{Items: make([]CrossProjectPlanDependency, 0, limit)}
	reader := crossProjectPlanEndpointReader{tx: tx, actor: actor, visibility: make(map[CrossProjectPlanEndpoint]bool)}
	const batchSize = 100
	for {
		candidates, err := crossProjectPlanDependencyCandidates(ctx, tx, actor, projectID, rootID, afterID, batchSize)
		if err != nil {
			return CrossProjectPlanDependencyPage{}, err
		}
		for _, candidate := range candidates {
			dependency := candidate.dependency
			visible, err := reader.visible(ctx, dependency.Target, candidate.target, candidate.targetAdmin)
			if err != nil {
				return CrossProjectPlanDependencyPage{}, err
			}
			if !visible {
				continue
			}
			visible, err = reader.visible(ctx, dependency.Predecessor, candidate.predecessor, candidate.predecessorAdmin)
			if err != nil {
				return CrossProjectPlanDependencyPage{}, err
			}
			if !visible {
				continue
			}
			// Only a visible lookahead edge can produce a public cursor.
			if len(page.Items) == limit {
				page.NextCursor = encodeCrossProjectPlanDependencyPosition(scope, page.Items[limit-1].ID)
				return page, tx.Commit()
			}
			page.Items = append(page.Items, dependency)
		}
		if len(candidates) < batchSize {
			return page, tx.Commit()
		}
		clear(reader.visibility)
		afterID = candidates[len(candidates)-1].dependency.ID
	}
}

func crossProjectPlanDependencyCandidates(ctx context.Context, tx *sql.Tx, actor Principal, projectID, rootID, afterID string, limit int) ([]crossProjectPlanDependencyCandidate, error) {
	projects, identity, _ := crossSpaceAccessibleProjects(actor)
	return queryRows(ctx, tx, func(row scanner) (crossProjectPlanDependencyCandidate, error) {
		var candidate crossProjectPlanDependencyCandidate
		dependency := &candidate.dependency
		err := row.Scan(&dependency.ID, &dependency.Kind, &dependency.ScheduleLinked,
			&dependency.Target.ProjectID, &dependency.Target.RootRecordID, &candidate.target.recordID, &candidate.target.nodeID,
			&dependency.Predecessor.ProjectID, &dependency.Predecessor.RootRecordID, &candidate.predecessor.recordID, &candidate.predecessor.nodeID,
			&candidate.targetAdmin, &candidate.predecessorAdmin)
		dependency.Target.ActivityID = candidate.target.id()
		dependency.Predecessor.ActivityID = candidate.predecessor.id()
		return candidate, err
	}, `WITH `+projects+`, incident AS (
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
	ORDER BY d.id LIMIT $6`, actor.TenantID, identity, projectID, rootID, sql.NullString{String: afterID, Valid: afterID != ""}, limit)
}
