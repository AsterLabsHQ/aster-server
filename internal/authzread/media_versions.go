package authzread

import (
	"context"
	"database/sql"
	"net/url"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/media"
)

// CurrentMediaVersions reads one page in the caller's authorized project
// snapshot. Resolve the record pointer first, then the latest attempt of that
// version. A ready preview from an older version is never a fallback.
func CurrentMediaVersions(ctx context.Context, tx *sql.Tx, subject authz.Subject, project string, admin bool, ids []string) (map[string]*configmodel.MediaVersions, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	member := ""
	if subject.Kind() == authz.Member {
		member = subject.MemberID()
	} else if subject.Kind() != authz.Installation {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id,v.id,v.version_no,run.id,run.state,
		COALESCE(run.failure_code,''),COALESCE(run.manifest->>'kind','')
		FROM records r
		JOIN entity_types t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.type_id)
		JOIN field_defs f ON (f.tenant_id,f.project_id,f.type_id)=(t.tenant_id,t.project_id,t.id)
		JOIN record_versions v ON (v.tenant_id,v.project_id,v.record_id,v.version_no)=
			(r.tenant_id,r.project_id,r.id,r.media_version_no)
		JOIN LATERAL (
			SELECT m.id,m.state,m.failure_code,m.manifest FROM media_runs m
			WHERE (m.tenant_id,m.project_id,m.file_id,m.recipe)=(v.tenant_id,v.project_id,v.file_id,$6)
			ORDER BY m.generation DESC LIMIT 1
		) run ON true
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=ANY($3::uuid[]) AND r.media_version_no>0
			AND t.versioned_media AND f.id='sys_media_versions' AND f.kind='media_versions'
			AND ($4::text<>'' OR (project_public_field_allows(f.read_role_ids,f.read_group_ids)
				AND `+authzsql.PublicAudience(authzsql.Table("r"), authzsql.Table("t"))+`))
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
			AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("f"), authzsql.Param(4), authzsql.Param(5)),
		subject.TenantID(), project, ids, member, admin, media.Recipe)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]*configmodel.MediaVersions)
	for rows.Next() {
		var kind string
		c := configmodel.CurrentMediaVersion{Kind: "record_version"}
		if err := rows.Scan(&c.RecordID, &c.VersionID, &c.VersionNo, &c.RunID, &c.State, &c.FailureCode, &kind); err != nil {
			return nil, err
		}
		if c.State == "ready" {
			if name := thumbnailOutput(kind); name != "" {
				c.Thumbnail = &configmodel.MediaThumbnail{
					Path: "/open/v1/projects/" + url.PathEscape(project) + "/records/" + c.RecordID + "/versions/" + c.VersionID + ":preview",
					Name: name, RunID: c.RunID,
				}
			}
		}
		result[c.RecordID] = &configmodel.MediaVersions{Current: c}
	}
	return result, rows.Err()
}

func thumbnailOutput(kind string) string {
	switch kind {
	case "image":
		return "thumb.png"
	case "video":
		return "cover.png"
	case "pdf":
		return "page.png"
	default:
		return ""
	}
}
