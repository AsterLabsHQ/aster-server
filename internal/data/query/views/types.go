// Package views implements read-only project view listing, detail projection,
// and hierarchical tree view queries.
package views

import viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"

// ValidProjectViewSettingsRevision reports whether revision is a canonical 64-char lowercase hex SHA-256.
func ValidProjectViewSettingsRevision(revision viewsquery.ProjectViewSettingsRevision) bool {
	return viewsquery.ValidHexSHA256(string(revision))
}
