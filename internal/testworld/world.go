// Package testworld compares what the same reader can observe before and after
// changing data outside that reader's authority.
package testworld

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
)

type Response struct {
	Status      int
	ContentType string
	Headers     map[string]string
	Body        []byte
}

// Fetch uses the actual cursor returned by the previous response in this world.
type Fetch func(cursor string) (Response, error)

type Pagination struct {
	// CursorField and MoreField are dot-separated JSON paths. Array indexes
	// are allowed, for example "groups.0.nextCursor".
	CursorField string
	MoreField   string
	Opaque      bool
	CursorShape func(string) error
}

type Query struct {
	Fetch         Fetch
	Pagination    Pagination
	InitialCursor string
}

const maxPages = 100

// Capture takes every page. Feeds that return a cursor on the last page
// are also probed once with that cursor.
func Capture(query Query) ([]Response, error) {
	if query.Fetch == nil {
		return nil, errors.New("missing world request")
	}
	if query.Pagination.CursorField == "" && (query.Pagination.MoreField != "" || query.Pagination.Opaque || query.Pagination.CursorShape != nil) {
		return nil, errors.New("pagination options require a cursor field")
	}
	var pages []Response
	cursor := query.InitialCursor
	var terminal bool
	seen := map[string]struct{}{cursor: {}}
	for len(pages) < maxPages {
		response, err := query.Fetch(cursor)
		if err != nil {
			return nil, fmt.Errorf("fetch page %d: %w", len(pages)+1, err)
		}
		response.Body = bytes.Clone(response.Body)
		response.Headers = maps.Clone(response.Headers)
		projection, next, more, err := projectResponse(response, query.Pagination)
		if err != nil {
			return nil, fmt.Errorf("observe page %d: %w", len(pages)+1, err)
		}
		pages = append(pages, projection)
		if terminal || next == "" || response.Status < 200 || response.Status >= 300 {
			return pages, nil
		}
		terminal = !more
		if !terminal {
			if _, exists := seen[next]; exists {
				return nil, errors.New("continuation cursor did not advance")
			}
			seen[next] = struct{}{}
		}
		cursor = next
	}
	return nil, fmt.Errorf("pagination did not finish in %d requests", maxPages)
}

var requestIDFormat = regexp.MustCompile(`^[a-f0-9]{32}$`)

func projectResponse(response Response, pagination Pagination) (Response, string, bool, error) {
	if response.Status >= 400 && strings.Contains(response.ContentType, "json") {
		rawID, err := responseJSONPath(response.Body, "requestId")
		if err != nil {
			return Response{}, "", false, err
		}
		if len(rawID) > 0 {
			var requestID string
			if err := json.Unmarshal(rawID, &requestID); err != nil || !requestIDFormat.MatchString(requestID) {
				return Response{}, "", false, errors.New("invalid response request ID")
			}
			response.Body, err = replaceJSONValue(response.Body, rawID, "<request-id>")
			if err != nil {
				return Response{}, "", false, err
			}
		}
		return response, "", false, nil
	}
	if pagination.CursorField == "" || response.Status < 200 || response.Status >= 300 {
		return response, "", false, nil
	}
	rawCursor, err := responseJSONPath(response.Body, pagination.CursorField)
	if err != nil {
		return Response{}, "", false, err
	}
	var cursor string
	if len(rawCursor) > 0 && (json.Unmarshal(rawCursor, &cursor) != nil || bytes.Equal(rawCursor, []byte("null"))) {
		return Response{}, "", false, errors.New("response cursor is not a string")
	}
	more := cursor != ""
	if pagination.MoreField != "" {
		rawMore, err := responseJSONPath(response.Body, pagination.MoreField)
		if err != nil || len(rawMore) == 0 || bytes.Equal(rawMore, []byte("null")) || json.Unmarshal(rawMore, &more) != nil {
			return Response{}, "", false, errors.New("response has no valid continuation flag")
		}
		if more && cursor == "" {
			return Response{}, "", false, errors.New("continuation flag has no cursor")
		}
	}
	if pagination.Opaque && cursor != "" {
		if pagination.CursorShape != nil {
			if err := pagination.CursorShape(cursor); err != nil {
				return Response{}, "", false, err
			}
		}
		wire, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
		if err != nil || len(wire) == 0 || base64.RawURLEncoding.EncodeToString(wire) != cursor {
			return Response{}, "", false, errors.New("cursor is not canonical base64url")
		}
		shape := fmt.Sprintf("<opaque-cursor version=%d bytes=%d>", wire[0], len(wire))
		response.Body, err = replaceJSONValue(response.Body, rawCursor, shape)
		if err != nil {
			return Response{}, "", false, err
		}
	}
	return response, cursor, more, nil
}

func responseJSONPath(body []byte, path string) (json.RawMessage, error) {
	raw := json.RawMessage(body)
	for _, segment := range strings.Split(path, ".") {
		if len(raw) == 0 {
			break
		}
		if raw[0] == '[' {
			var array []json.RawMessage
			if err := json.Unmarshal(raw, &array); err != nil {
				return nil, err
			}
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 {
				return nil, fmt.Errorf("invalid array index in response path %q", path)
			}
			if index >= len(array) {
				return nil, nil
			}
			raw = array[index]
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, err
		}
		raw = object[segment]
	}
	return raw, nil
}

func replaceJSONValue(body, raw []byte, replacement string) ([]byte, error) {
	if bytes.Count(body, raw) != 1 {
		return nil, errors.New("volatile response field does not have a unique location")
	}
	return bytes.Replace(body, raw, []byte(strconv.Quote(replacement)), 1), nil
}

// Equal compares response shape, exact deterministic bytes, and all selected
// transport headers on every captured page.
func Equal(before, after []Response) error {
	if len(before) != len(after) {
		return fmt.Errorf("page count differs: %d and %d", len(before), len(after))
	}
	for i, left := range before {
		right := after[i]
		if left.Status != right.Status {
			return fmt.Errorf("page %d status differs: %d and %d", i+1, left.Status, right.Status)
		}
		if left.ContentType != right.ContentType || !maps.Equal(left.Headers, right.Headers) {
			return fmt.Errorf("page %d headers differ", i+1)
		}
		if !bytes.Equal(left.Body, right.Body) {
			return fmt.Errorf("page %d response body differs", i+1)
		}
	}
	return nil
}
