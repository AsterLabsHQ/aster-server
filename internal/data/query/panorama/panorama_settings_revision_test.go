package panorama

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func TestPanoramaSettingsRevisionFollowsVisibleProjection(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	actor := viewsmodel.Actor{Subject: subject}
	public := PanoramaViewSource{ProjectID: "open", TypeID: "item"}
	private := PanoramaViewSource{ProjectID: "private", TypeID: "item"}
	visibility := panoramaSettingsVisibility{panoramaSettingsSourceID(public): {}}
	view := PanoramaView{
		ID: "view",
		PanoramaViewInput: PanoramaViewInput{
			Name: "Settings", SpaceID: "space", Visibility: "shared", Sources: []PanoramaViewSource{public},
		},
	}
	revision := func(actor viewsmodel.Actor, view PanoramaView) PanoramaSettingsRevision {
		t.Helper()
		token, err := panoramaSettingsRevisionFor(actor, visibility.viewProjection(view))
		if err != nil {
			t.Fatal(err)
		}
		if !viewsmodel.ValidPanoramaSettingsRevision(token) {
			t.Fatalf("invalid settings token: %q", token)
		}
		return token
	}
	before := revision(actor, view)
	view.Sources = append(view.Sources, private)
	if after := revision(actor, view); after != before {
		t.Fatal("unreadable source changed the settings token")
	}
	subject, err = authz.NewMemberSubject("tenant", "another-member")
	if err != nil {
		t.Fatal(err)
	}
	another := viewsmodel.Actor{Subject: subject}
	if revision(another, view) == before {
		t.Fatal("settings token is reusable across principals")
	}
	view.Name = "Changed"
	if revision(actor, view) == before {
		t.Fatal("visible settings change did not invalidate the token")
	}
}
