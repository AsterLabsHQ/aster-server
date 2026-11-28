package store

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestTemplateViewsRejectFixedScopeAndRecordLists(t *testing.T) {
	empty := []string{}
	seed := []string{"source-record"}
	for _, tc := range []struct {
		name    string
		scope   string
		records *[]string
	}{
		{name: "fixed without serialized content", scope: viewScopeFixed},
		{name: "explicit empty record list", scope: viewScopeCondition, records: &empty},
		{name: "source record identifiers", records: &seed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			views := []templateViewSnapshot{{SourceID: "source-view", ViewInput: ViewInput{
				Name: "模板视图", TypeID: "request", Visibility: "shared", Mode: "list", Scope: tc.scope, RecordIDs: tc.records,
			}}}
			check := func(err error) {
				t.Helper()
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != "invalid_template_shared_view" {
					t.Fatalf("expected invalid_template_shared_view, got %v", err)
				}
			}
			draft := projectTemplateContents{independent: true, release: &SpaceRelease{}}
			check(draft.applyDraftEdits(SaveProjectTemplateDraftInput{SharedViews: &views}))
			check(validateProjectTemplateView(&views[0], viewCatalog{}, map[string]ViewInput{}))
			for _, stored := range []projectTemplateContents{
				{views: views},
				{views: views, independent: true, release: &SpaceRelease{}},
			} {
				snapshot, err := stored.snapshot()
				if err != nil {
					t.Fatal(err)
				}
				var spaceID string
				if stored.independent {
					spaceID = "space"
				}
				_, err = decodeProjectTemplateSnapshot(t.Context(), nil, "tenant", spaceID, 0, snapshot)
				check(err)
			}
		})
	}
}

func TestTemplateViewsPreserveLegacyConditionScope(t *testing.T) {
	snapshot := json.RawMessage(`{"sharedViews":[{"sourceId":"legacy","name":"旧条件视图","visibility":"shared","mode":"list"},{"sourceId":"explicit","name":"显式条件范围","visibility":"shared","mode":"list","scope":"condition"}]}`)
	contents, err := decodeProjectTemplateSnapshot(t.Context(), nil, "tenant", "", 0, snapshot)
	if err != nil || len(contents.views) != 2 {
		t.Fatalf("failed to decode existing template: %+v %v", contents.views, err)
	}
	for _, view := range contents.views {
		if view.Scope != "" || view.RecordIDs != nil {
			t.Fatalf("legacy condition scope was not preserved and canonicalized: %+v", view)
		}
	}
}

func TestTemplateViewsRejectProjectLocalAccess(t *testing.T) {
	for _, mode := range []string{"project", "restricted"} {
		t.Run(mode, func(t *testing.T) {
			settings := &ViewAccessSettings{Mode: mode, Grants: []ViewAccessGrant{{MemberID: "private-member", Role: "collaborator"}}}
			views := []templateViewSnapshot{{SourceID: "view", ViewInput: ViewInput{
				Name: "共享视图", TypeID: "request", Visibility: "shared", Mode: "list", Access: settings,
			}}}
			check := func(err error) {
				t.Helper()
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != "invalid_template_shared_view" {
					t.Fatalf("expected a nonportable template access error, got %v", err)
				}
			}
			draft := projectTemplateContents{independent: true, release: &SpaceRelease{}}
			check(draft.applyDraftEdits(SaveProjectTemplateDraftInput{SharedViews: &views}))
			check(validateProjectTemplateView(&views[0], viewCatalog{}, nil))
			stored := projectTemplateContents{views: views}
			raw, err := stored.snapshot()
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeProjectTemplateSnapshot(t.Context(), nil, "tenant", "", 0, raw)
			check(err)
		})
	}
}
