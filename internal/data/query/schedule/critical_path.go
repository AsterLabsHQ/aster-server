package schedule

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
)

type workCalendarRule struct {
	Date            string `json:"date"`
	Working         bool   `json:"working"`
	RepeatEveryDays int    `json:"repeatEveryDays,omitempty"`
	UntilDate       string `json:"untilDate,omitempty"`
}

type tenantWorkCalendar struct {
	WorkingWeekdays []int                              `json:"workingWeekdays"`
	HolidayRegion   string                             `json:"holidayRegion,omitempty"`
	Rules           []workCalendarRule                 `json:"rules"`
	holidays        *planningbiz.RegionalHolidayLookup `json:"-"`
}

func defaultTenantWorkCalendar() tenantWorkCalendar {
	return tenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules:           []workCalendarRule{},
	}
}

func loadTenantWorkCalendar(ctx context.Context, tx *sql.Tx, tenantID string) (tenantWorkCalendar, error) {
	var settings []byte
	err := tx.QueryRowContext(ctx, `SELECT settings FROM tenant_work_calendar_revisions
		WHERE tenant_id = $1 ORDER BY revision DESC LIMIT 1`, tenantID).Scan(&settings)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultTenantWorkCalendar(), nil
	}
	if err != nil {
		return tenantWorkCalendar{}, err
	}
	var calendar tenantWorkCalendar
	if err := json.Unmarshal(settings, &calendar); err != nil {
		return tenantWorkCalendar{}, err
	}
	if calendar.HolidayRegion != "" {
		calendar.holidays, err = planning.LoadRegionalHolidayLookupTx(ctx, tx, calendar.HolidayRegion)
		if err != nil {
			return tenantWorkCalendar{}, err
		}
	}
	return calendar, nil
}

type evaluatedCalendarRule struct {
	start, end int64
	repeat     int64
	bounded    bool
	working    bool
}

type workCalendarEvaluator struct {
	weekdays [8]bool
	rules    []evaluatedCalendarRule
	holidays *planningbiz.RegionalHolidayLookup
}

func newWorkCalendarEvaluator(calendar tenantWorkCalendar) workCalendarEvaluator {
	evaluate := workCalendarEvaluator{
		rules:    make([]evaluatedCalendarRule, 0, len(calendar.Rules)),
		holidays: calendar.holidays,
	}
	for _, day := range calendar.WorkingWeekdays {
		if day >= 1 && day <= 7 {
			evaluate.weekdays[day] = true
		}
	}
	for _, rule := range calendar.Rules {
		start, _ := time.Parse(time.DateOnly, rule.Date)
		end, _ := time.Parse(time.DateOnly, rule.UntilDate)
		evaluate.rules = append(evaluate.rules, evaluatedCalendarRule{
			start:   planningbiz.WorkCalendarDayNumber(start),
			end:     planningbiz.WorkCalendarDayNumber(end),
			repeat:  int64(rule.RepeatEveryDays),
			bounded: rule.UntilDate != "",
			working: rule.Working,
		})
	}
	return evaluate
}

func (calendar workCalendarEvaluator) isWorking(day time.Time) bool {
	number := planningbiz.WorkCalendarDayNumber(day)
	for _, rule := range calendar.rules {
		delta := number - rule.start
		if delta < 0 || (rule.bounded && number > rule.end) {
			continue
		}
		if delta == 0 || (rule.repeat > 0 && delta%rule.repeat == 0) {
			return rule.working
		}
	}
	if entry, ok := calendar.holidays.Find(number); ok {
		return entry.Working
	}
	return calendar.weekdays[(int(day.Weekday())+6)%7+1]
}

type externalConstraint struct {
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
	offset := int(planningbiz.WorkCalendarDayNumber(day) - index.minDay)
	if offset < 0 {
		return 0
	}
	if offset >= len(index.nextOrd) {
		return len(index.dayOfOrd)
	}
	return index.nextOrd[offset]
}

func (index workdayCalendarIndex) prev(day time.Time) int {
	offset := int(planningbiz.WorkCalendarDayNumber(day) - index.minDay)
	if offset < 0 {
		return -1
	}
	if offset >= len(index.prevOrd) {
		return len(index.dayOfOrd) - 1
	}
	return index.prevOrd[offset]
}

func rowCompletedForCriticalPath(row planRow) bool {
	if row.Kind == "node" {
		return row.Status == nodeCompleted || row.ActualEndAt != nil
	}
	if row.Kind == "task" || row.Kind == "work_item" {
		return row.StatusCategory == "done"
	}
	return false
}

