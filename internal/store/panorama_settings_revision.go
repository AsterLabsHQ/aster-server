package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"ones.local/backend/internal/viewskit"
)

// PanoramaSettingsRevision is the version of a caller's editable settings.
// The SQL row revision stays private to the persistence transaction.
type PanoramaSettingsRevision = viewskit.PanoramaSettingsRevision

func ValidPanoramaSettingsRevision(revision PanoramaSettingsRevision) bool {
	return viewskit.ValidPanoramaSettingsRevision(revision)
}

func panoramaSettingsRevisionFor(actor Principal, projected PanoramaView) (PanoramaSettingsRevision, error) {
	// Only include caller-visible settings. In particular, do not marshal
	// PanoramaView itself, which also holds the SQL revision and access flags.
	scope := struct {
		Tenant, Member, Application, Installation  string
		View, Space, Name, Visibility, Scope, Sort string
		ActiveGeneration                           int64
		Membership                                 string                            `json:",omitempty"`
		Sources                                    []PanoramaViewSource              `json:",omitempty"`
		Columns                                    []PanoramaViewColumn              `json:",omitempty"`
		Operations                                 *PanoramaViewOperations           `json:",omitempty"`
		Workload                                   *PanoramaWorkloadTimelineDefaults `json:",omitempty"`
		HasWorkloadDefaults, PublishedNavigation   bool
	}{
		Tenant: actor.TenantID, Member: actor.MemberID,
		Application: actor.AppID, Installation: actor.InstallationID,
		View: projected.ID, Space: projected.SpaceID, Name: projected.Name, Visibility: projected.Visibility,
		ActiveGeneration: projected.ActiveGeneration,
		Scope:            projected.Scope, Sort: projected.Sort, Sources: projected.Sources, Columns: projected.Columns,
		Operations: projected.DefaultOperations, Workload: projected.WorkloadTimelineDefaults,
		Membership: projected.MembershipFingerprint, HasWorkloadDefaults: projected.HasWorkloadTimelineDefaults,
		PublishedNavigation: projected.WorkloadNavigationPublished,
	}
	encoded, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	hash.Write([]byte("panorama-settings:v1\x00"))
	hash.Write(encoded)
	return PanoramaSettingsRevision(hex.EncodeToString(hash.Sum(nil))), nil
}
