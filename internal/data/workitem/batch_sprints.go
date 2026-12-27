package workitem

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type batchSprintMove struct {
	current, next                     string
	removed, added, kept              *workitemmodel.LinkEvent
	sprintSource, destinationReleased bool
}

// Include hidden and inactive endpoints in the lock set. They cannot be
// treated as an empty slot, even when the caller cannot read their IDs.
func (access recordAccess) batchSprintEndpoints(ctx context.Context, definition configmodel.ProjectDefinition, plan recordBatchUpdatePlan) ([]string, error) {
	ids := plan.recordIDs()
	moves := make(map[string]*batchSprintMove)
	for i := range plan.items {
		row := &plan.items[i]
		if change := row.changes.SprintID; change.Changed() {
			row.sprint = &batchSprintMove{next: change.ID}
			moves[row.id] = row.sprint
			if change.ID != "" {
				ids = append(ids, change.ID)
			}
		}
	}
	if len(moves) == 0 {
		return ids, nil
	}
	cfg := configengine.BuildSprintConfig(definition)
	var relations []string
	for _, rel := range definition.Relations {
		if _, ok := cfg.Relation(rel.ID); ok {
			relations = append(relations, rel.ID)
		}
	}
	if len(relations) > 0 {
		rows, err := access.tx.QueryContext(ctx, `SELECT relation_id,source_id,target_id FROM record_links
			WHERE (tenant_id,project_id)=($1,$2) AND relation_id=ANY($3::text[])
			AND (source_id=ANY($4::uuid[]) OR target_id=ANY($4::uuid[]))`,
			access.actor.TenantID(), access.projectID, relations, slices.Collect(maps.Keys(moves)))
		links, err := scanRows(rows, err, func(row scanner) (workitembiz.Link, error) {
			var link workitembiz.Link
			err := row.Scan(&link.RelationID, &link.SourceID, &link.TargetID)
			return link, err
		})
		if err != nil {
			return nil, err
		}
		for _, link := range links {
			rel, _ := cfg.Relation(link.RelationID)
			item, sprint := link.SourceID, link.TargetID
			if rel.SprintIsSource {
				item, sprint = sprint, item
			}
			if move := moves[item]; move != nil {
				ids = append(ids, sprint)
				move.current = sprint
				if move.next != sprint {
					move.removed = &workitemmodel.LinkEvent{Link: link}
				}
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (row *recordBatchUpdateEntry) rejectSprint(err error) {
	row.rejected, row.sprintError = err, err
}

func (s *Service) checkBatchSprints(ctx context.Context, access recordAccess, plan recordBatchUpdatePlan) error {
	if !slices.ContainsFunc(plan.items, func(row recordBatchUpdateEntry) bool { return row.sprint != nil }) {
		return nil
	}
	definition := access.projectDefinitions[plan.configRevision]
	cfg := configengine.BuildSprintConfig(definition)
	relations := indexBy(definition.Relations, func(r configmodel.Relation) string { return r.ID })
	proposed := maps.Clone(access.facts.records)
	for _, row := range plan.items {
		if row.rejected == nil {
			proposed[row.id] = row.proposed
		}
	}
	for i := range plan.items {
		row := &plan.items[i]
		if row.sprint == nil || row.rejected != nil {
			continue
		}
		rel, ok := cfg.ItemRelation(row.proposed.TypeID)
		if !ok {
			if row.sprint.next != "" || row.sprint.current != "" {
				row.rejectSprint(unavailableSprint())
			}
			continue
		}
		row.sprint.sprintSource = rel.SprintIsSource
		if err := s.checkSprintMove(ctx, access, plan.configRevision, row, relations[rel.ID], proposed); err != nil {
			if _, _, fatal := rejectionReason(err); fatal != nil {
				return fatal
			}
			row.rejectSprint(err)
		}
	}
	// A release proves one free slot for that relation and endpoint only.
	// Check all endpoints before allocating those slots to simultaneous moves.
	type slot struct{ sprint, relation string }
	released := make(map[slot]int)
	for _, row := range plan.items {
		if m := row.sprint; row.rejected == nil && m != nil && m.removed != nil {
			released[slot{m.current, m.removed.RelationID}]++
		}
	}
	for i := range plan.items {
		row := &plan.items[i]
		m := row.sprint
		if row.rejected != nil || m == nil || m.added == nil {
			continue
		}
		key := slot{m.next, m.added.RelationID}
		m.destinationReleased = released[key] > 0
		if err := access.checkSprintLinkCapacity(m.added.Definition, m.sprintSource, m.removed != nil, m.destinationReleased); err != nil {
			row.rejectSprint(err)
		} else if m.destinationReleased {
			released[key]--
		}
	}
	if err := access.checkSprintHierarchy(ctx, plan); err != nil {
		return err
	}
	return access.checkSprintCapacity(ctx, plan)
}

func unavailableSprint() error {
	return conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
}

func (s *Service) checkSprintMove(ctx context.Context, access recordAccess, revision int64, row *recordBatchUpdateEntry, rel configmodel.Relation,
	proposed map[string]workitembiz.Record) error {
	move := row.sprint
	sprintType := rel.TargetTypeID
	if move.sprintSource {
		sprintType = rel.SourceTypeID
	}
	endpoint := func(id string, creating bool) linkRecord {
		record := access.facts.records[id]
		values := record.Values
		if creating {
			values = proposed[id].Values
		}
		return linkRecord{ID: id, TypeID: record.TypeID, Revision: record.Revision, RoleAssignments: record.RoleAssignments, Values: values}
	}
	check := func(id string, creating bool) (workitemmodel.LinkEvent, error) {
		if _, ok := access.facts.revisions[id]; !ok {
			return workitemmodel.LinkEvent{}, unavailableSprint()
		}
		if err := workitemmodel.CheckSprintEndpoint(access.facts.records[id], sprintType, creating); err != nil {
			return workitemmodel.LinkEvent{}, err
		}
		link := workitembiz.Link{RelationID: rel.ID, SourceID: row.id, TargetID: id}
		if move.sprintSource {
			link.SourceID, link.TargetID = id, row.id
		}
		checked, err := checkLinkEndpoints(ctx, access, link, rel, endpoint(link.SourceID, creating), endpoint(link.TargetID, creating), creating)
		if err != nil {
			return checked, err
		}
		return checked, s.checkSprintPublication(ctx, access, revision, link)
	}
	if move.current != "" && move.current != move.next {
		old, err := check(move.current, false)
		if err != nil {
			return err
		}
		move.removed = &old
	}
	if move.next == "" {
		return nil
	}
	next, err := check(move.next, true)
	if err != nil {
		return err
	}
	if move.current == move.next {
		move.kept = &next
		return nil
	}
	move.added = &next
	return nil
}

func (access recordAccess) checkSprintLinkCapacity(rel configmodel.Relation, sprintSource, replaced, destinationReleased bool) error {
	capacity := workitemmodel.LinkCapacity{SourceKnown: replaced, TargetKnown: destinationReleased}
	if sprintSource {
		capacity.SourceKnown, capacity.TargetKnown = capacity.TargetKnown, capacity.SourceKnown
	}
	if access.admin || linkCapacityCovers(capacity, rel) {
		return nil
	}
	if rel.Hierarchy {
		return recordHierarchyWriteForbidden()
	}
	return recordLinkCapacityForbidden()
}

// Remember the edges that authorized this operation, including a retained
// membership. Replaying does not require the old edge to still exist.
type sprintReceipt struct {
	workitembiz.Link
	Added               bool `json:"added,omitempty"`
	Replaced            bool `json:"replaced,omitempty"`
	DestinationReleased bool `json:"destinationReleased,omitempty"`
}

func (m *batchSprintMove) receipt() []sprintReceipt {
	var result []sprintReceipt
	if m == nil {
		return nil
	}
	for _, edge := range []*workitemmodel.LinkEvent{m.removed, m.kept, m.added} {
		if edge != nil {
			result = append(result, sprintReceipt{Link: edge.Link, Added: edge == m.added, Replaced: edge == m.added && m.removed != nil, DestinationReleased: edge == m.added && m.destinationReleased})
		}
	}
	return result
}

func (s *Service) checkSprintPublication(ctx context.Context, access recordAccess, revision int64, link workitembiz.Link) error {
	for _, id := range []string{link.SourceID, link.TargetID} {
		record := access.facts.records[id]
		if record.HasNodeFlow || record.OwnerID != "" {
			checks, err := s.publicationChecks(ctx, access, revision)
			if err != nil || checks == nil {
				return err
			}
			return checks.RequireLink(ctx, revision, link)
		}
	}
	return nil
}

func (s *Service) checkSprintReplay(ctx context.Context, access recordAccess, revision int64, edges []sprintReceipt) error {
	if len(edges) == 0 || access.admin {
		return nil
	}
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return err
	}
	cfg := configengine.BuildSprintConfig(definition)
	relations := indexBy(definition.Relations, func(r configmodel.Relation) string { return r.ID })
	for _, edge := range edges {
		rel, ok := cfg.Relation(edge.RelationID)
		if !ok {
			return unavailableSprint()
		}
		def := relations[edge.RelationID]
		source, target := access.facts.records[edge.SourceID], access.facts.records[edge.TargetID]
		endpoint := func(r workitembiz.Record) linkRecord {
			return linkRecord{ID: r.ID, TypeID: r.TypeID, RoleAssignments: r.RoleAssignments, Values: r.Values}
		}
		if _, err := checkLinkEndpoints(ctx, access, edge.Link, def, endpoint(source), endpoint(target), false); err != nil {
			return err
		}
		if edge.Added {
			if err := access.checkSprintLinkCapacity(def, rel.SprintIsSource, edge.Replaced, edge.DestinationReleased); err != nil {
				return err
			}
		}
		if err := s.checkSprintPublication(ctx, access, revision, edge.Link); err != nil {
			return err
		}
	}
	return nil
}

// Count all open stays, including other relations and invisible items. Each
// bounded relation counts all of its links, even links to inactive records.
func (access recordAccess) checkSprintCapacity(ctx context.Context, plan recordBatchUpdatePlan) error {
	capacities := map[string]*workitemmodel.SprintCapacity{}
	for _, row := range plan.items {
		move := row.sprint
		if row.rejected != nil || move == nil || move.added == nil {
			continue
		}
		sprint := access.facts.records[move.next]
		capacities[sprint.ID] = &workitemmodel.SprintCapacity{Active: statusCategory(sprint.Workflow, sprint.Status) == "in_progress", Links: make(map[string]int)}
	}
	if len(capacities) == 0 {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `WITH wanted AS (SELECT unnest($3::uuid[]) AS id),
		links AS (
			SELECT l.source_id AS id,l.relation_id FROM record_links l JOIN wanted w ON w.id=l.source_id WHERE (l.tenant_id,l.project_id)=($1,$2)
			UNION ALL
			SELECT l.target_id,l.relation_id FROM record_links l JOIN wanted w ON w.id=l.target_id WHERE (l.tenant_id,l.project_id)=($1,$2)
		)
		SELECT id,relation_id,count(*) FROM links GROUP BY id,relation_id
		UNION ALL
		SELECT e.sprint_id,'',count(*) FROM sprint_scope_entries e JOIN wanted w ON w.id=e.sprint_id
			WHERE (e.tenant_id,e.project_id)=($1,$2) AND e.removed_at IS NULL GROUP BY e.sprint_id`,
		access.actor.TenantID(), access.projectID, slices.Collect(maps.Keys(capacities)))
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id, relation string
		var count int
		if err := row.Scan(&id, &relation, &count); err != nil {
			return struct{}{}, err
		}
		if relation == "" {
			capacities[id].Open = count
		} else {
			capacities[id].Links[relation] = count
		}
		return struct{}{}, nil
	})
	if err != nil {
		return err
	}
	for _, row := range plan.items {
		if m := row.sprint; row.rejected == nil && m != nil && m.removed != nil && capacities[m.current] != nil {
			c := capacities[m.current]
			c.Links[m.removed.RelationID]--
			if c.Active {
				c.Open--
			}
		}
	}
	for i := range plan.items {
		row := &plan.items[i]
		m := row.sprint
		if row.rejected != nil || m == nil || m.added == nil {
			continue
		}
		limit := m.added.Definition.TargetMax
		if m.sprintSource {
			limit = m.added.Definition.SourceMax
		}
		if err := capacities[m.next].Admit(m.added.RelationID, limit); err != nil {
			row.rejectSprint(err)
		}
	}
	return nil
}

// Evaluate the final hierarchy, including simultaneous removals. A bounded
// ancestor walk from every affected descendant detects both cycles and depth.
func (access recordAccess) checkSprintHierarchy(ctx context.Context, plan recordBatchUpdatePlan) error {
	var removed, added []workitembiz.Link
	for _, row := range plan.items {
		if row.rejected != nil || row.sprint == nil {
			continue
		}
		if e := row.sprint.removed; e != nil && e.Definition.Hierarchy {
			removed = append(removed, e.Link)
		}
		if e := row.sprint.added; e != nil && e.Definition.Hierarchy {
			added = append(added, e.Link)
		}
	}
	if len(added) == 0 {
		return nil
	}
	changes, err := json.Marshal(map[string][]workitembiz.Link{"added": added, "removed": sliceOrEmpty(removed)})
	if err != nil {
		return err
	}
	rows, err := access.tx.QueryContext(ctx, `WITH RECURSIVE added AS (
			SELECT "sourceId" AS a,"targetId" AS b FROM jsonb_to_recordset($3::jsonb->'added') AS x("sourceId" uuid,"targetId" uuid)
		), edges AS (
			SELECT source_id AS a,target_id AS b FROM record_links
			WHERE (tenant_id,project_id)=($1,$2) AND hierarchy AND NOT EXISTS (
				SELECT 1 FROM jsonb_to_recordset($3::jsonb->'removed') AS x("sourceId" uuid,"targetId" uuid)
				WHERE (source_id,target_id)=(x."sourceId",x."targetId"))
			UNION ALL SELECT a,b FROM added
		), up(root,id,depth) AS (
			SELECT b,a,1 FROM added UNION SELECT u.root,e.a,u.depth+1 FROM up u JOIN edges e ON e.b=u.id WHERE u.depth<=$4
		), down(root,id,depth) AS (
			SELECT b,b,0 FROM added UNION SELECT d.root,e.b,d.depth+1 FROM down d JOIN edges e ON e.a=d.id WHERE d.depth<=$4
		)
		SELECT a,b,
			(SELECT count(*)>1 FROM edges e WHERE e.b=added.b),
			EXISTS(SELECT 1 FROM up WHERE root=added.b AND root=id),
			EXISTS(SELECT 1 FROM up JOIN down USING(root) WHERE root=added.b AND up.depth+down.depth>$4) FROM added`,
		access.actor.TenantID(), access.projectID, string(changes), maxRecordHierarchyDepth)
	byLink := make(map[[2]string]*recordBatchUpdateEntry)
	for i := range plan.items {
		row := &plan.items[i]
		if row.sprint != nil && row.sprint.added != nil {
			link := row.sprint.added
			byLink[[2]string{link.SourceID, link.TargetID}] = row
		}
	}
	_, err = scanRows(rows, err, func(r scanner) (struct{}, error) {
		var source, target string
		var parent, cycle, deep bool
		if err := r.Scan(&source, &target, &parent, &cycle, &deep); err != nil {
			return struct{}{}, err
		}
		row := byLink[[2]string{source, target}]
		switch {
		case cycle:
			row.rejectSprint(conflict("record_hierarchy_cycle", "父子关系不能形成循环"))
		case parent:
			row.rejectSprint(recordHierarchyParentConflict())
		case deep:
			row.rejectSprint(conflict("record_hierarchy_too_deep", "父子关系最多支持 10 层父子链接"))
		}
		return struct{}{}, nil
	})
	return err
}

type sprintLinkWrite struct {
	workitembiz.Link
	Sprint string `json:"sprint"`
	Item   string `json:"item"`
	Active bool   `json:"active"`
}

// Remove every released link before inserting any replacements. The stable
// endpoint locks acquired by checkBatch also serialize scope entry sequences.
func (s *Service) writeBatchSprints(ctx context.Context, access recordAccess, plan recordBatchUpdatePlan) error {
	var removed, added []sprintLinkWrite
	var unlink, link []*workitemmodel.LinkEvent
	endpoints := make(map[string]bool)
	updated := make(map[string]workitembiz.Record)
	for _, row := range plan.items {
		updated[row.id] = row.proposed
		m := row.sprint
		if m == nil {
			continue
		}
		entry := func(id string, e *workitemmodel.LinkEvent) sprintLinkWrite {
			endpoints[id] = true
			r := access.facts.records[id]
			return sprintLinkWrite{e.Link, id, row.id, statusCategory(r.Workflow, r.Status) == "in_progress"}
		}
		if m.removed != nil {
			removed = append(removed, entry(m.current, m.removed))
			unlink = append(unlink, m.removed)
		}
		if m.added != nil {
			added = append(added, entry(m.next, m.added))
			link = append(link, m.added)
		}
	}
	if len(removed)+len(added) == 0 {
		return nil
	}
	tenant, project := access.actor.TenantID(), access.projectID
	now := time.Now().UTC().Truncate(time.Microsecond)
	const changes = `WITH changes AS (
		SELECT * FROM jsonb_to_recordset($3::jsonb) AS c("relationId" text,"sourceId" uuid,"targetId" uuid,sprint uuid,item uuid,active boolean)
	) `
	if len(removed) > 0 {
		raw, err := json.Marshal(removed)
		if err != nil {
			return err
		}
		var deleted int
		err = access.tx.QueryRowContext(ctx, changes+`, deleted AS (
			DELETE FROM record_links l USING changes c
			WHERE (l.tenant_id,l.project_id,l.relation_id,l.source_id,l.target_id)=($1,$2,c."relationId",c."sourceId",c."targetId")
			RETURNING c.sprint,c.item,c.active
		), closed AS (
			UPDATE sprint_scope_entries e SET removed_at=GREATEST($4::timestamptz,e.added_at) FROM deleted d
			WHERE d.active AND (e.tenant_id,e.project_id,e.sprint_id,e.record_id)=($1,$2,d.sprint,d.item) AND e.removed_at IS NULL
		) SELECT count(*) FROM deleted`, tenant, project, string(raw), now).Scan(&deleted)
		if err != nil {
			return err
		}
		if deleted != len(removed) {
			return unavailableSprint()
		}
	}
	if len(added) > 0 {
		raw, err := json.Marshal(added)
		if err != nil {
			return err
		}
		var inserted int
		err = access.tx.QueryRowContext(ctx, changes+`, inserted AS (
			INSERT INTO record_links (tenant_id,project_id,relation_id,source_type_id,target_type_id,source_id,target_id,hierarchy)
			SELECT $1,$2,d.id,d.source_type_id,d.target_type_id,c."sourceId",c."targetId",d.hierarchy
			FROM changes c JOIN relation_defs d ON (d.tenant_id,d.project_id,d.id)=($1,$2,c."relationId")
			ORDER BY c."sourceId",c."targetId" RETURNING 1
		), opened AS (
			INSERT INTO sprint_scope_entries (tenant_id,project_id,sprint_id,record_id,seq,added_at,initial,estimate_minutes)
			SELECT $1,$2,c.sprint,c.item,1+COALESCE((SELECT max(e.seq) FROM sprint_scope_entries e
				WHERE (e.tenant_id,e.project_id,e.sprint_id,e.record_id)=($1,$2,c.sprint,c.item)),0),$4,false,r.estimate_minutes
			FROM changes c JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,c.item) WHERE c.active
		) SELECT count(*) FROM inserted`, tenant, project, string(raw), now).Scan(&inserted)
		if isRecordHierarchyParentConflict(err) {
			return recordHierarchyParentConflict()
		}
		if err != nil {
			return err
		}
		if inserted != len(added) {
			return unavailableSprint()
		}
	}
	var items, sprints []string
	for _, entries := range [][]sprintLinkWrite{removed, added} {
		for _, entry := range entries {
			items = append(items, entry.Item)
			sprints = append(sprints, entry.Sprint)
		}
	}
	if err := advanceSprintClocks(ctx, access.tx, tenant, project, items, sprints); err != nil {
		return err
	}
	// A membership edit can change the audience of a sprint as well as an item.
	if !access.admin {
		if _, err := access.workItemBatchRevisions(ctx, slices.Collect(maps.Keys(endpoints)), authzsql.Active); err != nil {
			return err
		}
	}
	publish := func(event string, edges []*workitemmodel.LinkEvent) error {
		for _, edge := range edges {
			if r, ok := updated[edge.SourceID]; ok {
				edge.Source.Values, edge.Source.Revision = r.Values, r.Revision
			}
			if r, ok := updated[edge.TargetID]; ok {
				edge.Target.Values, edge.Target.Revision = r.Values, r.Revision
			}
			if err := s.appendLinkEvent(ctx, access.tx, access.actor, project, event, *edge); err != nil {
				return err
			}
		}
		return nil
	}
	if err := publish("work_item.unlinked", unlink); err != nil {
		return err
	}
	return publish("work_item.linked", link)
}
