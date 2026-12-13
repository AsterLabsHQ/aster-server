package views

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// QueryDetailTreeTx executes the configured tree on the authorized anchor's
// snapshot. Cursors bind the caller, view, form and exact anchor coordinates.
func QueryDetailTreeTx(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, input workitemmodel.DetailTreeQueryInput) (workitemmodel.RecordTreePage, error) {
	if !workitemmodel.ValidWorkItemID(input.AnchorID) {
		return workitemmodel.RecordTreePage{}, invisibleRecord()
	}
	caller := viewsquery.Caller{Subject: actor.Subject, InstallationTokenDigest: actor.Bearer.TokenDigest()}
	access, _, err := authorizeTreeResourceRead(ctx, tx, caller, input.ProjectID, "work_item.read")
	if err != nil {
		return workitemmodel.RecordTreePage{}, err
	}
	access.admin = access.admin && input.Admin
	tree, _, err := configengine.ProjectTreeViewDefinition(&input.Config, configengine.RelatedTreeViewInput(input.View, input.AnchorTypeID))
	if err != nil {
		return workitemmodel.RecordTreePage{}, errs.Conflict("stale_related_tree_view", "详情树或其层级已更改，请重新打开详情")
	}
	settings := input.View.Tree
	levels := make([]viewsquery.ProjectTreeViewLevel, len(settings.Levels))
	for i, level := range settings.Levels {
		levels[i] = viewsquery.ProjectTreeViewLevel(level)
	}
	view := viewsquery.SavedView{
		ID: input.View.ID,
		ViewInput: viewsquery.ViewInput{
			Name: input.View.Name, TypeID: input.AnchorTypeID, Mode: projectViewModeTree,
			Tree: &viewsquery.ProjectTreeViewSettings{
				TreeID: settings.TreeID, Depth: settings.Depth, RootSort: settings.RootSort,
				Levels: levels, HideEmptyAncestors: settings.HideEmptyAncestors,
			},
		},
	}
	digest := sha256.Sum256([]byte("record-related-tree:v1\x00" + input.FormID + "\x00" + string(input.AnchorRevision)))
	revision := viewsquery.ProjectViewReadRevision(hex.EncodeToString(digest[:]))
	page, err := queryRecordTreeWithScope(ctx, access, tree, view, input.ConfigRevision, revision, view.ID, input.AnchorID, viewsquery.TreeQuery(input.Query))
	if err != nil {
		return workitemmodel.RecordTreePage{}, err
	}
	result := workitemmodel.RecordTreePage{
		Rows: make([]workitemmodel.RecordTreeRow, len(page.Rows)), NextCursor: page.NextCursor,
		Truncated: page.Truncated, ConfigRevision: page.ConfigRevision, ViewRevision: string(page.ViewRevision),
	}
	for i, row := range page.Rows {
		item := row.Record
		result.Rows[i] = workitemmodel.RecordTreeRow{
			Record: workitemmodel.WorkItemQuerySnapshot{
				ID: item.ID, DisplayCode: item.DisplayCode, TypeID: item.TypeID, BusinessLineID: item.BusinessLineID,
				Title: item.Title, Status: item.Status, Values: item.Values, AssigneeIDs: item.AssigneeIDs,
				CreatedAt: item.CreatedAt, CanEdit: item.CanEdit, HasNewWorkflowVersion: item.HasNewWorkflowVersion,
				Revision: workitemmodel.WorkItemRevision(item.Revision),
			},
			ProjectID: row.ProjectID, Level: row.Level, ParentID: row.ParentID, ChildCount: row.ChildCount,
			HasChildren: row.HasChildren, Context: row.Context, ChildCursor: row.ChildCursor,
		}
	}
	return result, nil
}
