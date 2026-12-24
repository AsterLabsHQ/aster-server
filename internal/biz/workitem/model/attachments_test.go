package model

import "testing"

func TestAttachmentContentType(t *testing.T) {
	for name, want := range map[string]string{"评审.PNG": "image/png", "a.tar.gz": "application/gzip", "notes": "application/octet-stream", "x.exe": "application/octet-stream", ".pdf": "application/pdf"} {
		if got := AttachmentContentType(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}
