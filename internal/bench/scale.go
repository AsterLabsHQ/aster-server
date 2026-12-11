package bench

import (
	"fmt"
	"strings"
)

// Scale defines the target data volume for a benchmark tier.
type Scale struct {
	Name                   string `json:"name"`
	Tenants                int    `json:"tenants"`
	Members                int    `json:"members"`
	Spaces                 int    `json:"spaces"`
	Projects               int    `json:"projects"`
	TotalRecords           int    `json:"totalRecords"`
	LargestProjectRecords  int    `json:"largestProjectRecords"`
	PanoramaSources        int    `json:"panoramaSources"`
	PlanRows               int    `json:"planRows"`
	CommentsMin            int    `json:"commentsMin"`
	CommentsMax            int    `json:"commentsMax"`
	NotificationsPerMember int    `json:"notificationsPerMember"`
}

var (
	ScaleS = Scale{
		Name:                   "S",
		Tenants:                1,
		Members:                200,
		Spaces:                 5,
		Projects:               50,
		TotalRecords:           20_000,
		LargestProjectRecords:  5_000,
		PanoramaSources:        20,
		PlanRows:               500,
		CommentsMin:            0,
		CommentsMax:            5,
		NotificationsPerMember: 200,
	}
	ScaleM = Scale{
		Name:                   "M",
		Tenants:                1,
		Members:                1_000,
		Spaces:                 20,
		Projects:               200,
		TotalRecords:           200_000,
		LargestProjectRecords:  50_000,
		PanoramaSources:        100,
		PlanRows:               2_000,
		CommentsMin:            0,
		CommentsMax:            5,
		NotificationsPerMember: 1_000,
	}
	ScaleL = Scale{
		Name:                   "L",
		Tenants:                1,
		Members:                5_000,
		Spaces:                 50,
		Projects:               1_000,
		TotalRecords:           1_000_000,
		LargestProjectRecords:  100_000,
		PanoramaSources:        200,
		PlanRows:               2_000,
		CommentsMin:            0,
		CommentsMax:            5,
		NotificationsPerMember: 2_000,
	}
	// SQ6SignoffScale keeps the write benchmark's 50-project working set at the full fixture size.
	SQ6SignoffScale = Scale{
		Name:                   "SQ6",
		Tenants:                1,
		Members:                1_000,
		Spaces:                 20,
		Projects:               50,
		TotalRecords:           2_000_000,
		LargestProjectRecords:  500_000,
		PanoramaSources:        50,
		PlanRows:               2_000,
		CommentsMin:            0,
		CommentsMax:            5,
		NotificationsPerMember: 1_000,
	}
	// tinyTestScale is an unexported minimal tier used solely by automated tests in isolated temp schemas.
	tinyTestScale = Scale{
		Name:                   "TEST",
		Tenants:                1,
		Members:                12,
		Spaces:                 2,
		Projects:               4,
		TotalRecords:           160,
		LargestProjectRecords:  80,
		PanoramaSources:        4,
		PlanRows:               20,
		CommentsMin:            0,
		CommentsMax:            3,
		NotificationsPerMember: 12,
	}
)

// ParseScale resolves S, M, L, or SQ6 (case-insensitive) into its Scale specification.
func ParseScale(raw string) (Scale, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "S":
		return ScaleS, nil
	case "", "M":
		return ScaleM, nil
	case "L":
		return ScaleL, nil
	case "SQ6":
		return SQ6SignoffScale, nil
	default:
		return Scale{}, fmt.Errorf("unsupported scale %q (want S, M, L, or SQ6)", raw)
	}
}

// ProjectRecordCounts returns the exact record count per project so that project 0 has
// LargestProjectRecords and the sum across all Projects equals TotalRecords.
func (s Scale) ProjectRecordCounts() []int {
	counts := make([]int, s.Projects)
	if s.Projects == 0 {
		return counts
	}
	counts[0] = s.LargestProjectRecords
	if s.Projects == 1 {
		counts[0] = s.TotalRecords
		return counts
	}
	remaining := s.TotalRecords - s.LargestProjectRecords
	otherProjects := s.Projects - 1
	base := remaining / otherProjects
	extra := remaining % otherProjects
	for i := 1; i < s.Projects; i++ {
		counts[i] = base
		if i-1 < extra {
			counts[i]++
		}
	}
	return counts
}
