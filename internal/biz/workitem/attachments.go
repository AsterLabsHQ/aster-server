package workitem

import "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"

// WorkItemAttachmentDownload exposes expiry only on the signed download.
type WorkItemAttachmentDownload struct {
	Attachment WorkItemAttachment      `json:"attachment"`
	Download   filestore.SignedRequest `json:"download"`
	// Preview is absent for a file that a browser cannot show safely.
	Preview *filestore.SignedRequest `json:"preview,omitempty"`
}
