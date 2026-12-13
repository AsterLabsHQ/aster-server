// Package workitem implements the read-only work-item query and export
// service: single-project list/filter/formula-sort queries, cross-project
// mapped queries, and CSV/XLSX record exports.
package workitem

import (
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

// ValidProjectViewReadRevision reports whether revision is a canonical 64-char hex SHA-256.
func ValidProjectViewReadRevision(revision workitemquery.ProjectViewReadRevision) bool {
	return viewsquery.ValidProjectViewReadRevision(revision)
}

// ValidWorkItemID reports whether value is a canonical lowercase RFC4122 UUIDv7.
func ValidWorkItemID(value string) bool {
	return platformid.IsValidUUIDv7(value)
}
