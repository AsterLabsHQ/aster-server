package importexport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"ones.local/backend/internal/platform/errs"
)

const RecordImportSourceMedia = "media_manifest"

// MediaManifest supplies import cells, not object keys or URLs. Segment numbers
// start at one and count directories only, from the root of this upload.
type MediaManifest struct {
	TypeID            string           `json:"typeId"`
	PathFieldID       string           `json:"pathFieldId,omitempty"`
	IgnoreDirectories bool             `json:"ignoreDirectories,omitempty"`
	SegmentMappings   []SegmentMapping `json:"segmentMappings,omitempty"`
	Rows              []ManifestRow    `json:"rows"`
}

type SegmentMapping struct {
	Segment int    `json:"segment"`
	FieldID string `json:"fieldId"`
}

type ManifestRow struct {
	RelativePath string            `json:"relativePath"`
	UploadID     string            `json:"uploadId"`
	Description  string            `json:"description,omitempty"`
	Values       map[string]string `json:"values,omitempty"`
}

func invalidManifest(row int, reason string) error {
	if row != 0 {
		reason = fmt.Sprintf("清单第 %d 行：%s", row, reason)
	}
	return errs.Unprocessable("invalid_media_manifest", reason)
}

func manifestPath(raw string) (string, bool) {
	s := norm.NFC.String(strings.ReplaceAll(raw, "\\", "/"))
	if !utf8.ValidString(s) || len(s) > 4096 || strings.Contains(s, ":") || strings.ContainsFunc(s, unicode.IsControl) {
		return "", false
	}
	for part := range strings.SplitSeq(s, "/") {
		switch strings.TrimSpace(part) {
		case "", ".", "..":
			return "", false
		}
	}
	return s, true
}

func (m MediaManifest) compile(schema recordImportSchemaContext) ([]RecordImportColumn, []stagedImportRow, error) {
	if len(m.Rows) == 0 || len(m.Rows) > MaxRecordImportRows {
		return nil, nil, invalidManifest(0, "每次需要提交 1 至 5000 行")
	}
	if m.IgnoreDirectories && (m.PathFieldID != "" || len(m.SegmentMappings) > 0) {
		return nil, nil, invalidManifest(0, "不能同时忽略目录和设置目录映射")
	}
	mapped := map[string]bool{}
	if m.PathFieldID != "" {
		t := schema.byID[m.PathFieldID]
		if !t.Writable || t.Category != "field" || t.FieldKind != "text" {
			return nil, nil, invalidManifest(0, "路径须映射到可写文本字段")
		}
		mapped[m.PathFieldID] = true
	}
	for _, spec := range m.SegmentMappings {
		t := schema.byID[spec.FieldID]
		if !t.Writable || t.Category != "field" || mapped[spec.FieldID] || spec.Segment < 1 || spec.Segment > 2048 {
			return nil, nil, invalidManifest(0, "目录段映射无效或字段重复")
		}
		mapped[spec.FieldID] = true
	}
	headers := maps.Clone(mapped)
	seenPath, seenID := map[string]bool{}, map[string]bool{}
	rows := make([]stagedImportRow, len(m.Rows))
	for i, item := range m.Rows {
		name, ok := manifestPath(item.RelativePath)
		id := item.UploadID
		if !ok || seenPath[name] || seenID[id] || !ValidWorkItemID(id) || !utf8.ValidString(item.Description) || strings.ContainsRune(item.Description, 0) || utf8.RuneCountInString(item.Description) > 4096 {
			return nil, nil, invalidManifest(i+1, "相对路径、上传标识或说明无效，或路径、上传标识重复")
		}
		seenPath[name], seenID[id] = true, true
		if strings.Contains(name, "/") && !m.IgnoreDirectories && len(mapped) == 0 {
			return nil, nil, invalidManifest(i+1, "请映射来源目录或显式忽略目录")
		}
		for k, v := range item.Values {
			if k == "" || k != strings.TrimSpace(k) || len(k) > 256 || strings.ContainsFunc(k, unicode.IsControl) || k == importColTitle || k == "sys_media_versions" || mapped[k] || strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
				return nil, nil, invalidManifest(i+1, "字段标识或单元格无效，或与自动映射重复")
			}
			headers[k] = true
		}
		if len(headers) >= MaxRecordImportColumns {
			return nil, nil, invalidManifest(i+1, "映射列超过 200 列")
		}
		rows[i] = stagedImportRow{RowNumber: i + 1, RowIndex: i + 1, UploadID: id, RelativePath: name, Description: &m.Rows[i].Description}
	}
	keys := append([]string{importColTitle}, slices.Sorted(maps.Keys(headers))...)
	_, _, cols := matchRecordImportHeaders(schema, keys, nil)
	cellBudget := MaxRecordImportBytes
	for i, r := range rows {
		parts := strings.Split(r.RelativePath, "/")
		dirs := parts[:len(parts)-1]
		values := map[string]string{importColTitle: path.Base(r.RelativePath)}
		if m.PathFieldID != "" {
			values[m.PathFieldID] = strings.Join(dirs, "/")
		}
		for _, spec := range m.SegmentMappings {
			if spec.Segment <= len(dirs) {
				values[spec.FieldID] = dirs[spec.Segment-1]
			}
		}
		if len(dirs) > 0 && !m.IgnoreDirectories && len(values) == 1 {
			return nil, nil, invalidManifest(i+1, "目录段映射未覆盖此路径")
		}
		maps.Copy(values, m.Rows[i].Values)
		cells := make([]string, len(keys))
		for j, k := range keys {
			cells[j] = values[k]
			cellBudget -= len(cells[j])
			if cellBudget < 0 {
				return nil, nil, importFileTooLargeError()
			}
		}
		rows[i].RawCells = cells
	}
	return cols, rows, nil
}

