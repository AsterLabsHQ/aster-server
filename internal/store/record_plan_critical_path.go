package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"
)

type RecordPlanOptions struct {
	CriticalPath bool
	BaselineID   string
}

type RecordPlanRowCriticalPath struct {
	TotalFloatWorkdays *int `json:"totalFloatWorkdays,omitempty"`
	Critical           bool `json:"critical"`
	Skipped            bool `json:"skipped,omitempty"`
}

type RecordPlanCriticalEdge struct {
	PredecessorID string `json:"predecessorId"`
	SuccessorID   string `json:"successorId"`
	Kind          string `json:"kind"`
}

type RecordPlanCriticalPath struct {
	ProjectEndDate   string                   `json:"projectEndDate,omitempty"`
	CriticalRowCount int                      `json:"criticalRowCount"`
	CriticalEdges    []RecordPlanCriticalEdge `json:"criticalEdges"`
	Partial          bool                     `json:"partial,omitempty"`
}

type planCriticalExternalConstraint struct {
	localRowID string
	isPred     bool // true: peer -> localRow; false: localRow -> peer
	kind       string
	peerStart  time.Time
	peerFinish time.Time
}

type workdayCalendarIndex struct {
	minDay   int64
	nextOrd  []int
	prevOrd  []int
	dayOfOrd []int64
}

func buildWorkdayCalendarIndex(calendar workCalendarEvaluator, minDay, maxDay int64) workdayCalendarIndex {
	if maxDay < minDay {
		maxDay = minDay
	}
	// Pad slightly so snapping at boundaries always resolves cleanly.
	minDay -= 14
	maxDay += 14
	length := int(maxDay - minDay + 1)
	nextOrd := make([]int, length)
	prevOrd := make([]int, length)
	dayOfOrd := make([]int64, 0, length)
	ord := 0
	for i := 0; i < length; i++ {
		dayNum := minDay + int64(i)
		day := time.Unix(dayNum*86400, 0).UTC()
		if calendar.isWorking(day) {
			dayOfOrd = append(dayOfOrd, dayNum)
			nextOrd[i] = ord
			prevOrd[i] = ord
			ord++
		} else {
			nextOrd[i] = ord
			prevOrd[i] = ord - 1
		}
	}
	return workdayCalendarIndex{
		minDay:   minDay,
		nextOrd:  nextOrd,
		prevOrd:  prevOrd,
		dayOfOrd: dayOfOrd,
	}
}

func (index workdayCalendarIndex) next(day time.Time) int {
	offset := int(workCalendarDayNumber(day) - index.minDay)
	if offset < 0 {
		return 0
	}
	if offset >= len(index.nextOrd) {
		return len(index.dayOfOrd)
	}
	return index.nextOrd[offset]
}

func (index workdayCalendarIndex) prev(day time.Time) int {
	offset := int(workCalendarDayNumber(day) - index.minDay)
	if offset < 0 {
		return -1
	}
	if offset >= len(index.prevOrd) {
		return len(index.dayOfOrd) - 1
	}
	return index.prevOrd[offset]
}

func rowCompletedForCriticalPath(row RecordPlanRow) bool {
	if row.Kind == "node" {
		return row.Status == nodeCompleted || row.ActualEndAt != nil
	}
	if row.Kind == "task" || row.Kind == "work_item" {
		return row.StatusCategory == "done"
	}
	return false
}

func parseRowCriticalDates(row RecordPlanRow) (start, finish time.Time, completed, ok bool) {
	completed = rowCompletedForCriticalPath(row)
	var startStr, dueStr string
	if row.Schedule != nil {
		startStr, dueStr = row.Schedule.StartDate, row.Schedule.DueDate
	}
	if completed && row.ActualEndAt != nil {
		actualEnd := row.ActualEndAt.UTC()
		actualEndDate := time.Date(actualEnd.Year(), actualEnd.Month(), actualEnd.Day(), 0, 0, 0, 0, time.UTC)
		actualStartDate := actualEndDate
		if row.ActualStartAt != nil {
			s := row.ActualStartAt.UTC()
			actualStartDate = time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, time.UTC)
			if actualStartDate.After(actualEndDate) {
				actualStartDate = actualEndDate
			}
		} else if startStr != "" && validScheduleDate(startStr) {
			if parsed, err := time.Parse(time.DateOnly, startStr); err == nil && !parsed.After(actualEndDate) {
				actualStartDate = parsed
			}
		}
		return actualStartDate, actualEndDate, true, true
	}
	if row.Kind == "milestone" || (row.Kind == "node" && row.IsMilestone) {
		if dueStr == "" || !validScheduleDate(dueStr) {
			return time.Time{}, time.Time{}, completed, false
		}
		due, _ := time.Parse(time.DateOnly, dueStr)
		return due, due, completed, true
	}
	if startStr == "" || dueStr == "" || !validScheduleDate(startStr) || !validScheduleDate(dueStr) || startStr > dueStr {
		if completed && dueStr != "" && validScheduleDate(dueStr) {
			due, _ := time.Parse(time.DateOnly, dueStr)
			return due, due, true, true
		}
		return time.Time{}, time.Time{}, completed, false
	}
	s, _ := time.Parse(time.DateOnly, startStr)
	f, _ := time.Parse(time.DateOnly, dueStr)
	return s, f, completed, true
}

