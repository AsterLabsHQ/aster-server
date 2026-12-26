package model

import "testing"

func TestAttachmentContentType(t *testing.T) {
	for name, want := range map[string]string{"评审.PNG": "image/png", "a.tar.gz": "application/gzip", "notes": "application/octet-stream", "x.exe": "application/octet-stream", ".pdf": "application/pdf"} {
		if got := AttachmentContentType(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func TestAttachmentPreviewType(t *testing.T) {
	for name, want := range map[string]string{
		"截图.PNG": "image/png", "photo.jpeg": "image/jpeg", "评审.pdf": "application/pdf",
		"logo.svg": "", "page.html": "", "page.png.html": "", "notes.txt": "", "clip.mp4": "", "scan.tiff": "", "README": "",
	} {
		if got, ok := AttachmentPreviewType(name); got != want || ok != (want != "") {
			t.Errorf("preview type of %s = %q, %t; want %q", name, got, ok, want)
		}
	}
}
