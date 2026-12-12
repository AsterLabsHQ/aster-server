package bench

import (
	"fmt"
	"strings"
)

// Scale defines database-wide volumes. Comments and notifications remain
// per record and per member respectively, regardless of tenant count.
type Scale struct {
	Name                   string `json:"name"`
	Tenants                int    `json:"tenants"`
	Members                int    `json:"members"`
	Spaces                 int    `json:"spaces"`
	Projects               int    `json:"projects"`
	AutomationProjects     int    `json:"automationProjects"`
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
		AutomationProjects:     50,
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
		AutomationProjects:     50,
		TotalRecords:           200_000,
		LargestProjectRecords:  50_000,
		PanoramaSources:        100,
		PlanRows:               2_000,
		CommentsMin:            0,
		CommentsMax:            5,
		NotificationsPerMember: 1_000,
	}
	ScaleM10 = func() Scale {
		s := ScaleM
		s.Name, s.Tenants = "M10", 10
		return s
	}()
	ScaleL = Scale{
		Name:                   "L",
		Tenants:                1,
		Members:                5_000,
		Spaces:                 50,
		Projects:               1_000,
		AutomationProjects:     50,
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
		AutomationProjects:     50,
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
		AutomationProjects:     4,
		TotalRecords:           160,
		LargestProjectRecords:  80,
		PanoramaSources:        4,
		PlanRows:               20,
		CommentsMin:            0,
		CommentsMax:            3,
		NotificationsPerMember: 12,
	}
)

// ParseScale resolves a case-insensitive tier name.
func ParseScale(raw string) (Scale, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "S":
		return ScaleS, nil
	case "", "M":
		return ScaleM, nil
	case "M10":
		return ScaleM10, nil
	case "L":
		return ScaleL, nil
	case "SQ6":
		return SQ6SignoffScale, nil
	default:
		return Scale{}, fmt.Errorf("unsupported scale %q (want S, M, M10, L, or SQ6)", raw)
	}
}

// tenantScale keeps a single hot project and reserves a smaller project for
// each other tenant's tree, detail and schedule queries. In M10 these are
// 50,000 and 5,000 records respectively. Split the remainder without rounding
// away rows, then distribute it among each tenant's other projects.
func (s Scale) tenantScale(i int) Scale {
	n := s.Tenants
	if n == 1 {
		return s
	}
	s.Tenants = 1
	s.Members /= n
	s.Spaces /= n
	s.Projects /= n
	s.AutomationProjects /= n
	s.PanoramaSources /= n
	s.PlanRows /= n
	localLargest := s.LargestProjectRecords / n
	remaining := s.TotalRecords - s.LargestProjectRecords - (n-1)*localLargest
	if i > 0 {
		s.LargestProjectRecords = localLargest
	}
	s.TotalRecords = s.LargestProjectRecords + remaining/n
	if i < remaining%n {
		s.TotalRecords++
	}
	return s
}

// ProjectRecordCounts returns the exact record count per project so that project 0 has
// LargestProjectRecords and the sum across all Projects equals TotalRecords.
// Multi-tenant projects are ordered by tenant, then by project ID.
func (s Scale) ProjectRecordCounts() []int {
	if s.Tenants > 1 {
		counts := make([]int, 0, s.Projects)
		for i := range s.Tenants {
			counts = append(counts, s.tenantScale(i).ProjectRecordCounts()...)
		}
		return counts
	}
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
