package definition

import (
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestProjectAccessRequestPosition(t *testing.T) {
	actor := configmodel.Actor{}
	var mine ProjectAccessRequestQuery
	first, err := mine.Position(actor, "project")
	if err != nil || mine.Limit != 50 || mine.View != "mine" || mine.Status != "" || first.At != nil {
		t.Fatalf("first page: %+v %+v %v", mine, first, err)
	}
	last := definitionmodel.ProjectAccessRequest{ID: "request", CreatedAt: time.Now().UTC()}
	cursor, err := first.Next(last)
	if err != nil {
		t.Fatal(err)
	}
	next := ProjectAccessRequestQuery{Cursor: cursor, Limit: 100}
	position, err := next.Position(actor, "project")
	if err != nil || position.At == nil || !last.CreatedAt.Equal(*position.At) || position.ID != last.ID {
		t.Fatalf("next page: %+v %v", position, err)
	}
	if _, err := next.Position(actor, "other"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("cursor accepted for another project: %v", err)
	}
	review := ProjectAccessRequestQuery{View: "review"}
	if _, err := review.Position(actor, "project"); err != nil || review.Status != "pending" {
		t.Fatalf("review default: %+v %v", review, err)
	}
	for _, query := range []ProjectAccessRequestQuery{
		{Cursor: cursor, View: "review"}, {Cursor: cursor, Status: "approved"},
		{Cursor: "invalid!"}, {Cursor: strings.Repeat("a", 513)}, {Cursor: "e30"},
	} {
		if _, err := query.Position(actor, "project"); !errs.HasCode(err, "invalid_cursor") {
			t.Errorf("cursor accepted: %+v %v", query, err)
		}
	}
	for _, query := range []ProjectAccessRequestQuery{
		{Limit: -1}, {Limit: 101}, {View: "all"}, {Status: "superseded"},
	} {
		if _, err := query.Position(actor, "project"); err == nil {
			t.Errorf("filter accepted: %+v", query)
		}
	}
}