func computeRecordPlanCriticalPath(
	ctx context.Context,
	calendar workCalendarEvaluator,
	rows []RecordPlanRow,
	edges []recordPlanScheduleEdge,
	externals []planCriticalExternalConstraint,
	partial bool,
) (RecordPlanCriticalPath, error) {
	type cpmNode struct {
		rowIndex      int
		rowID         string
		completed     bool
		plannedStart  time.Time
		plannedFinish time.Time
		startOrd      int
		finishOrd     int
		span          int
		es, ef        int
		ls, lf        int
	}

	nodes := make([]cpmNode, 0, len(rows))
	nodeByRowID := make(map[string]int, len(rows))
	var minDay, maxDay int64
	hasDate := false
	trackDate := func(d time.Time) {
		num := workCalendarDayNumber(d)
		if !hasDate {
			minDay, maxDay, hasDate = num, num, true
			return
		}
		if num < minDay {
			minDay = num
		}
		if num > maxDay {
			maxDay = num
		}
	}

	for i := range rows {
		if err := ctx.Err(); err != nil {
			return RecordPlanCriticalPath{}, err
		}
		start, finish, completed, ok := parseRowCriticalDates(rows[i])
		if !ok {
			rows[i].CriticalPath = &RecordPlanRowCriticalPath{Skipped: true}
			continue
		}
		idx := len(nodes)
		nodes = append(nodes, cpmNode{
			rowIndex:      i,
			rowID:         rows[i].ID,
			completed:     completed,
			plannedStart:  start,
			plannedFinish: finish,
		})
		nodeByRowID[rows[i].ID] = idx
		trackDate(start)
		trackDate(finish)
	}

	for _, ext := range externals {
		if _, ok := nodeByRowID[ext.localRowID]; !ok {
			continue
		}
		trackDate(ext.peerStart)
		trackDate(ext.peerFinish)
	}

	summary := RecordPlanCriticalPath{
		CriticalEdges: []RecordPlanCriticalEdge{},
		Partial:       partial,
	}
	if len(nodes) == 0 {
		return summary, nil
	}

	workIndex := buildWorkdayCalendarIndex(calendar, minDay, maxDay)

	var projectEndDate time.Time
	hasPlannedEnd := false
	var fallbackEndDate time.Time
	hasFallbackEnd := false
	for i := range nodes {
		n := &nodes[i]
		if n.completed {
			fOrd := workIndex.prev(n.plannedFinish)
			sOrd := workIndex.next(n.plannedStart)
			if sOrd > fOrd {
				sOrd = fOrd
			}
			n.startOrd = sOrd
			n.finishOrd = fOrd
			n.span = fOrd - sOrd
			// Check if row has a planned due date for project end date calculation.
			if rows[n.rowIndex].Schedule != nil && rows[n.rowIndex].Schedule.DueDate != "" && validScheduleDate(rows[n.rowIndex].Schedule.DueDate) {
				pd, _ := time.Parse(time.DateOnly, rows[n.rowIndex].Schedule.DueDate)
				if !hasPlannedEnd || pd.After(projectEndDate) {
					projectEndDate, hasPlannedEnd = pd, true
				}
			}
			if !hasFallbackEnd || n.plannedFinish.After(fallbackEndDate) {
				fallbackEndDate, hasFallbackEnd = n.plannedFinish, true
			}
		} else {
			sOrd := workIndex.next(n.plannedStart)
			fOrd := workIndex.prev(n.plannedFinish)
			if fOrd < sOrd {
				fOrd = sOrd
			}
			n.startOrd = sOrd
			n.finishOrd = fOrd
			n.span = fOrd - sOrd
			if !hasPlannedEnd || n.plannedFinish.After(projectEndDate) {
				projectEndDate, hasPlannedEnd = n.plannedFinish, true
			}
		}
	}
	if !hasPlannedEnd && hasFallbackEnd {
		projectEndDate = fallbackEndDate
		hasPlannedEnd = true
	}
	var projectFinishOrd int
	if hasPlannedEnd {
		summary.ProjectEndDate = projectEndDate.Format(time.DateOnly)
		projectFinishOrd = workIndex.prev(projectEndDate)
	}

	type cpmEdge struct {
		from int
		to   int
		kind string
	}
	activeEdges := make([]cpmEdge, 0, len(edges))
	outgoing := make([][]int, len(nodes))
	incoming := make([][]int, len(nodes))
	inDegree := make([]int, len(nodes))
	seenEdge := make(map[cpmEdge]struct{}, len(edges))

	for _, edge := range edges {
		if edge.Kind != taskDependencyFinishToStart && edge.Kind != taskDependencyFinishToFinish {
			continue
		}
		from, okFrom := nodeByRowID[edge.From]
		to, okTo := nodeByRowID[edge.To]
		if !okFrom || !okTo {
			continue
		}
		ce := cpmEdge{from: from, to: to, kind: edge.Kind}
		if _, dup := seenEdge[ce]; dup {
			continue
		}
		seenEdge[ce] = struct{}{}
		edgeIdx := len(activeEdges)
		activeEdges = append(activeEdges, ce)
		outgoing[from] = append(outgoing[from], edgeIdx)
		incoming[to] = append(incoming[to], edgeIdx)
		inDegree[to]++
	}

	// Topological sort (Kahn's algorithm) with cycle detection.
	order := make([]int, 0, len(nodes))
	queue := make([]int, 0, len(nodes))
	remInDegree := slices.Clone(inDegree)
	for i, deg := range remInDegree {
		if deg == 0 {
			queue = append(queue, i)
		}
	}
	for head := 0; head < len(queue); head++ {
		if err := ctx.Err(); err != nil {
			return RecordPlanCriticalPath{}, err
		}
		u := queue[head]
		order = append(order, u)
		for _, edgeIdx := range outgoing[u] {
			v := activeEdges[edgeIdx].to
			remInDegree[v]--
			if remInDegree[v] == 0 {
				queue = append(queue, v)
			}
		}
	}
	if len(order) != len(nodes) {
		cycleIDs := extractCriticalPathCycleRowIDs(nodes, remInDegree, outgoing, func(edgeIdx int) int { return activeEdges[edgeIdx].to }, func(nodeIdx int) string { return nodes[nodeIdx].rowID })
		return RecordPlanCriticalPath{}, &Error{
			Code:    "plan_dependency_cycle",
			Message: "计划表依赖存在循环，无法计算关键路径",
			Status:  http.StatusConflict,
			Details: map[string]any{"rowIds": cycleIDs},
		}
	}

	// Collect external cross-project constraints per local node.
	extPreds := make([][]planCriticalExternalConstraint, len(nodes))
	extSuccs := make([][]planCriticalExternalConstraint, len(nodes))
	for _, ext := range externals {
		idx, ok := nodeByRowID[ext.localRowID]
		if !ok {
			continue
		}
		if ext.isPred {
			extPreds[idx] = append(extPreds[idx], ext)
		} else {
			extSuccs[idx] = append(extSuccs[idx], ext)
		}
	}

	// Forward pass: compute ES and EF in workday ordinals.
	for _, u := range order {
		n := &nodes[u]
		if n.completed {
			n.es = n.startOrd
			n.ef = n.finishOrd
			continue
		}
		es := n.startOrd
		for _, ext := range extPreds[u] {
			peerFinishOrd := workIndex.prev(ext.peerFinish)
			switch ext.kind {
			case taskDependencyFinishToStart:
				if cand := peerFinishOrd + 1; cand > es {
					es = cand
				}
			case taskDependencyFinishToFinish:
				if cand := peerFinishOrd - n.span; cand > es {
					es = cand
				}
			}
		}
		for _, edgeIdx := range incoming[u] {
			edge := activeEdges[edgeIdx]
			pred := &nodes[edge.from]
			switch edge.kind {
			case taskDependencyFinishToStart:
				if cand := pred.ef + 1; cand > es {
					es = cand
				}
			case taskDependencyFinishToFinish:
				if cand := pred.ef - n.span; cand > es {
					es = cand
				}
			}
		}
		n.es = es
		n.ef = es + n.span
	}

	// Backward pass: compute LF and LS in workday ordinals.
	for i := len(order) - 1; i >= 0; i-- {
		u := order[i]
		n := &nodes[u]
		lf := projectFinishOrd
		for _, ext := range extSuccs[u] {
			switch ext.kind {
			case taskDependencyFinishToStart:
				peerStartOrd := workIndex.next(ext.peerStart)
				if cand := peerStartOrd - 1; cand < lf {
					lf = cand
				}
			case taskDependencyFinishToFinish:
				peerFinishOrd := workIndex.prev(ext.peerFinish)
				if peerFinishOrd < lf {
					lf = peerFinishOrd
				}
			}
		}
		for _, edgeIdx := range outgoing[u] {
			edge := activeEdges[edgeIdx]
			succ := &nodes[edge.to]
			if succ.completed {
				continue
			}
			switch edge.kind {
			case taskDependencyFinishToStart:
				if cand := succ.ls - 1; cand < lf {
					lf = cand
				}
			case taskDependencyFinishToFinish:
				if succ.lf < lf {
					lf = succ.lf
				}
			}
		}
		n.lf = lf
		n.ls = lf - n.span
	}

	isCritical := make([]bool, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		totalFloat := n.ls - n.es
		critical := !n.completed && totalFloat <= 0
		isCritical[i] = critical
		if critical {
			summary.CriticalRowCount++
		}
		floatCopy := totalFloat
		rows[n.rowIndex].CriticalPath = &RecordPlanRowCriticalPath{
			TotalFloatWorkdays: &floatCopy,
			Critical:           critical,
		}
	}

	for _, edge := range activeEdges {
		if !isCritical[edge.from] || !isCritical[edge.to] {
			continue
		}
		var edgeSlack int
		switch edge.kind {
		case taskDependencyFinishToStart:
			edgeSlack = nodes[edge.to].ls - nodes[edge.from].ef - 1
		case taskDependencyFinishToFinish:
			edgeSlack = nodes[edge.to].lf - nodes[edge.from].ef
		}
		if edgeSlack <= 0 {
			summary.CriticalEdges = append(summary.CriticalEdges, RecordPlanCriticalEdge{
				PredecessorID: nodes[edge.from].rowID,
				SuccessorID:   nodes[edge.to].rowID,
				Kind:          edge.kind,
			})
		}
	}
	slices.SortFunc(summary.CriticalEdges, func(a, b RecordPlanCriticalEdge) int {
		if c := cmp.Compare(a.PredecessorID, b.PredecessorID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.SuccessorID, b.SuccessorID); c != 0 {
			return c
		}
		return cmp.Compare(a.Kind, b.Kind)
	})
	return summary, nil
}

