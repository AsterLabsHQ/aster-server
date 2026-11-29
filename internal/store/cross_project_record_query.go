package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"time"
	"unicode/utf8"
)

const MaxCrossRecordProjects = 10

type CrossProjectRecordQueryInput struct {
	Projects []CrossRecordProjectQuery `json:"projects"`
	Limit    int                       `json:"limit,omitempty"`
	Cursor   string                    `json:"cursor,omitempty"`
}

type CrossRecordProjectQuery struct {
	ProjectID string           `json:"projectId"`
	Query     RecordQueryInput `json:"query,omitempty"`
}

type CrossProjectRecordQueryItem struct {
	ProjectID string `json:"projectId"`
	RecordQueryItem
}

type CrossRecordProjectRevision struct {
	ProjectID      string `json:"projectId"`
	ConfigRevision int64  `json:"configRevision"`
}

type CrossProjectRecordQueryPage struct {
	Items            []CrossProjectRecordQueryItem `json:"items"`
	ProjectRevisions []CrossRecordProjectRevision  `json:"projectRevisions"`
	NextCursor       string                        `json:"nextCursor,omitempty"`
}

type crossProjectRecordCursor struct {
	Version   int       `json:"v"`
	Scope     string    `json:"scope"`
	Config    string    `json:"config"`
	Directory string    `json:"directory"`
	ProjectID string    `json:"projectId"`
	RecordID  string    `json:"id"`
	CreatedAt time.Time `json:"at"`
}

