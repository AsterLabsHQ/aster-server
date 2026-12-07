package store

import "ones.local/backend/internal/viewskit"

type (
	PanoramaRecycleRevision     = viewskit.PanoramaRecycleRevision
	PanoramaViewRecycleBinEntry = viewskit.PanoramaViewRecycleBinEntry
	PanoramaViewRecycleBinPage  = viewskit.PanoramaViewRecycleBinPage
)

func ValidPanoramaRecycleRevision(revision PanoramaRecycleRevision) bool {
	return viewskit.ValidPanoramaRecycleRevision(revision)
}
