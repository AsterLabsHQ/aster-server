package definition

import "testing"

func TestTeamWorkloadPreviewRespectsRecordDenial(t *testing.T) {
	preview, err := previewRecordPermissions(t.Context(), &previewRecordAccess{}, previewTypeDef{}, previewRecord{}, "", "project_membership_required")
	if err != nil {
		t.Fatal(err)
	}
	if preview.TeamWorkload.Allowed || preview.TeamWorkload.Reason != preview.Read.Reason {
		t.Fatalf("team workload decision did not preserve record denial: %+v", preview.TeamWorkload)
	}
}
