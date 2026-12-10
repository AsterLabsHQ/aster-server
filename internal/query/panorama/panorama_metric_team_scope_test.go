package panorama

import "testing"

func TestPanoramaMetricTeamSelectionIsProjectScoped(t *testing.T) {
	var unfiltered panoramaWorkloadTeamScope
	if !unfiltered.forProject("project").includes("member") {
		t.Fatal("omitted selector must retain all otherwise allowed members")
	}
	scoped := panoramaWorkloadTeamScope{"one": {"member": true}}
	if !scoped.forProject("one").includes("member") || scoped.forProject("two").includes("member") {
		t.Fatal("selected member eligibility must not follow a member into another project")
	}
}
