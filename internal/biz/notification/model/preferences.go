package model

const MaxMutedNotificationProjects = 200

// NotificationCategories toggles in-app notification delivery per category.
// Mandatory kinds (comment mentions and space access approval requests) are
// always delivered even when their category is off or the project is muted.
type NotificationCategories struct {
	Assigned     bool `json:"assigned"`
	Node         bool `json:"node"`
	Due          bool `json:"due"`
	Mention      bool `json:"mention"`
	Followed     bool `json:"followed"`
	Automation   bool `json:"automation"`
	ReviewIssue  bool `json:"reviewIssue"`
	MetricDigest bool `json:"metricDigest"`
	RecordImport bool `json:"recordImport"`
	SpaceAccess  bool `json:"spaceAccess"`
	Agent        bool `json:"agent"`
}

func DefaultNotificationCategories() NotificationCategories {
	return NotificationCategories{
		Assigned:     true,
		Node:         true,
		Due:          true,
		Mention:      true,
		Followed:     true,
		Automation:   true,
		ReviewIssue:  true,
		MetricDigest: true,
		RecordImport: true,
		SpaceAccess:  true,
		Agent:        true,
	}
}

type MemberNotificationPreferences struct {
	Revision        int64                  `json:"revision"`
	Categories      NotificationCategories `json:"categories"`
	MutedProjectIDs []string               `json:"mutedProjectIds"`
}

type UpdateMemberNotificationPreferencesInput struct {
	ExpectedRevision int64                  `json:"expectedRevision"`
	Categories       NotificationCategories `json:"categories"`
	MutedProjectIDs  []string               `json:"mutedProjectIds"`
}
