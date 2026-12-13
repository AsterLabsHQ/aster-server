package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// resolveMaster reads the raw Distribution GET response. Only an explicit
// "missing" result permits a build with no previous digest.
func resolveMaster(status string, body io.Reader, out io.Writer) error {
	code, err := strconv.Atoi(status)
	if err != nil || len(status) != 3 {
		return errors.New("invalid registry status")
	}
	if code != 404 && (code < 200 || code >= 300) {
		return fmt.Errorf("master manifest: HTTP %d", code)
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if code != 404 {
		if len(raw) == 0 {
			return errors.New("empty master manifest")
		}
		_, err = fmt.Fprintf(out, "sha256:%x\n", sha256.Sum256(raw))
		return err
	}

	var failures []json.RawMessage
	if !decodeRegistryField(raw, "errors", &failures) || len(failures) == 0 {
		return errors.New("expected a single registry object with nonempty errors")
	}
	for _, item := range failures {
		var reason string
		if !decodeRegistryField(item, "code", &reason) || (reason != "MANIFEST_UNKNOWN" && reason != "NAME_UNKNOWN") {
			return errors.New("registry did not confirm missing master")
		}
	}
	_, err = fmt.Fprintln(out, "missing")
	return err
}

// decodeRegistryField requires exactly one object and one occurrence of key.
// Decoding into a map would let a later value hide an earlier registry error.
func decodeRegistryField(raw []byte, key string, dst any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	found := false
	var ignored json.RawMessage
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return false
		}
		if name == key {
			if found || dec.Decode(dst) != nil {
				return false
			}
			found = true
		} else if dec.Decode(&ignored) != nil {
			return false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return found && err == io.EOF
}