func parseRowCriticalDates(row planRow) (start, finish time.Time, completed, ok bool) {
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
		} else if startStr != "" && schedulequery.ValidScheduleDate(startStr) {
			if parsed, err := time.Parse(time.DateOnly, startStr); err == nil && !parsed.After(actualEndDate) {
				actualStartDate = parsed
			}
		}
		return actualStartDate, actualEndDate, true, true
	}
	if row.Kind == "milestone" || (row.Kind == "node" && row.IsMilestone) {
		if dueStr == "" || !schedulequery.ValidScheduleDate(dueStr) {
			return time.Time{}, time.Time{}, completed, false
		}
		due, _ := time.Parse(time.DateOnly, dueStr)
		return due, due, completed, true
	}
	if startStr == "" || dueStr == "" || !schedulequery.ValidScheduleDate(startStr) || !schedulequery.ValidScheduleDate(dueStr) || startStr > dueStr {
		if completed && dueStr != "" && schedulequery.ValidScheduleDate(dueStr) {
			due, _ := time.Parse(time.DateOnly, dueStr)
			return due, due, true, true
		}
		return time.Time{}, time.Time{}, completed, false
	}
	s, _ := time.Parse(time.DateOnly, startStr)
	f, _ := time.Parse(time.DateOnly, dueStr)
	return s, f, completed, true
}

func computePlanCriticalPath(
	ctx context.Context,
	calendar workCalendarEvaluator,
	rows []planRow,
	edges []planScheduleEdge,
	externals []externalConstraint,
	partial bool,
) (bool, error) {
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
		num := planningbiz.WorkCalendarDayNumber(d)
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
			return false, err
		}
		start, finish, completed, ok := parseRowCriticalDates(rows[i])
		if !ok {
			rows[i].CriticalPath = &schedulequery.RowCriticalPath{Skipped: true}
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

	if len(nodes) == 0 {
		return partial, nil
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
			if rows[n.rowIndex].Schedule != nil && rows[n.rowIndex].Schedule.DueDate != "" && schedulequery.ValidScheduleDate(rows[n.rowIndex].Schedule.DueDate) {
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
		if edge.Kind != dependencyFinishToStart && edge.Kind != dependencyFinishToFinish {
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
			return false, err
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
		cycleIDs := extractCriticalPathCycleRowIDs(nodes, remInDegree, outgoing,
			func(edgeIdx int) int { return activeEdges[edgeIdx].to },
			func(nodeIdx int) string { return nodes[nodeIdx].rowID })
		return false, errs.Conflict("plan_dependency_cycle", "计划表依赖存在循环，无法计算关键路径").
			WithDetails(map[string]any{"rowIds": cycleIDs})
	}

	// Collect external cross-project constraints per local node.
	extPreds := make([][]externalConstraint, len(nodes))
	extSuccs := make([][]externalConstraint, len(nodes))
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
			case dependencyFinishToStart:
				if cand := peerFinishOrd + 1; cand > es {
					es = cand
				}
			case dependencyFinishToFinish:
				if cand := peerFinishOrd - n.span; cand > es {
					es = cand
				}
			}
		}
		for _, edgeIdx := range incoming[u] {
			edge := activeEdges[edgeIdx]
			pred := &nodes[edge.from]
			switch edge.kind {
			case dependencyFinishToStart:
				if cand := pred.ef + 1; cand > es {
					es = cand
				}
			case dependencyFinishToFinish:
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
			case dependencyFinishToStart:
				peerStartOrd := workIndex.next(ext.peerStart)
				if cand := peerStartOrd - 1; cand < lf {
					lf = cand
				}
			case dependencyFinishToFinish:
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
			case dependencyFinishToStart:
				if cand := succ.ls - 1; cand < lf {
					lf = cand
				}
			case dependencyFinishToFinish:
				if succ.lf < lf {
					lf = succ.lf
				}
			}
		}
		n.lf = lf
		n.ls = lf - n.span
	}

	for i := range nodes {
		n := &nodes[i]
		totalFloat := n.ls - n.es
		critical := !n.completed && totalFloat <= 0
		floatCopy := totalFloat
		rows[n.rowIndex].CriticalPath = &schedulequery.RowCriticalPath{
			TotalFloatWorkdays: &floatCopy,
			Critical:           critical,
		}
	}
	return partial, nil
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

