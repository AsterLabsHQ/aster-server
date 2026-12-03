package store

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// ProjectViewLifecycleRevision is an actor-bound precondition for an active or
// deleted view. Only complete project administrators and private owners get it.
type ProjectViewLifecycleRevision string

func ValidProjectViewLifecycleRevision(revision ProjectViewLifecycleRevision) bool {
	return ValidProjectViewSettingsRevision(ProjectViewSettingsRevision(revision))
}

func projectViewLifecycleRevision(actor Principal, projectID, viewID string, deleted bool, rowRevision int64) ProjectViewLifecycleRevision {
	scope := strings.Join([]string{"project-view-lifecycle:v1", actor.TenantID, projectID, actor.MemberID, viewID,
		strconv.FormatBool(deleted), strconv.FormatInt(rowRevision, 10)}, "\x00")
	sum := sha256.Sum256([]byte(scope))
	return ProjectViewLifecycleRevision(hex.EncodeToString(sum[:]))
}