// Check the authenticated owner and the exact editor grant at each boundary.
// The actual claim still runs under the creation savepoint in the worker.
const claimableUpload = `u.state='verified' AND u.charge='reserved' AND u.expires_at>clock_timestamp()
    AND (u.member_id=NULLIF($4,'') OR (u.installation_id=NULLIF($5,'') AND EXISTS (
        SELECT 1 FROM application_project_grants g WHERE (g.tenant_id,g.project_id,g.installation_id,g.authorization_id)
            =(u.tenant_id,u.project_id,u.installation_id,u.authorization_id) AND g.role='editor')))`

func checkUploads(ctx context.Context, tx *sql.Tx, actor Actor, project string, staged []stagedImportRow) error {
	ids := make([]string, len(staged))
	for i, r := range staged {
		ids[i] = r.UploadID
	}
	rows, err := tx.QueryContext(ctx, `SELECT u.id,u.original_name FROM file_uploads u
        WHERE (u.tenant_id,u.project_id)=($1,$2) AND u.id=ANY($3::uuid[]) AND `+claimableUpload,
		actor.TenantID(), project, ids, actor.MemberID(), actor.InstallationID())
	if err != nil {
		return err
	}
	defer rows.Close()
	found := make(map[string]string, len(ids))
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		found[id] = norm.NFC.String(name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range staged {
		if found[r.UploadID] != path.Base(r.RelativePath) {
			return invalidManifest(r.RowNumber, "上传不可用或文件名不匹配")
		}
	}
	return nil
}

type manifestState struct {
	invalid map[int]bool
	digest  string
}

// Hash the effective mapping (ordered raw cells + column targets), normalized
// paths, link inputs, file identities, contents and description. Upload state
// is checked separately so a stale invalid row cannot block other valid rows.
func inspectManifest(ctx context.Context, tx *sql.Tx, actor Actor, session RecordImportSession, applying bool) (manifestState, error) {
	if session.SourceFormat != RecordImportSourceMedia {
		return manifestState{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.row_number,COALESCE(r.preview_valid,false), COALESCE((`+claimableUpload+`),false),
        sha256(convert_to(jsonb_build_array(r.row_number,r.raw_cells,r.relative_path,r.version_description,
            r.media_upload_id,encode(u.sha256,'hex'),u.size_bytes,u.authorization_id)::text,'UTF8'))
        FROM record_import_rows r LEFT JOIN file_uploads u
            ON (u.tenant_id,u.project_id,u.id)=(r.tenant_id,r.project_id,r.media_upload_id)
        WHERE (r.tenant_id,r.project_id,r.import_id)=($1,$2,$3) ORDER BY r.row_index`,
		actor.TenantID(), session.ProjectID, session.ID, actor.MemberID(), actor.InstallationID())
	if err != nil {
		return manifestState{}, err
	}
	defer rows.Close()
	state := manifestState{invalid: map[int]bool{}}
	h := sha256.New()
	for rows.Next() {
		var row int
		var valid, ready bool
		var sum []byte
		if err := rows.Scan(&row, &valid, &ready, &sum); err != nil {
			return manifestState{}, err
		}
		if !ready {
			if applying && valid {
				return manifestState{}, staleRecordImportPreview()
			}
			state.invalid[row] = true
		}
		h.Write(sum)
	}
	state.digest = hex.EncodeToString(h.Sum(nil))
	return state, rows.Err()
}