func attachCriticalPaths(
	ctx context.Context,
	access readAccess,
	plans map[string]schedulePlan,
	roots []string,
	summaryRoots map[string]bool,
	local []schedulequery.Dependency,
	persisted []planScheduleEdge,
	peers peerProjection,
	page *schedulequery.Page,
) (workCalendarEvaluator, error) {
	calendar, err := loadTenantWorkCalendar(ctx, access.tx, access.tenantID())
	if err != nil {
		return workCalendarEvaluator{}, err
	}
	evaluator := newWorkCalendarEvaluator(calendar)
	grouped := make(map[string][]planScheduleEdge)
	for _, edge := range local {
		if scheduleLinkEnabled(edge.ScheduleLinked) {
			root := edge.Target.PlanRootID
			grouped[root] = append(grouped[root], planScheduleEdge{
				From: edge.Predecessor.ActivityID,
				To:   edge.Target.ActivityID,
				Kind: edge.Kind,
			})
		}
	}
	incident := make(map[string][]planScheduleEdge)
	for _, edge := range persisted {
		incident[edge.From] = append(incident[edge.From], edge)
	}
	for _, root := range roots {
		plan := plans[root]
		known := indexBy(plan.rows, func(row planRow) string { return row.ID })
		edges := grouped[root]
		// The plan reader considers persisted activity links by their incident
		// activities, including task links stored under a nested plan root.
		for _, row := range plan.rows {
			edges = append(edges, incident[row.ID]...)
		}
		edges = slices.DeleteFunc(edges, func(edge planScheduleEdge) bool {
			return known[edge.From].ID == "" || known[edge.To].ID == ""
		})
		slices.SortFunc(edges, func(a, b planScheduleEdge) int {
			return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.Kind, b.Kind))
		})
		partial := plan.truncated || !access.admin || access.isApplication() || peers.limited[root]
		resolvedPartial, err := computePlanCriticalPath(ctx, evaluator, plan.rows, slices.Compact(edges), peers.critical[root], partial)
		if err != nil {
			return workCalendarEvaluator{}, err
		}
		if summaryRoots[root] {
			page.CriticalPaths = append(page.CriticalPaths, schedulequery.CriticalPath{
				ProjectID:  access.projectID,
				PlanRootID: root,
				Partial:    resolvedPartial,
			})
		}
	}
	return evaluator, nil
}

// markDependencies compares each edge with the dates of its two bars. It uses the
// same workdays as the scheduler: every link sets the earliest day of its target.
func markDependencies(calendar workCalendarEvaluator, page *schedulequery.Page) {
	type span struct{ start, finish time.Time }
	spans := make(map[schedulequery.Endpoint]span)
	critical := make(map[schedulequery.Endpoint]bool)
	var days []int64
	for _, bar := range slices.Concat(page.Bars, page.PeerBars) {
		if !bar.Scheduled || bar.ActivityID == "" {
			continue
		}
		// With one date only, a link counts as broken if no other date could keep it.
		start, startErr := time.Parse(time.DateOnly, cmp.Or(bar.StartDate, bar.EndDate))
		finish, finishErr := time.Parse(time.DateOnly, cmp.Or(bar.EndDate, bar.StartDate))
		if startErr != nil || finishErr != nil {
			continue
		}
		spans[bar.Endpoint()] = span{start: start, finish: finish}
		critical[bar.Endpoint()] = bar.CriticalPath != nil && bar.CriticalPath.Critical
		days = append(days, planningbiz.WorkCalendarDayNumber(start), planningbiz.WorkCalendarDayNumber(finish))
	}
	if len(page.Dependencies) == 0 || len(days) == 0 {
		return
	}
	index := buildWorkdayCalendarIndex(calendar, slices.Min(days), slices.Max(days))
	for i := range page.Dependencies {
		edge := &page.Dependencies[i]
		source, sourceOK := spans[edge.Predecessor]
		target, targetOK := spans[edge.Target]
		if !sourceOK || !targetOK {
			continue
		}
		var slack int
		switch edge.Kind {
		case dependencyFinishToStart:
			slack = index.next(target.start) - index.prev(source.finish) - 1
		case dependencyFinishToFinish:
			slack = index.prev(target.finish) - index.prev(source.finish)
		case dateRuleStartToFinish:
			slack = index.prev(target.finish) - index.next(source.start) + 1
			if edge.OffsetWorkdays != nil {
				slack -= *edge.OffsetWorkdays
			}
		default:
			continue
		}
		edge.Violated = slack < 0
		edge.Critical = slack <= 0 && edge.Source == "dependency" && scheduleLinkEnabled(edge.ScheduleLinked) &&
			critical[edge.Predecessor] && critical[edge.Target]
	}
}