func (s *Store) QueryRecordsAcrossProjects(ctx context.Context, actor Principal, input CrossProjectRecordQueryInput) (CrossProjectRecordQueryPage, error) {
	if err := normalizeCrossProjectRecordQuery(&input); err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	defer tx.Rollback()

	type projectQuery struct {
		access  recordAccess
		canEdit bool
		plan    projectRecordQuery
	}
	projects := make([]projectQuery, len(input.Projects))
	page := CrossProjectRecordQueryPage{
		Items:            make([]CrossProjectRecordQueryItem, 0, input.Limit),
		ProjectRevisions: make([]CrossRecordProjectRevision, len(input.Projects)),
	}
	// Authorize the entire explicit scope before resolving any project-local field definitions.
	for i, project := range input.Projects {
		revision, canEdit, err := authorizeRecordForm(ctx, tx, actor, project.ProjectID, false)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		access, err := loadRecordAccess(ctx, tx, actor, project.ProjectID)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		page.ProjectRevisions[i] = CrossRecordProjectRevision{ProjectID: project.ProjectID, ConfigRevision: revision}
		projects[i] = projectQuery{access: access, canEdit: canEdit}
	}

	scope, err := crossProjectRecordQueryFingerprint(actor, input.Projects)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	position, err := decodeCrossProjectRecordCursor(input, scope)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	rawConfig, err := json.Marshal(page.ProjectRevisions)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	config := recordQueryChecksum(rawConfig)
	if position.RecordID != "" && position.Config != config {
		return CrossProjectRecordQueryPage{}, conflict("stale_query_cursor", "项目配置已更新，从查询首屏重新加载")
	}
	directoryRevisions := make([]*int64, len(projects))
	for i, project := range input.Projects {
		plan, err := prepareProjectRecordQuery(ctx, projects[i].access, project.Query)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		projects[i].plan = plan
		directoryRevisions[i] = plan.query.businessLineDirectoryRevision
	}
	rawDirectory, err := json.Marshal(directoryRevisions)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	directory := recordQueryChecksum(rawDirectory)
	if position.RecordID != "" && position.Directory != directory {
		return CrossProjectRecordQueryPage{}, conflict("stale_query_cursor", "业务线目录已更新，从查询首屏重新加载")
	}

	more := false
	for i, project := range input.Projects {
		plan := projects[i].plan
		if position.RecordID != "" {
			plan.query.addCrossProjectRecordPosition(project.ProjectID, position)
		}
		local := project.Query
		local.Limit = input.Limit
		result, err := plan.page(ctx, local, scope, page.ProjectRevisions[i].ConfigRevision, projects[i].canEdit)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		for _, item := range result.Items {
			page.Items = append(page.Items, CrossProjectRecordQueryItem{ProjectID: project.ProjectID, RecordQueryItem: item})
		}
		more = more || result.NextCursor != ""
	}
	slices.SortFunc(page.Items, compareCrossProjectRecords)
	if len(page.Items) > input.Limit {
		page.Items = page.Items[:input.Limit]
		more = true
	}
	if more {
		last := page.Items[len(page.Items)-1]
		raw, err := json.Marshal(crossProjectRecordCursor{
			Version: 1, Scope: scope, Config: config, Directory: directory,
			ProjectID: last.ProjectID, RecordID: last.ID, CreatedAt: last.CreatedAt,
		})
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, tx.Commit()
}

func normalizeCrossProjectRecordQuery(input *CrossProjectRecordQueryInput) error {
	if len(input.Projects) == 0 || len(input.Projects) > MaxCrossRecordProjects {
		return invalid("invalid_cross_project_record_query", "请选择 1 至 10 个项目")
	}
	input.Projects = slices.Clone(input.Projects)
	slices.SortFunc(input.Projects, func(a, b CrossRecordProjectQuery) int { return cmp.Compare(a.ProjectID, b.ProjectID) })
	for i := range input.Projects {
		project := &input.Projects[i]
		if !configIdentifier.MatchString(project.ProjectID) || (i > 0 && input.Projects[i-1].ProjectID == project.ProjectID) {
			return invalid("invalid_cross_project_record_query", "项目标识须有效且不能重复")
		}
		query := &project.Query
		if query.Limit != 0 || query.Cursor != "" || query.Sort != "" || query.FormulaSort != nil || query.ViewID != "" {
			return invalid("invalid_cross_project_record_query", "跨项目查询统一使用创建时间倒序和查询级分页")
		}
		if err := normalizeRecordQuery(query); err != nil {
			return err
		}
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return invalid("invalid_cross_project_record_query", "每页须查询 1 至 100 条工作项")
	}
	return nil
}

func crossProjectRecordQueryFingerprint(actor Principal, projects []CrossRecordProjectQuery) (string, error) {
	raw, err := json.Marshal(struct {
		Identity [4]string
		Projects []CrossRecordProjectQuery
	}{[4]string{actor.TenantID, actor.MemberID, actor.AppID, actor.InstallationID}, projects})
	return recordQueryChecksum(raw), err
}

func decodeCrossProjectRecordCursor(input CrossProjectRecordQueryInput, scope string) (crossProjectRecordCursor, error) {
	if input.Cursor == "" {
		return crossProjectRecordCursor{}, nil
	}
	badCursor := invalid("invalid_cursor", "跨项目工作项查询分页标识无效或不属于此查询")
	if len(input.Cursor) > 4096 {
		return crossProjectRecordCursor{}, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	if err != nil || !utf8.Valid(raw) {
		return crossProjectRecordCursor{}, badCursor
	}
	var position crossProjectRecordCursor
	if json.Unmarshal(raw, &position) != nil || position.Version != 1 || position.Scope != scope || position.Config == "" || position.Directory == "" ||
		!ValidWorkItemID(position.RecordID) || position.CreatedAt.IsZero() ||
		!slices.ContainsFunc(input.Projects, func(project CrossRecordProjectQuery) bool { return project.ProjectID == position.ProjectID }) {
		return crossProjectRecordCursor{}, badCursor
	}
	return position, nil
}

func (query *recordQueryStatement) addCrossProjectRecordPosition(projectID string, position crossProjectRecordCursor) {
	// UUIDs and scope identifiers have a stable byte order. Across two projects an exact UUID/time tie is
	// resolved by the project ID. Each SQL branch needs only its project-local pair as a bound.
	comparison := " < "
	if projectID < position.ProjectID {
		comparison = " <= "
	}
	query.predicates = append(query.predicates, "(r.created_at, r.id)"+comparison+
		"("+query.bind(position.CreatedAt)+"::timestamptz, "+query.bind(position.RecordID)+"::uuid)")
}

func compareCrossProjectRecords(a, b CrossProjectRecordQueryItem) int {
	if diff := b.CreatedAt.Compare(a.CreatedAt); diff != 0 {
		return diff
	}
	if diff := cmp.Compare(b.ID, a.ID); diff != 0 {
		return diff
	}
	return cmp.Compare(b.ProjectID, a.ProjectID)
}
