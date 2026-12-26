package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const maxSprintScopeItems = 1000

type sprintRelationConfig struct {
	relationID   string
	sprintTypeID string
	itemTypeID   string
	sprintIsSrc  bool
}

type sprintProjectConfig struct {
	bySprintType map[string][]sprintRelationConfig
	byRelation   map[string]sprintRelationConfig
	byItemType   map[string]sprintRelationConfig
}

func (c sprintProjectConfig) empty() bool {
	return len(c.bySprintType) == 0
}

func (c sprintProjectConfig) splitRelations(sprintTypeID string) (sourceRelIDs, targetRelIDs []string) {
	for _, rel := range c.bySprintType[sprintTypeID] {
		if rel.sprintIsSrc {
			sourceRelIDs = append(sourceRelIDs, rel.relationID)
		} else {
			targetRelIDs = append(targetRelIDs, rel.relationID)
		}
	}
	return sourceRelIDs, targetRelIDs
}

func (c sprintProjectConfig) sprintTypeIDs() []string {
	ids := make([]string, 0, len(c.bySprintType))
	for id := range c.bySprintType {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func buildSprintProjectConfig(definition configmodel.ProjectDefinition) sprintProjectConfig {
	cfg := sprintProjectConfig{
		bySprintType: make(map[string][]sprintRelationConfig),
		byRelation:   make(map[string]sprintRelationConfig),
		byItemType:   make(map[string]sprintRelationConfig),
	}
	relations := indexBy(definition.Relations, func(rel configmodel.Relation) string { return rel.ID })
	for _, kind := range definition.Types {
		if kind.Sprint == nil || len(kind.Sprint.ItemRelationIDs) == 0 {
			continue
		}
		for _, relID := range kind.Sprint.ItemRelationIDs {
			rel, exists := relations[relID]
			if !exists {
				continue
			}
			itemTypeID, ok := configengine.SprintItemRelationTarget(rel, kind.ID)
			if !ok {
				continue
			}
			entry := sprintRelationConfig{
				relationID:   rel.ID,
				sprintTypeID: kind.ID,
				itemTypeID:   itemTypeID,
				sprintIsSrc:  rel.SourceTypeID == kind.ID,
			}
			cfg.bySprintType[kind.ID] = append(cfg.bySprintType[kind.ID], entry)
			cfg.byRelation[rel.ID] = entry
			cfg.byItemType[itemTypeID] = entry
		}
	}
	return cfg
}

type sprintConfigCtxKey struct{}

type cachedSprintConfig struct {
	tx        *sql.Tx
	tenantID  string
	projectID string
	config    sprintProjectConfig
}

func withSprintConfigContext(ctx context.Context, tx *sql.Tx, tenantID, projectID string, cfg sprintProjectConfig) context.Context {
	return context.WithValue(ctx, sprintConfigCtxKey{}, cachedSprintConfig{
		tx: tx, tenantID: tenantID, projectID: projectID, config: cfg,
	})
}

func loadCurrentSprintProjectConfigTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (sprintProjectConfig, error) {
	if cached, ok := ctx.Value(sprintConfigCtxKey{}).(cachedSprintConfig); ok &&
		cached.tx == tx && cached.tenantID == tenantID && cached.projectID == projectID {
		return cached.config, nil
	}
	var raw []byte
	// Definitions can be large; only the sprint types and the relations matter here.
	err := tx.QueryRowContext(ctx, `SELECT jsonb_build_object(
			'types', jsonb_path_query_array(r.definition, '$.types[*] ? (exists (@.sprint))'),
			'relations', COALESCE(r.definition->'relations', '[]'::jsonb))
		FROM projects p
		JOIN project_config_revisions r
		  ON (r.tenant_id, r.project_id, r.revision) = (
			p.tenant_id, p.id,
			COALESCE(NULLIF(p.current_config_revision, 0), (
				SELECT latest.revision FROM project_config_revisions latest
				WHERE (latest.tenant_id, latest.project_id) = (p.tenant_id, p.id)
				ORDER BY latest.revision DESC LIMIT 1
			))
		  )
		WHERE (p.tenant_id, p.id) = ($1, $2)
		  AND jsonb_path_exists(r.definition, '$.types[*].sprint')`, tenantID, projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return sprintProjectConfig{}, nil
	}
	if err != nil {
		return sprintProjectConfig{}, err
	}
	var definition configmodel.ProjectDefinition
	if err := json.Unmarshal(raw, &definition); err != nil {
		return sprintProjectConfig{}, err
	}
	return buildSprintProjectConfig(definition), nil
}

func sprintStatusCategoryTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, flowConfigRevision int64, flowKey, statusID string) (string, error) {
	var category string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((
			SELECT status_def->>'category'
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_def
			WHERE status_def->>'id' = $6
			LIMIT 1
		), '')
		FROM project_record_flows flow
		WHERE (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) = ($1, $2, $3, $4, $5)`,
		tenantID, projectID, flowConfigRevision, typeID, flowKey, statusID).Scan(&category)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return category, err
}

func loadSprintLinkedItemsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sprintID string, sourceRelIDs, targetRelIDs []string, includeTerminated bool) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT item.id::text
		FROM (
			SELECT link.target_id AS item_id
			FROM record_links link
			WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, $2, $3::uuid)
			  AND link.relation_id = ANY($4::text[])
			UNION
			SELECT link.source_id AS item_id
			FROM record_links link
			WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, $2, $3::uuid)
			  AND link.relation_id = ANY($5::text[])
		) linked
		JOIN records item
		  ON (item.tenant_id, item.project_id, item.id) = ($1, $2, linked.item_id)
		WHERE item.archived_at IS NULL AND item.deleted_at IS NULL
		  AND ($6::boolean OR item.terminated_at IS NULL)
		ORDER BY item.id`, tenantID, projectID, sprintID, sourceRelIDs, targetRelIDs, includeTerminated)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func sprintTooLargeError() error {
	return conflict("sprint_too_large", "迭代关联的工作项超过 1000 条，无法记录范围")
}

type sprintStatusTransition struct {
	tenantID          string
	projectID         string
	recordID          string
	prevTypeID        string
	nextTypeID        string
	prevStatus        string
	nextStatus        string
	prevFlowConfigRev int64
	nextFlowConfigRev int64
	prevFlowKey       string
	nextFlowKey       string
}

// syncSprintScopeOnStatusChangeTx updates sprint_scope_entries whenever a sprint
// record changes status category (start, restart, complete, reopen, or return to planned).
func syncSprintScopeOnStatusChangeTx(ctx context.Context, tx *sql.Tx, change sprintStatusTransition) error {
	cfg, err := loadCurrentSprintProjectConfigTx(ctx, tx, change.tenantID, change.projectID)
	if err != nil || cfg.empty() {
		return err
	}
	if _, isSprint := cfg.bySprintType[change.nextTypeID]; !isSprint {
		return nil
	}
	nextCat, err := sprintStatusCategoryTx(ctx, tx, change.tenantID, change.projectID, change.nextTypeID, change.nextFlowConfigRev, change.nextFlowKey, change.nextStatus)
	if err != nil || nextCat == "" {
		return err
	}
	prevCat := ""
	if _, prevWasSprint := cfg.bySprintType[change.prevTypeID]; prevWasSprint && change.prevStatus != "" {
		prevCat, err = sprintStatusCategoryTx(ctx, tx, change.tenantID, change.projectID, change.prevTypeID, change.prevFlowConfigRev, change.prevFlowKey, change.prevStatus)
		if err != nil {
			return err
		}
	}
	if prevCat == nextCat {
		return nil
	}
	sourceRelIDs, targetRelIDs := cfg.splitRelations(change.nextTypeID)
	sourceRelIDs, targetRelIDs = sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs)
	now := time.Now().UTC().Truncate(time.Microsecond)

	switch nextCat {
	case "todo":
		// Returning to planned resets recorded scope so the next start takes a fresh snapshot.
		_, err = tx.ExecContext(ctx, `DELETE FROM sprint_scope_entries
			WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)`,
			change.tenantID, change.projectID, change.recordID)
		return err

	case "in_progress":
		if prevCat == "done" {
			var hasRows bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM sprint_scope_entries
				WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)
			)`, change.tenantID, change.projectID, change.recordID).Scan(&hasRows); err != nil {
				return err
			}
			if hasRows {
				items, err := loadSprintLinkedItemsTx(ctx, tx, change.tenantID, change.projectID, change.recordID, sourceRelIDs, targetRelIDs, true)
				if err != nil {
					return err
				}
				if len(items) > maxSprintScopeItems {
					return sprintTooLargeError()
				}
				return reopenSprintScopeTx(ctx, tx, change.tenantID, change.projectID, change.recordID, items, now)
			}
		}
		items, err := loadSprintLinkedItemsTx(ctx, tx, change.tenantID, change.projectID, change.recordID, sourceRelIDs, targetRelIDs, false)
		if err != nil {
			return err
		}
		if len(items) > maxSprintScopeItems {
			return sprintTooLargeError()
		}
		return startSprintScopeTx(ctx, tx, change.tenantID, change.projectID, change.recordID, items, now)

	case "done":
		if prevCat != "in_progress" {
			var hasOpen bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM sprint_scope_entries
				WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)
				  AND removed_at IS NULL
			)`, change.tenantID, change.projectID, change.recordID).Scan(&hasOpen); err != nil {
				return err
			}
			if !hasOpen {
				items, err := loadSprintLinkedItemsTx(ctx, tx, change.tenantID, change.projectID, change.recordID, sourceRelIDs, targetRelIDs, false)
				if err != nil {
					return err
				}
				if len(items) > maxSprintScopeItems {
					return sprintTooLargeError()
				}
				if err := startSprintScopeTx(ctx, tx, change.tenantID, change.projectID, change.recordID, items, now); err != nil {
					return err
				}
			}
		}
		return completeSprintScopeTx(ctx, tx, change.tenantID, change.projectID, change.recordID)
	}
	return nil
}

func startSprintScopeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sprintID string, itemIDs []string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM sprint_scope_entries
		WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)`,
		tenantID, projectID, sprintID); err != nil {
		return err
	}
	if len(itemIDs) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO sprint_scope_entries
		(tenant_id, project_id, sprint_id, record_id, seq, added_at, initial, estimate_minutes)
		SELECT $1, $2, $3::uuid, item.id, 1, $4, true, item.estimate_minutes
		FROM records item
		WHERE (item.tenant_id, item.project_id) = ($1, $2)
		  AND item.id = ANY($5::uuid[])`,
		tenantID, projectID, sprintID, at, itemIDs)
	return err
}

func completeSprintScopeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sprintID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE sprint_scope_entries entry
		SET final_category = CASE
				WHEN item.terminated_at IS NOT NULL THEN 'terminated'
				ELSE COALESCE((
					SELECT status_def->>'category'
					FROM project_record_flows flow,
						 jsonb_array_elements(flow.snapshot->'statuses') AS status_def
					WHERE (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
						= (item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)
					  AND status_def->>'id' = item.status
					LIMIT 1
				), 'todo')
			END,
			final_estimate_minutes = item.estimate_minutes
		FROM records item
		WHERE (entry.tenant_id, entry.project_id, entry.sprint_id) = ($1, $2, $3::uuid)
		  AND entry.removed_at IS NULL
		  AND (item.tenant_id, item.project_id, item.id) = (entry.tenant_id, entry.project_id, entry.record_id)`,
		tenantID, projectID, sprintID)
	return err
}

func reopenSprintScopeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sprintID string, itemIDs []string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE sprint_scope_entries
		SET final_category = NULL, final_estimate_minutes = NULL
		WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)
		  AND (final_category IS NOT NULL OR final_estimate_minutes IS NOT NULL)`,
		tenantID, projectID, sprintID); err != nil {
		return err
	}
	// Close open stays for items unlinked, archived, or deleted while the sprint was completed.
	if _, err := tx.ExecContext(ctx, `UPDATE sprint_scope_entries
		SET removed_at = GREATEST($4::timestamptz, added_at)
		WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)
		  AND removed_at IS NULL
		  AND NOT (record_id = ANY($5::uuid[]))`,
		tenantID, projectID, sprintID, at, sliceOrEmpty(itemIDs)); err != nil {
		return err
	}
	if len(itemIDs) == 0 {
		return nil
	}
	// Open a new non-initial stay for any currently linked non-terminated item without an open row.
	_, err := tx.ExecContext(ctx, `INSERT INTO sprint_scope_entries
		(tenant_id, project_id, sprint_id, record_id, seq, added_at, initial, estimate_minutes)
		SELECT $1, $2, $3::uuid, item.id,
			COALESCE((
				SELECT max(prior.seq)
				FROM sprint_scope_entries prior
				WHERE (prior.tenant_id, prior.project_id, prior.sprint_id, prior.record_id)
					= ($1, $2, $3::uuid, item.id)
			), 0) + 1,
			$4, false, item.estimate_minutes
		FROM records item
		WHERE (item.tenant_id, item.project_id) = ($1, $2)
		  AND item.id = ANY($5::uuid[])
		  AND item.terminated_at IS NULL
		  AND NOT EXISTS (
			SELECT 1 FROM sprint_scope_entries open_stay
			WHERE (open_stay.tenant_id, open_stay.project_id, open_stay.sprint_id, open_stay.record_id)
				= ($1, $2, $3::uuid, item.id)
			  AND open_stay.removed_at IS NULL
		  )`, tenantID, projectID, sprintID, at, itemIDs)
	return err
}

