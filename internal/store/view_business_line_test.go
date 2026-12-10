package store

import (
	"errors"
	"slices"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
)

func TestSavedViewBusinessLineReferencesAreSpaceScoped(t *testing.T) {
	catalog := configengine.ViewCatalog{BusinessLineIDs: map[string]bool{"retired-local": true}}
	view := ViewInput{Name: "Design", Visibility: "shared", Mode: "list", CriteriaAudience: projectViewCriteriaReaders}
	view.BusinessLineFilter = &BusinessLineFilter{LineIDs: []string{"retired-local"}}
	if err := catalog.Validate(view); err != nil {
		t.Fatalf("an existing retired line must remain usable: %v", err)
	}
	view.BusinessLineFilter = &BusinessLineFilter{LineIDs: []string{"other-space"}, IncludeUnassigned: true}
	var domain *Error
	if err := catalog.Validate(view); !errors.As(err, &domain) || domain.Code != "unknown_view_business_line" {
		t.Fatalf("foreign local line reference was accepted: %v", err)
	}
	view.BusinessLineFilter = &BusinessLineFilter{RoutingKeys: []string{"unmapped"}}
	if err := catalog.Validate(view); err != nil {
		t.Fatalf("portable filters may refer to a key before its destination config exists: %v", err)
	}
}

func TestProjectTemplateViewBusinessLineFilterIsPortableAndCanonical(t *testing.T) {
	view := ProjectTemplateSharedView{SourceID: "delivery-view", ViewInput: ViewInput{
		Name: "Delivery", Visibility: "shared", Mode: "board",
		BusinessLineFilter: &BusinessLineFilter{LineIDs: []string{"local"}},
	}}
	catalog := configengine.ViewCatalog{BusinessLineIDs: map[string]bool{"local": true}}
	var domain *Error
	if err := validateProjectTemplateView(&view, catalog, map[string]ViewInput{}); !errors.As(err, &domain) || domain.Code != "invalid_template_shared_view" {
		t.Fatalf("a reusable view accepted a local line identifier: %v", err)
	}
	draftViews := []ProjectTemplateSharedView{view}
	if err := configengine.NormalizeTemplateDraftSharedViews(draftViews); !errors.As(err, &domain) || domain.Code != "invalid_template_shared_view" {
		t.Fatalf("a reusable draft accepted a local line identifier: %v", err)
	}
	original := &BusinessLineFilter{
		RoutingKeys: []string{"studio", "delivery", "studio"}, IncludeDescendants: true, IncludeUnassigned: true,
	}
	view.BusinessLineFilter = original
	mapped := map[string]ViewInput{}
	if err := validateProjectTemplateView(&view, configengine.ViewCatalog{}, mapped); err != nil {
		t.Fatalf("a portable condition was rejected: %v", err)
	}
	if captured := mapped[view.SourceID].BusinessLineFilter; captured == nil ||
		!captured.IncludeDescendants || !captured.IncludeUnassigned || !slices.Equal(captured.RoutingKeys, []string{"delivery", "studio"}) {
		t.Fatalf("portable condition was not canonicalized: %+v", captured)
	}
	if !slices.Equal(original.RoutingKeys, []string{"studio", "delivery", "studio"}) {
		t.Fatal("normalization modified a shared input")
	}
}