func extractCriticalPathCycleRowIDs[T any](
	nodes []T,
	remInDegree []int,
	outgoing [][]int,
	edgeTarget func(edgeIdx int) int,
	rowID func(nodeIdx int) string,
) []string {
	state := make([]uint8, len(nodes)) // 0: unvisited, 1: visiting, 2: done
	stack := make([]int, 0, len(nodes))
	pos := make([]int, len(nodes))
	for i := range pos {
		pos[i] = -1
	}
	var cycle []string
	var dfs func(u int) bool
	dfs = func(u int) bool {
		state[u] = 1
		pos[u] = len(stack)
		stack = append(stack, u)
		for _, edgeIdx := range outgoing[u] {
			v := edgeTarget(edgeIdx)
			if remInDegree[v] == 0 {
				continue
			}
			if state[v] == 1 {
				for idx := pos[v]; idx < len(stack); idx++ {
					cycle = append(cycle, rowID(stack[idx]))
				}
				return true
			}
			if state[v] == 0 && dfs(v) {
				return true
			}
		}
		stack = stack[:len(stack)-1]
		pos[u] = -1
		state[u] = 2
		return false
	}
	for i := range nodes {
		if remInDegree[i] > 0 && state[i] == 0 {
			if dfs(i) {
				break
			}
		}
	}
	return cycle
}

