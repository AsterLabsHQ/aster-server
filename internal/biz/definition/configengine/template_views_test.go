package configengine

import (
	"testing"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func TestTemplateCaptureOmitsBoardSettings(t *testing.T) {
	input := ViewInput{Name: "看板", Mode: "board", Visibility: "shared", CriteriaAudience: ProjectViewCriteriaReaders,
		Board: &viewsmodel.ProjectBoardViewSettings{SwimlaneBy: &viewsmodel.BoardSwimlaneBy{Property: "assignee"}}}
	snapshot := FilterPortableSharedViews([]SavedView{{ID: "board", ViewInput: input}}, ProjectConfig{}, nil)
	if len(snapshot) != 1 || snapshot[0].Board != nil || snapshot[0].Mode != "board" || input.Board == nil {
		t.Fatalf("template view = %+v", snapshot)
	}
	if err := normalizeTemplateViewScope(&input); formulaTestErrCode(err) != "invalid_template_shared_view" {
		t.Fatalf("accepted project-specific limits in a portable view: %v", err)
	}
}
