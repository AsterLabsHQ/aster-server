package views

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

const (
	// maxWindowRows bounds the displayed rows that one window is cut from.
	maxWindowRows = 20_000
	// windowParents bounds the parents of one read, because a read orders its
	// rows by their place in the list of parents.
	windowParents   = 500
	maxWindowOffset = 1_000_000
	maxToggledItems = 1000
)

func validateWindowInput(input viewsquery.TreeQuery) error {
	valid := func(id string) bool { return platformid.IsValidUUIDv7(id) }
	switch {
	case !input.Windowed():
		if len(input.ToggledIDs) == 0 {
			return nil
		}
	case input.Cursor == "" && input.ParentID == "" && input.ParentLevel == 0 &&
		(input.Offset == nil || *input.Offset >= 0 && *input.Offset <= maxWindowOffset) && (input.PositionOf == "" || valid(input.PositionOf)) &&
		len(input.ToggledIDs) <= maxToggledItems && !slices.ContainsFunc(input.ToggledIDs, func(id string) bool { return !valid(id) }):
		return nil
	}
	return errs.Invalid("invalid_record_query", "按行号查询时起始位置须为 0 至 1000000，最多指定 1000 个展开或收起的工作项，并且不能使用分页标识或父项")
}

func windowTooLarge() error {
	return errs.Invalid("too_many_displayed_rows", "当前展开的行超过 20000，请收起部分分支或缩小查询范围")
}

// displayedRow is a row before its columns are read.
type displayedRow struct {
	pick            treePick
	level           int
	place, siblings int
}

// displayedRows lists the rows of the tree from top to bottom, as the caller
// expanded it. Levels above the expansion depth are open and the others closed,
// except for the toggled items.
func (plan *treePlan) displayedRows(ctx context.Context, input viewsquery.TreeQuery) ([]displayedRow, error) {
	toggled := make(map[string]bool, len(input.ToggledIDs))
	for _, id := range input.ToggledIDs {
		toggled[id] = true
	}
	open := func(pick treePick, level int) bool { return (level+1 < input.ExpandDepth) != toggled[pick.id] }
	picks, err := plan.prefetch(ctx, 0, nil, maxWindowRows)
	if err != nil {
		return nil, err
	}
	count := len(picks)
	children := []map[string][]treePick{{"": picks}}
	for level := 1; level < len(plan.layers) && count <= maxWindowRows; level++ {
		var parents []string
		for _, pick := range picks {
			if open(pick, level-1) {
				parents = append(parents, pick.id)
			}
		}
		if len(parents) == 0 {
			break
		}
		picks = nil
		byParent := make(map[string][]treePick, len(parents))
		for group := range slices.Chunk(parents, windowParents) {
			found, err := plan.prefetch(ctx, level, group, maxWindowRows-count)
			if err != nil {
				return nil, err
			}
			if count += len(found); count > maxWindowRows {
				break
			}
			for _, pick := range found {
				byParent[pick.parentID] = append(byParent[pick.parentID], pick)
			}
			picks = append(picks, found...)
		}
		children = append(children, byParent)
	}
	if count > maxWindowRows {
		return nil, windowTooLarge()
	}
	rows := make([]displayedRow, 0, count)
	var add func(level int, siblings []treePick)
	add = func(level int, siblings []treePick) {
		for i, pick := range siblings {
			rows = append(rows, displayedRow{pick: pick, level: level, place: i + 1, siblings: len(siblings)})
			if level+1 < len(children) && open(pick, level) {
				add(level+1, children[level+1][pick.id])
			}
		}
	}
	add(0, children[0][""])
	return rows, nil
}

// window answers with the rows at fixed positions of the displayed tree.
func (plan *treePlan) window(ctx context.Context, page viewsquery.TreePage, input viewsquery.TreeQuery) (viewsquery.TreePage, error) {
	rows, err := plan.displayedRows(ctx, input)
	if err != nil {
		return viewsquery.TreePage{}, err
	}
	rows = cutWindow(&page, rows, input)
	picks, nodes := make([][]treePick, len(plan.layers)), make([][]*treeNode, len(plan.layers))
	for _, row := range rows {
		picks[row.level] = append(picks[row.level], row.pick)
	}
	all := make([]*treeNode, 0, len(rows))
	for level := range picks {
		if len(picks[level]) == 0 {
			continue
		}
		if nodes[level], err = plan.readNodes(ctx, level, picks[level]); err != nil {
			return viewsquery.TreePage{}, err
		}
		if err := plan.countChildren(ctx, level, nodes[level]); err != nil {
			return viewsquery.TreePage{}, err
		}
		all = append(all, nodes[level]...)
	}
	if err := plan.readRevisions(ctx, all); err != nil {
		return viewsquery.TreePage{}, err
	}
	for _, row := range rows {
		node := nodes[row.level][0]
		nodes[row.level] = nodes[row.level][1:]
		node.row.PosInSet, node.row.SetSize = row.place, row.siblings
		page.Rows = append(page.Rows, node.row)
	}
	return page, plan.access.completeRows(ctx, page.Rows)
}

// cutWindow describes all displayed rows on the page and returns the wanted ones.
func cutWindow(page *viewsquery.TreePage, rows []displayedRow, input viewsquery.TreeQuery) []displayedRow {
	total := int64(len(rows))
	page.Total = &total
	var layout strings.Builder
	for _, row := range rows {
		layout.WriteString(strconv.Itoa(row.level))
		layout.WriteString(row.pick.id)
	}
	page.LayoutRevision = recordQueryChecksum([]byte(layout.String()))
	if input.PositionOf != "" {
		if index := slices.IndexFunc(rows, func(row displayedRow) bool { return row.pick.id == input.PositionOf }); index >= 0 {
			position := int64(index)
			page.Position = &position
		}
	}
	start := 0
	if input.Offset != nil {
		start = min(*input.Offset, len(rows))
	}
	return rows[start:min(start+input.Limit, len(rows))]
}