// lockActiveSprintRowTx locks the sprint row before checking whether it is
// currently active so scope mutations serialize against start, completion, and
// concurrent item additions.
func lockActiveSprintRowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sprintID string) (bool, error) {
	var isActive bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_def
			WHERE status_def->>'id' = sprint.status AND status_def->>'category' = 'in_progress'
		)
		FROM records sprint
		JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = (sprint.tenant_id, sprint.project_id, sprint.flow_config_revision, sprint.type_id, sprint.flow_key)
		WHERE (sprint.tenant_id, sprint.project_id, sprint.id) = ($1, $2, $3::uuid)
		  AND sprint.archived_at IS NULL AND sprint.deleted_at IS NULL AND sprint.terminated_at IS NULL
		FOR NO KEY UPDATE OF sprint`, tenantID, projectID, sprintID).Scan(&isActive)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return isActive, err
}

func addActiveSprintScopeItemTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sprintID, itemID string, enforceLimit bool) error {
	isActiveSprint, err := lockActiveSprintRowTx(ctx, tx, tenantID, projectID, sprintID)
	if err != nil || !isActiveSprint {
		return err
	}
	var activeItem bool
	var estimate sql.NullInt32
	err = tx.QueryRowContext(ctx, `SELECT archived_at IS NULL AND deleted_at IS NULL AND terminated_at IS NULL, estimate_minutes
		FROM records
		WHERE (tenant_id, project_id, id) = ($1, $2, $3::uuid)`,
		tenantID, projectID, itemID).Scan(&activeItem, &estimate)
	if errors.Is(err, sql.ErrNoRows) || !activeItem {
		return nil
	}
	if err != nil {
		return err
	}
	var alreadyOpen bool
	var openCount int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM sprint_scope_entries
			WHERE (tenant_id, project_id, sprint_id, record_id) = ($1, $2, $3::uuid, $4::uuid)
			  AND removed_at IS NULL
		), (
			SELECT count(*) FROM sprint_scope_entries
			WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)
			  AND removed_at IS NULL
		)`, tenantID, projectID, sprintID, itemID).Scan(&alreadyOpen, &openCount); err != nil {
		return err
	}
	if alreadyOpen {
		return nil
	}
	if enforceLimit && openCount >= maxSprintScopeItems {
		return sprintTooLargeError()
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = tx.ExecContext(ctx, `INSERT INTO sprint_scope_entries
		(tenant_id, project_id, sprint_id, record_id, seq, added_at, initial, estimate_minutes)
		VALUES ($1, $2, $3::uuid, $4::uuid,
			COALESCE((
				SELECT max(prior.seq) FROM sprint_scope_entries prior
				WHERE (prior.tenant_id, prior.project_id, prior.sprint_id, prior.record_id)
					= ($1, $2, $3::uuid, $4::uuid)
			), 0) + 1,
			$5, false, $6)`,
		tenantID, projectID, sprintID, itemID, now, estimate)
	return err
}

func closeActiveSprintScopeItemTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, sprintID, itemID string) error {
	isActiveSprint, err := lockActiveSprintRowTx(ctx, tx, tenantID, projectID, sprintID)
	if err != nil || !isActiveSprint {
		return err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = tx.ExecContext(ctx, `UPDATE sprint_scope_entries
		SET removed_at = GREATEST($5::timestamptz, added_at)
		WHERE (tenant_id, project_id, sprint_id, record_id) = ($1, $2, $3::uuid, $4::uuid)
		  AND removed_at IS NULL`, tenantID, projectID, sprintID, itemID, now)
	return err
}

// syncSprintScopeOnLinkChangeTx tracks items entering or leaving an active sprint
// through any link creation, deletion, replacement, type change, or move.
func syncSprintScopeOnLinkChangeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, link workitembiz.Link, added bool) error {
	cfg, err := loadCurrentSprintProjectConfigTx(ctx, tx, tenantID, projectID)
	if err != nil || cfg.empty() {
		return err
	}
	rel, ok := cfg.byRelation[link.RelationID]
	if !ok {
		return nil
	}
	sprintID, itemID := link.TargetID, link.SourceID
	if rel.sprintIsSrc {
		sprintID, itemID = link.SourceID, link.TargetID
	}
	if added {
		return addActiveSprintScopeItemTx(ctx, tx, tenantID, projectID, sprintID, itemID, true)
	}
	return closeActiveSprintScopeItemTx(ctx, tx, tenantID, projectID, sprintID, itemID)
}