func attachRecordPlanCriticalPath(
	ctx context.Context,
	access recordAccess,
	root Record,
	visibleRecords []RecordPlanRow,
	truncated bool,
	rows []RecordPlanRow,
) (*RecordPlanCriticalPath, error) {
	partial := truncated
	if !partial {
		hidden, err := hasHiddenRecordPlanDescendants(ctx, access, root.ID, len(visibleRecords))
		if err != nil {
			return nil, err
		}
		partial = hidden
	}
	calendar, err := loadTenantWorkCalendar(ctx, access.tx, access.actor.TenantID)
	if err != nil {
		return nil, err
	}
	edges, _, err := loadIncidentRecordPlanScheduleEdges(ctx, access, root.ID, rows)
	if err != nil {
		return nil, err
	}
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	visibleEdges := make([]recordPlanScheduleEdge, 0, len(edges))
	for _, edge := range edges {
		_, fromOK := byID[edge.From]
		_, toOK := byID[edge.To]
		if !fromOK || !toOK {
			partial = true
			continue
		}
		visibleEdges = append(visibleEdges, edge)
	}
	externals, hiddenCross, err := loadCrossProjectCriticalConstraints(ctx, access, root.ID, byID)
	if err != nil {
		return nil, err
	}
	if hiddenCross {
		partial = true
	}
	result, err := computeRecordPlanCriticalPath(ctx, newWorkCalendarEvaluator(calendar), rows, visibleEdges, externals, partial)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func hasHiddenRecordPlanDescendants(ctx context.Context, access recordAccess, rootID string, visibleCount int) (bool, error) {
	var total int
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE plan_tree(id) AS (
		SELECT $3::uuid
		UNION ALL
		SELECT child.id FROM plan_tree parent
		CROSS JOIN LATERAL (
			SELECT t.id FROM tasks t
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(t.tenant_id,t.project_id,t.id)
			WHERE (t.tenant_id,t.project_id,t.owner_id)=($1,$2,parent.id)
				AND t.id<>$3 AND r.archived_at IS NULL AND r.deleted_at IS NULL
			ORDER BY t.id LIMIT $4
		) child
	) SELECT count(*) FROM (SELECT id FROM plan_tree LIMIT $4) selected`,
		access.actor.TenantID, access.projectID, rootID, maxRecordPlanDescendants+2).Scan(&total)
	if err != nil {
		return false, err
	}
	return total != visibleCount, nil
}

func loadCrossProjectCriticalConstraints(
	ctx context.Context,
	access recordAccess,
	rootID string,
	visibleRows map[string]RecordPlanRow,
) ([]planCriticalExternalConstraint, bool, error) {
	projects, identity, _ := crossSpaceAccessibleProjects(access.actor)
	type rawEdge struct {
		kind             string
		targetProject    string
		targetRoot       string
		targetRecord     string
		targetNode       string
		predProject      string
		predRoot         string
		predRecord       string
		predNode         string
		targetAccessible bool
		targetAdmin      bool
		predAccessible   bool
		predAdmin        bool
	}
	rawEdges, err := queryRows(ctx, access.tx, func(row scanner) (rawEdge, error) {
		var e rawEdge
		err := row.Scan(&e.kind,
			&e.targetProject, &e.targetRoot, &e.targetRecord, &e.targetNode,
			&e.predProject, &e.predRoot, &e.predRecord, &e.predNode,
			&e.targetAccessible, &e.targetAdmin, &e.predAccessible, &e.predAdmin)
		return e, err
	}, `WITH `+projects+`, incident AS (
		SELECT * FROM cross_project_plan_dependencies
		WHERE (tenant_id,target_project_id,target_root_record_id)=($1,$3,$4) AND schedule_linked
		UNION ALL
		SELECT * FROM cross_project_plan_dependencies
		WHERE (tenant_id,predecessor_project_id,predecessor_root_record_id)=($1,$3,$4) AND schedule_linked
	)
	SELECT d.kind,
		d.target_project_id, d.target_root_record_id, d.target_record_id, d.target_node_id,
		d.predecessor_project_id, d.predecessor_root_record_id, d.predecessor_record_id, d.predecessor_node_id,
		target.id IS NOT NULL, COALESCE(target.admin, false),
		pred.id IS NOT NULL, COALESCE(pred.admin, false)
	FROM incident d
	LEFT JOIN accessible_projects target ON target.id = d.target_project_id
	LEFT JOIN accessible_projects pred ON pred.id = d.predecessor_project_id`,
		access.actor.TenantID, identity, access.projectID, rootID)
	if err != nil {
		return nil, false, err
	}
	if len(rawEdges) == 0 {
		return nil, false, nil
	}
	reader := crossProjectPlanEndpointReader{tx: access.tx, actor: access.actor, visibility: make(map[CrossProjectPlanEndpoint]bool)}
	var constraints []planCriticalExternalConstraint
	hidden := false
	for _, edge := range rawEdges {
		targetEP := planActivityEndpoint{recordID: edge.targetRecord, nodeID: edge.targetNode}
		predEP := planActivityEndpoint{recordID: edge.predRecord, nodeID: edge.predNode}
		localIsTarget := edge.targetProject == access.projectID && edge.targetRoot == rootID
		var localEP, peerEP planActivityEndpoint
		var peerRef CrossProjectPlanEndpoint
		var peerAccessible, peerAdmin bool
		if localIsTarget {
			localEP = targetEP
			peerEP = predEP
			peerRef = CrossProjectPlanEndpoint{ProjectID: edge.predProject, RootRecordID: edge.predRoot, ActivityID: predEP.id()}
			peerAccessible, peerAdmin = edge.predAccessible, edge.predAdmin
		} else {
			localEP = predEP
			peerEP = targetEP
			peerRef = CrossProjectPlanEndpoint{ProjectID: edge.targetProject, RootRecordID: edge.targetRoot, ActivityID: targetEP.id()}
			peerAccessible, peerAdmin = edge.targetAccessible, edge.targetAdmin
		}
		if _, localVisible := visibleRows[localEP.id()]; !localVisible {
			hidden = true
			continue
		}
		if !peerAccessible {
			hidden = true
			continue
		}
		peerVisible, err := reader.visible(ctx, peerRef, peerEP, peerAdmin)
		if err != nil {
			return nil, false, err
		}
		if !peerVisible {
			hidden = true
			continue
		}
		start, finish, ok, err := loadVisiblePeerActivityDates(ctx, access.tx, access.actor.TenantID, peerRef.ProjectID, peerEP)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			continue
		}
		constraints = append(constraints, planCriticalExternalConstraint{
			localRowID: localEP.id(),
			isPred:     localIsTarget,
			kind:       edge.kind,
			peerStart:  start,
			peerFinish: finish,
		})
	}
	return constraints, hidden, nil
}

func loadVisiblePeerActivityDates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ep planActivityEndpoint) (time.Time, time.Time, bool, error) {
	if ep.nodeID == "" {
		var startStr, dueStr string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(to_char(planned_start_date,'YYYY-MM-DD'),''), COALESCE(to_char(planned_due_date,'YYYY-MM-DD'),'')
			FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3) AND archived_at IS NULL AND deleted_at IS NULL`,
			tenantID, projectID, ep.recordID).Scan(&startStr, &dueStr)
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, time.Time{}, false, nil
		}
		if err != nil {
			return time.Time{}, time.Time{}, false, err
		}
		if startStr == "" || dueStr == "" || !validScheduleDate(startStr) || !validScheduleDate(dueStr) || startStr > dueStr {
			return time.Time{}, time.Time{}, false, nil
		}
		s, _ := time.Parse(time.DateOnly, startStr)
		f, _ := time.Parse(time.DateOnly, dueStr)
		return s, f, true, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT settings FROM record_plan_settings
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
		tenantID, projectID, ep.recordID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	var settings RecordPlanSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	for _, ns := range settings.NodeSchedules {
		if ns.NodeID != ep.nodeID {
			continue
		}
		startStr, dueStr := ns.Schedule.StartDate, ns.Schedule.DueDate
		if dueStr == "" || !validScheduleDate(dueStr) {
			return time.Time{}, time.Time{}, false, nil
		}
		if startStr == "" {
			startStr = dueStr
		}
		if !validScheduleDate(startStr) || startStr > dueStr {
			return time.Time{}, time.Time{}, false, nil
		}
		s, _ := time.Parse(time.DateOnly, startStr)
		f, _ := time.Parse(time.DateOnly, dueStr)
		return s, f, true, nil
	}
	return time.Time{}, time.Time{}, false, nil
}
