package panorama

import (
	"maps"
	"testing"
)

func TestPanoramaRecordWorkloadSplitsPopulatedRolesThenMembers(t *testing.T) {
	roles := map[string][]string{"candidate": {"z", "a"}, "lead": {"a"}, "empty": nil}
	estimate := 9
	team, err := splitPanoramaRecordWorkload(&estimate, roles, "", nil, 2)
	if err != nil || !maps.Equal(team, map[string]int{"a": 7, "z": 2}) {
		t.Fatalf("team = %v, %v", team, err)
	}
	personal, err := splitPanoramaRecordWorkload(&estimate, roles, "z", nil, 1)
	if err != nil || !maps.Equal(personal, map[string]int{"z": 2}) {
		t.Fatalf("personal = %v, %v", personal, err)
	}
	if _, err := splitPanoramaRecordWorkload(&estimate, roles, "", nil, 1); err == nil {
		t.Fatal("two distinct subjects should exceed a one-row limit")
	}
	selected, err := splitPanoramaRecordWorkload(&estimate, roles, "", panoramaWorkloadMembers{"z": true}, 1)
	if err != nil || !maps.Equal(selected, map[string]int{"z": 2}) {
		t.Fatalf("filtered team split should retain the full role allocation: %v, %v", selected, err)
	}
	empty, err := splitPanoramaRecordWorkload(&estimate, roles, "", panoramaWorkloadMembers{}, 0)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty eligible team should produce no workload rows: %v, %v", empty, err)
	}
	datesOnly, err := splitPanoramaRecordWorkload(nil, roles, "", nil, 2)
	if err != nil || !maps.Equal(datesOnly, map[string]int{"a": 0, "z": 0}) {
		t.Fatalf("dates-only subjects = %v, %v", datesOnly, err)
	}
}