// syncSprintScopeOnItemLifecycleTx closes or reopens a linked item's active-sprint
// stay when the item is archived, restored, soft-deleted, recovered, or resumed.
func syncSprintScopeOnItemLifecycleTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, typeID string, active bool) error {
	cfg, err := loadCurrentSprintProjectConfigTx(ctx, tx, tenantID, projectID)
	if err != nil || cfg.empty() {
		return err
	}
	rel, ok := cfg.byItemType[typeID]
	if !ok {
		return nil
	}
	if !active {
		rows, err := tx.QueryContext(ctx, `SELECT sprint_id::text FROM sprint_scope_entries
			WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid)
			  AND removed_at IS NULL
			ORDER BY sprint_id`, tenantID, projectID, recordID)
		sprintIDs, err := scanRows(rows, err, func(row scanner) (string, error) {
			var id string
			return id, row.Scan(&id)
		})
		if err != nil {
			return err
		}
		for _, sprintID := range sprintIDs {
			if err := closeActiveSprintScopeItemTx(ctx, tx, tenantID, projectID, sprintID, recordID); err != nil {
				return err
			}
		}
		return nil
	}
	var sprintID string
	if rel.sprintIsSrc {
		err = tx.QueryRowContext(ctx, `SELECT link.source_id::text FROM record_links link
			WHERE (link.tenant_id, link.project_id, link.relation_id, link.target_id) = ($1, $2, $3, $4::uuid)
			LIMIT 1`, tenantID, projectID, rel.relationID, recordID).Scan(&sprintID)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT link.target_id::text FROM record_links link
			WHERE (link.tenant_id, link.project_id, link.relation_id, link.source_id) = ($1, $2, $3, $4::uuid)
			LIMIT 1`, tenantID, projectID, rel.relationID, recordID).Scan(&sprintID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return addActiveSprintScopeItemTx(ctx, tx, tenantID, projectID, sprintID, recordID, false)
}

// syncSprintScopeOnTerminationTx freezes an active sprint's final columns when
// the sprint is terminated, reopens them on resume, and records resumed items
// that were terminated before their active sprint started.
func syncSprintScopeOnTerminationTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, typeID, status string, flowConfigRev int64, flowKey string, terminated, live bool) error {
	if !live {
		return nil
	}
	cfg, err := loadCurrentSprintProjectConfigTx(ctx, tx, tenantID, projectID)
	if err != nil || cfg.empty() {
		return err
	}
	if _, isSprint := cfg.bySprintType[typeID]; isSprint {
		cat, err := sprintStatusCategoryTx(ctx, tx, tenantID, projectID, typeID, flowConfigRev, flowKey, status)
		if err != nil || cat != "in_progress" {
			return err
		}
		if terminated {
			return completeSprintScopeTx(ctx, tx, tenantID, projectID, recordID)
		}
		sourceRelIDs, targetRelIDs := cfg.splitRelations(typeID)
		sourceRelIDs, targetRelIDs = sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs)
		now := time.Now().UTC().Truncate(time.Microsecond)
		var hasRows bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM sprint_scope_entries
			WHERE (tenant_id, project_id, sprint_id) = ($1, $2, $3::uuid)
		)`, tenantID, projectID, recordID).Scan(&hasRows); err != nil {
			return err
		}
		if hasRows {
			items, err := loadSprintLinkedItemsTx(ctx, tx, tenantID, projectID, recordID, sourceRelIDs, targetRelIDs, true)
			if err != nil {
				return err
			}
			return reopenSprintScopeTx(ctx, tx, tenantID, projectID, recordID, items, now)
		}
		items, err := loadSprintLinkedItemsTx(ctx, tx, tenantID, projectID, recordID, sourceRelIDs, targetRelIDs, false)
		if err != nil {
			return err
		}
		return startSprintScopeTx(ctx, tx, tenantID, projectID, recordID, items, now)
	}
	if !terminated {
		return syncSprintScopeOnItemLifecycleTx(ctx, tx, tenantID, projectID, recordID, typeID, true)
	}
	return nil
}

