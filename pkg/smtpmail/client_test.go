package smtpmail

import (
	"errors"
	"strings"
	"testing"
)

func TestMaskAddress(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"alice@example.test", "a***@example.test"},
		{"a@example.test", "***@example.test"},
		{"张@example.test", "***@example.test"},
		{"张三@example.test", "张***@example.test"},
		{"invalid", "***"},
		{"user@", "***"},
	}
	for _, tc := range cases {
		if got := MaskAddress(tc.in); got != tc.want {
			t.Errorf("MaskAddress(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatPlainTextRejectsHeaderInjection(t *testing.T) {
	if _, _, _, err := FormatPlainText("no-reply@example.test", "user@example.test", "Title\r\nBcc: evil@example.test", "body\r\n"); !errors.Is(err, ErrInvalidHeader) {
		t.Fatalf("got %v, want ErrInvalidHeader", err)
	}
	safeSubject := SanitizeHeaderText("紧急\r\nBcc: evil@example.test\nX-Injected: yes")
	from, to, raw, err := FormatPlainText("Aster <no-reply@example.test>", "user@example.test", safeSubject, "您好\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if from != "no-reply@example.test" || to != "user@example.test" {
		t.Fatalf("envelope = (%q, %q)", from, to)
	}
	head, _, ok := strings.Cut(string(raw), "\r\n\r\n")
	if !ok {
		t.Fatalf("missing header/body separator in %q", string(raw))
	}
	if strings.Contains(head, "Bcc:") || strings.Contains(head, "X-Injected:") {
		t.Fatalf("header injection occurred: %q", head)
	}
}
