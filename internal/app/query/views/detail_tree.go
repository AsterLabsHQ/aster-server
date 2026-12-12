package views

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"

	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configengine"
	"ones.local/backend/internal/platform/errs"
)

// QueryDetailTreeTx executes the configured tree on the authorized anchor's
// snapshot. Cursors bind the caller, view, form and exact anchor coordinates.
func QueryDetailTreeTx(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor, input workitemcontract.DetailTreeQueryInput) (workitemcontract.RecordTreePage, error) {
	if !workitemcontract.ValidWorkItemID(input.AnchorID) {
		return workitemcontract.RecordTreePage{}, invisibleRecord()
	}
	caller := Caller{Subject: actor.Subject, InstallationTokenDigest: actor.Bearer.TokenDigest()}
	access, _, err := authorizeTreeResourceRead(ctx, tx, caller, input.ProjectID, "work_item.read")
	if err != nil {
		return workitemcontract.RecordTreePage{}, err
	}
	access.admin = access.admin && input.Admin
	tree, _, err := configengine.ProjectTreeViewDefinition(&input.Config, configengine.RelatedTreeViewInput(input.View, input.AnchorTypeID))
	if err != nil {
		return workitemcontract.RecordTreePage{}, errs.Conflict("stale_related_tree_view", "详情树或其层级已更改，请重新打开详情")
	}
	settings := input.View.Tree
	levels := make([]ProjectTreeViewLevel, len(settings.Levels))
	for i, level := range settings.Levels {
		levels[i] = ProjectTreeViewLevel(level)
	}
	view := SavedView{
		ID: input.View.ID,
		ViewInput: ViewInput{
			Name: input.View.Name, TypeID: input.AnchorTypeID, Mode: projectViewModeTree,
			Tree: &ProjectTreeViewSettings{
				TreeID: settings.TreeID, Depth: settings.Depth, RootSort: settings.RootSort,
				Levels: levels, HideEmptyAncestors: settings.HideEmptyAncestors,
			},
		},
	}
	digest := sha256.Sum256([]byte("record-related-tree:v1\x00" + input.FormID + "\x00" + string(input.AnchorRevision)))
	revision := ProjectViewReadRevision(hex.EncodeToString(digest[:]))
	page, err := queryRecordTreeWithScope(ctx, access, tree, view, input.ConfigRevision, revision, view.ID, input.AnchorID, TreeQuery(input.Query))
	if err != nil {
		return workitemcontract.RecordTreePage{}, err
	}
	result := workitemcontract.RecordTreePage{
		Rows: make([]workitemcontract.RecordTreeRow, len(page.Rows)), NextCursor: page.NextCursor,
		Truncated: page.Truncated, ConfigRevision: page.ConfigRevision, ViewRevision: string(page.ViewRevision),
	}
	for i, row := range page.Rows {
		item := row.Record
		result.Rows[i] = workitemcontract.RecordTreeRow{
			Record: workitemcontract.WorkItemQuerySnapshot{
				ID: item.ID, DisplayCode: item.DisplayCode, TypeID: item.TypeID, BusinessLineID: item.BusinessLineID,
				Title: item.Title, Status: item.Status, Values: item.Values, AssigneeIDs: item.AssigneeIDs,
				CreatedAt: item.CreatedAt, CanEdit: item.CanEdit, HasNewWorkflowVersion: item.HasNewWorkflowVersion,
				Revision: workitemcontract.WorkItemRevision(item.Revision),
			},
			ProjectID: row.ProjectID, Level: row.Level, ParentID: row.ParentID, ChildCount: row.ChildCount,
			HasChildren: row.HasChildren, Context: row.Context, ChildCursor: row.ChildCursor,
		}
	}
	return result, nil
}