func loadRecordSprintIDTx(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, typeID, recordID string, admin bool) (string, error) {
	cfg, err := loadCurrentSprintProjectConfigTx(ctx, tx, actor.TenantID(), projectID)
	if err != nil || cfg.empty() {
		return "", err
	}
	rel, ok := cfg.byItemType[typeID]
	if !ok {
		return "", nil
	}
	memberID := actor.MemberID()
	if actor.IsApplication() {
		memberID = ""
	}
	var sprintID string
	if rel.sprintIsSrc {
		err = tx.QueryRowContext(ctx, `SELECT sprint.id::text
			FROM record_links link
			JOIN records sprint ON (sprint.tenant_id, sprint.project_id, sprint.id) = (link.tenant_id, link.project_id, link.source_id)
			WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, $2, $3::uuid)
			  AND link.relation_id COLLATE "C" = $4 COLLATE "C"
			  AND `+authzsql.RowVisible(authzsql.Table("sprint"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`
			LIMIT 1`, actor.TenantID(), projectID, recordID, rel.relationID, memberID, admin).Scan(&sprintID)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT sprint.id::text
			FROM record_links link
			JOIN records sprint ON (sprint.tenant_id, sprint.project_id, sprint.id) = (link.tenant_id, link.project_id, link.target_id)
			WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, $2, $3::uuid)
			  AND link.relation_id COLLATE "C" = $4 COLLATE "C"
			  AND `+authzsql.RowVisible(authzsql.Table("sprint"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)+`
			LIMIT 1`, actor.TenantID(), projectID, recordID, rel.relationID, memberID, admin).Scan(&sprintID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sprintID, err
}
