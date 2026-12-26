package model

import (
	"path"
	"strings"
	"time"
)

// RecordAttachments lists the files of one work item that the caller may read.
type RecordAttachments struct {
	RecordID    string             `json:"recordId"`
	Attachments []RecordAttachment `json:"attachments"`
}

// RecordAttachment describes a file without a download address.
type RecordAttachment struct {
	ID          string    `json:"id"`
	FieldID     string    `json:"fieldId"`
	FileName    string    `json:"fileName"`
	SizeBytes   int64     `json:"sizeBytes"`
	ContentType string    `json:"contentType"`
	UploadedAt  time.Time `json:"uploadedAt"`
}

// AttachmentContentType names the usual media type of a file name, for an icon
// or a choice of viewer. Nobody checked it against the content.
func AttachmentContentType(fileName string) string {
	if name, ok := attachmentContentTypes[strings.ToLower(path.Ext(fileName))]; ok {
		return name
	}
	return "application/octet-stream"
}

// AttachmentPreviewType returns the content type of a file that a browser can
// show safely. SVG and HTML can run scripts, so they are only downloaded.
func AttachmentPreviewType(fileName string) (string, bool) {
	name := AttachmentContentType(fileName)
	switch name {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/bmp", "application/pdf":
		return name, true
	}
	return "", false
}

// The media type table of the operating system differs between machines.
var attachmentContentTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".svg": "image/svg+xml", ".bmp": "image/bmp", ".tif": "image/tiff", ".tiff": "image/tiff", ".heic": "image/heic", ".avif": "image/avif",
	".mp4": "video/mp4", ".m4v": "video/x-m4v", ".mov": "video/quicktime", ".webm": "video/webm", ".mkv": "video/x-matroska", ".avi": "video/x-msvideo",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav", ".flac": "audio/flac", ".ogg": "audio/ogg",
	".pdf": "application/pdf", ".txt": "text/plain", ".log": "text/plain", ".md": "text/markdown", ".csv": "text/csv", ".html": "text/html",
	".json": "application/json", ".xml": "application/xml", ".yaml": "application/yaml", ".yml": "application/yaml",
	".zip": "application/zip", ".gz": "application/gzip", ".tar": "application/x-tar", ".7z": "application/x-7z-compressed", ".rar": "application/vnd.rar",
	".doc": "application/msword", ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls": "application/vnd.ms-excel", ".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".ppt": "application/vnd.ms-powerpoint", ".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}
