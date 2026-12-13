package main

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestResolveMaster(t *testing.T) {
	const missing = `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`
	const denied = `{"errors":[{"code":"DENIED"}]}`
	const absent = "missing\n"
	const emptyObjectDigest = "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a\n"
	for _, tc := range []struct {
		name, status, body, want string
	}{
		{"success", "200", "{}", emptyObjectDigest},
		{"other success", "299", "{}", emptyObjectDigest},
		{"empty body", "204", "", ""},
		{"missing manifest", "404", missing, absent},
		{"missing repository", "404", `{"errors":[{"code":"NAME_UNKNOWN"}]}`, absent},
		{"all missing", "404", `{"errors":[{"code":"NAME_UNKNOWN"},{"code":"MANIFEST_UNKNOWN"}]}`, absent},
		{"multiple objects", "404", denied + "\n" + missing, ""},
		{"multiple missing", "404", missing + missing, ""},
		{"mixed codes", "404", `{"errors":[{"code":"DENIED"},{"code":"NAME_UNKNOWN"}]}`, ""},
		{"duplicate errors", "404", `{"errors":[{"code":"DENIED"}],"errors":[{"code":"NAME_UNKNOWN"}]}`, ""},
		{"duplicate code", "404", `{"errors":[{"code":"DENIED","code":"MANIFEST_UNKNOWN"}]}`, ""},
		{"duplicate missing errors", "404", `{"errors":[{"code":"NAME_UNKNOWN"}],"errors":[{"code":"NAME_UNKNOWN"}]}`, ""},
		{"duplicate missing code", "404", `{"errors":[{"code":"NAME_UNKNOWN","code":"MANIFEST_UNKNOWN"}]}`, ""},
		{"nested metadata", "404", `{"errors":[{"detail":{"code":"other"},"code":"NAME_UNKNOWN"}],"meta":{"errors":[]}}`, absent},
		{"no errors", "404", "{}", ""},
		{"empty errors", "404", `{"errors":[]}`, ""},
		{"wrong errors type", "404", `{"errors":{"code":"NAME_UNKNOWN"}}`, ""},
		{"missing code", "404", `{"errors":[{}]}`, ""},
		{"non-object", "404", "[" + missing + "]", ""},
		{"null", "404", "null", ""},
		{"invalid JSON", "404", "{", ""},
		{"unauthorized", "401", missing, ""},
		{"forbidden", "403", missing, ""},
		{"redirect", "302", missing, ""},
		{"server error", "500", missing, ""},
		{"unavailable", "503", missing, ""},
		{"no response", "000", missing, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := resolveMaster(tc.status, strings.NewReader(tc.body), &out)
			if (err != nil) != (tc.want == "") || out.String() != tc.want {
				t.Fatalf("output %q, error %v, want %q", out.String(), err, tc.want)
			}
		})
	}
	if err := resolveMaster("200", iotest.ErrReader(io.ErrUnexpectedEOF), io.Discard); err == nil {
		t.Fatal("accepted interrupted body")
	}
}
