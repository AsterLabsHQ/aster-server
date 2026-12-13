package workitem

import "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"

// WorkItemAttachmentDownload exposes expiry only on the signed download.
type WorkItemAttachmentDownload struct {
	Attachment WorkItemAttachment      `json:"attachment"`
	Download   filestore.SignedRequest `json:"download"`
}
