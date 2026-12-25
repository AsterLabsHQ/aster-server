package workitem

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type crossProjectRecordAccess struct {
	access   readAccess
	revision int64
}

type crossProjectRecordCursor struct {
	Version      int       `json:"v"`
	Scope        string    `json:"scope"`
	Config       string    `json:"config"`
	Directory    string    `json:"directory"`
	ProjectID    string    `json:"projectId"`
	RecordID     string    `json:"id"`
	CreatedAt    time.Time `json:"at"`
	SortRevision string    `json:"sr,omitempty"`
}

type crossProjectRecordSource struct {
	project workitemquery.CrossRecordProjectQuery
	input   workitemquery.RecordQueryInput
	plan    projectRecordQuery
}

// QueryRecordsAcrossProjects executes a cross-project work-item query across
// explicitly named projects with optional shared criteria, type/field/option
// mappings, and scalar field sorting.
func (s *Service) QueryRecordsAcrossProjects(ctx context.Context, caller workitemquery.Caller, input workitemquery.CrossProjectRecordQueryInput) (workitemquery.CrossProjectRecordQueryPage, error) {
	if s == nil || s.tx == nil {
		return workitemquery.CrossProjectRecordQueryPage{}, platformdb.ErrNilDB
	}
	if err := normalizeCrossProjectRecordQuery(&input); err != nil {
		return workitemquery.CrossProjectRecordQueryPage{}, err
	}
	var page workitemquery.CrossProjectRecordQueryPage
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		projects, err := authorizeCrossProjectRecordSources(ctx, tx, caller, input.Projects)
		if err != nil {
			return err
		}
		page = workitemquery.CrossProjectRecordQueryPage{
			Items:            make([]workitemquery.CrossProjectRecordQueryItem, 0, input.Limit),
			ProjectRevisions: make([]workitemquery.CrossRecordProjectRevision, len(input.Projects)),
		}
		for i, project := range input.Projects {
			page.ProjectRevisions[i] = workitemquery.CrossRecordProjectRevision{ProjectID: project.ProjectID, ConfigRevision: projects[i].revision}
		}

		scope, err := crossProjectRecordQueryFingerprint(caller.Subject, input)
		if err != nil {
			return err
		}
		position, err := decodeCrossProjectRecordCursor(input, scope)
		if err != nil {
			return err
		}
		rawConfig, err := json.Marshal(page.ProjectRevisions)
		if err != nil {
			return err
		}
		config := recordQueryChecksum(rawConfig)
		if position.RecordID != "" && position.Config != config {
			return errs.Conflict("stale_query_cursor", "项目配置已更新，从查询首屏重新加载")
		}

		sources := make([]crossProjectRecordSource, 0, len(projects))
		directoryRevisions := make([]*int64, 0, len(projects))
		for i, project := range input.Projects {
			for _, local := range crossProjectRecordSourceQueries(project) {
				plan, err := prepareProjectRecordQuery(ctx, projects[i].access, local, false, false)
				if err != nil {
					return err
				}
				if err := plan.addCrossProjectSharedCriteria(input.Shared, project); err != nil {
					return err
				}
				sources = append(sources, crossProjectRecordSource{project: project, input: local, plan: plan})
				directoryRevisions = append(directoryRevisions, plan.businessLineDirectoryRevision)
			}
		}
		rawDirectory, err := json.Marshal(directoryRevisions)
		if err != nil {
			return err
		}
		directory := recordQueryChecksum(rawDirectory)
		if position.RecordID != "" && position.Directory != directory {
			return errs.Conflict("stale_query_cursor", "业务线目录已更新，从查询首屏重新加载")
		}

		if input.Sort != nil {
			page, err = crossProjectRecordSortedPage(ctx, input, page, position, sources, scope, config, directory)
		} else {
			page, err = crossProjectRecordCreatedPage(ctx, input.Limit, page, position, sources, scope, config, directory)
		}
		if err != nil {
			return err
		}
		if len(page.Items) == 0 {
			return nil
		}

		admins := make(map[string]bool, len(projects))
		for _, project := range projects {
			admins[project.access.projectID] = project.access.admin
		}
		scopes := make([]recordHierarchyScope, len(page.Items))
		targets := make([]workItemRevisionTarget, len(page.Items))
		for i, item := range page.Items {
			admin := admins[item.ProjectID]
			scopes[i] = recordHierarchyScope{projectID: item.ProjectID, recordID: item.ID, admin: admin}
			targets[i] = workItemRevisionTarget{workItemRevisionKey{item.ProjectID, item.ID}, admin}
		}
		revisions, err := loadWorkItemRevisionScope(ctx, tx, caller.Subject, targets)
		if err != nil {
			return err
		}
		hierarchy, err := loadRecordHierarchySummaries(ctx, tx, caller.Subject, scopes)
		if err != nil {
			return err
		}
		for i, summary := range hierarchy {
			item := &page.Items[i]
			item.Parent, item.ChildCount = summary.parent, &summary.childCount
			item.SprintID = summary.SprintID
			item.Schedule, item.Termination, item.Freeze = summary.Schedule, summary.Termination, summary.Freeze
			item.StatusName, item.StatusCategory, item.StatusColor = summary.StatusName, summary.StatusCategory, summary.StatusColor
			if summary.Termination != nil || summary.Freeze != nil {
				item.CanEdit = false
			}
			item.WorkItemRevision = revisions[workItemRevisionKey{item.ProjectID, item.ID}]
			if item.WorkItemRevision == "" {
				return invisibleRecord()
			}
		}
		return nil
	})
	if err != nil {
		return workitemquery.CrossProjectRecordQueryPage{}, err
	}
	return page, nil
}

func authorizeCrossProjectRecordSources(ctx context.Context, tx *sql.Tx, caller workitemquery.Caller, projects []workitemquery.CrossRecordProjectQuery) ([]crossProjectRecordAccess, error) {
	subject := caller.Subject
	if subject.Kind() == 0 {
		if caller.InstallationTokenDigest != [32]byte{} {
			return nil, invalidApplicationToken()
		}
		return nil, projectNotFound()
	}
	projectIDs := make([]string, len(projects))
	for i, project := range projects {
		projectIDs[i] = project.ProjectID
	}
	var (
		rows          *sql.Rows
		err           error
		canWriteScope bool
		application   = subject.Kind() == authz.Installation
	)
	if application {
		scopes, err := liveApplicationScopes(ctx, tx, caller)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(scopes, workitemquery.ScopeWorkItemsRead) {
			return nil, errs.Forbidden("insufficient_scope", "应用访问令牌未获得此权限")
		}
		canWriteScope = slices.Contains(scopes, workitemquery.ScopeWorkItemsWrite)
		rows, err = tx.QueryContext(ctx, `SELECT p.id, COALESCE(p.current_config_revision, 0), grant_row.role
			FROM unnest($3::text[]) WITH ORDINALITY requested(id, position)
			JOIN active_projects p ON (p.tenant_id, p.id) = ($1, requested.id)
			JOIN application_project_grants grant_row
				ON (grant_row.tenant_id, grant_row.project_id, grant_row.installation_id) = (p.tenant_id, p.id, $2)
			ORDER BY requested.position`, subject.TenantID(), subject.InstallationID(), projectIDs)
		if err != nil {
			return nil, err
		}
	} else {
		if subject.Kind() != authz.Member || subject.TenantID() == "" || subject.MemberID() == "" {
			return nil, projectNotFound()
		}
		rows, err = tx.QueryContext(ctx, `SELECT p.id, COALESCE(p.current_config_revision, 0), grant_row.role
			FROM unnest($3::text[]) WITH ORDINALITY requested(id, position)
			JOIN active_projects p ON (p.tenant_id, p.id) = ($1, requested.id)
			JOIN project_members grant_row ON (grant_row.tenant_id, grant_row.project_id, grant_row.member_id) = (p.tenant_id, p.id, $2)
			WHERE `+tenantMemberActiveSQL+`
			ORDER BY requested.position`, subject.TenantID(), subject.MemberID(), projectIDs)
		if err != nil {
			return nil, err
		}
	}
	result, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (crossProjectRecordAccess, error) {
		var projectID, role string
		var revision int64
		if err := row.Scan(&projectID, &revision, &role); err != nil {
			return crossProjectRecordAccess{}, err
		}
		access := newReadAccess(tx, caller, projectID)
		if !application {
			access.admin = role == "admin"
			access.projectEditor = role == "editor"
		}
		access.canEdit = (!application && role != "viewer") || (application && role == "editor" && canWriteScope)
		return crossProjectRecordAccess{access: access, revision: revision}, nil
	})
	if err != nil {
		return nil, err
	}
	if len(result) != len(projects) {
		return nil, projectNotFound()
	}
	return result, nil
}

// Normalization helpers.
func crossProjectRecordSourceQueries(project workitemquery.CrossRecordProjectQuery) []workitemquery.RecordQueryInput {
	if len(project.TypeQueries) == 0 {
		return []workitemquery.RecordQueryInput{project.Query}
	}
	queries := make([]workitemquery.RecordQueryInput, 0, len(project.TypeQueries))
	for _, source := range project.TypeQueries {
		query := source.Query
		query.TypeIDs = []string{source.TypeID}
		queries = append(queries, query)
	}
	return queries
}

func normalizeCrossProjectRecordQuery(input *workitemquery.CrossProjectRecordQueryInput) error {
	if len(input.Projects) == 0 || len(input.Projects) > workitemquery.MaxCrossRecordProjects {
		return errs.Invalid("invalid_cross_project_record_query", "请选择 1 至 200 个项目")
	}
	sharedFieldKeys := make(map[string]bool)
	var sharedTypeKeys []string
	if input.Shared != nil {
		shared, err := normalizeCrossProjectRecordSharedCriteria(*input.Shared)
		if err != nil {
			return err
		}
		input.Shared = &shared
		sharedTypeKeys = shared.TypeKeys
		if shared.Filter != nil {
			collectCrossProjectFilterFields(*shared.Filter, sharedFieldKeys)
		}
	}
	if input.Sort != nil {
		if !input.Sort.Valid() {
			return errs.Invalid("invalid_cross_project_record_query", "跨项目排序须指定有效的字段键、标量字段类型和方向")
		}
		if _, exists := sharedFieldKeys[input.Sort.FieldKey]; !exists {
			sharedFieldKeys[input.Sort.FieldKey] = false
		}
	}
	input.Projects = slices.Clone(input.Projects)
	slices.SortFunc(input.Projects, func(a, b workitemquery.CrossRecordProjectQuery) int { return cmp.Compare(a.ProjectID, b.ProjectID) })
	totalSources := 0
	for i := range input.Projects {
		project := &input.Projects[i]
		if !workitemquery.ConfigIdentifier.MatchString(project.ProjectID) || (i > 0 && input.Projects[i-1].ProjectID == project.ProjectID) {
			return errs.Invalid("invalid_cross_project_record_query", "项目标识须有效且不能重复")
		}
		totalSources += max(1, len(project.TypeQueries))
		if totalSources > workitemquery.MaxCrossProjectRecordSources {
			return errs.Invalid("invalid_cross_project_record_query", "跨项目查询最多支持 200 个数据来源")
		}
		if err := normalizeCrossProjectRecordSourceQueries(project); err != nil {
			return err
		}
		mappings, err := normalizeCrossProjectRecordFieldMappings(project.FieldMappings, sharedFieldKeys)
		if err != nil {
			return err
		}
		project.FieldMappings = mappings
		typeMappings, err := normalizeCrossProjectRecordTypeMappings(project.TypeMappings, sharedTypeKeys)
		if err != nil {
			return err
		}
		project.TypeMappings = typeMappings
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return errs.Invalid("invalid_cross_project_record_query", "每页须查询 1 至 100 条工作项")
	}
	return nil
}

func normalizeCrossProjectRecordSourceQueries(project *workitemquery.CrossRecordProjectQuery) error {
	if len(project.TypeQueries) == 0 {
		project.TypeQueries = nil
		return normalizeCrossProjectRecordSourceQuery(&project.Query)
	}
	if !reflect.ValueOf(project.Query).IsZero() {
		return errs.Invalid("invalid_cross_project_record_query", "同一项目须在项目查询与工作项类型来源中选择一种")
	}
	project.TypeQueries = slices.Clone(project.TypeQueries)
	slices.SortFunc(project.TypeQueries, func(a, b workitemquery.CrossProjectRecordTypeQuery) int { return cmp.Compare(a.TypeID, b.TypeID) })
	for i := range project.TypeQueries {
		source := &project.TypeQueries[i]
		if !workitemquery.ConfigIdentifier.MatchString(source.TypeID) || (i > 0 && project.TypeQueries[i-1].TypeID == source.TypeID) {
			return errs.Invalid("invalid_cross_project_record_query", "项目的工作项类型来源标识须有效且不能重复")
		}
		if source.Query.TypeIDs != nil {
			return errs.Invalid("invalid_cross_project_record_query", "工作项类型来源的查询由来源标识确定类型")
		}
		if err := normalizeCrossProjectRecordSourceQuery(&source.Query); err != nil {
			return err
		}
	}
	return nil
}

func normalizeCrossProjectRecordSourceQuery(query *workitemquery.RecordQueryInput) error {
	if query.Limit != 0 || query.Cursor != "" || query.Sort != "" || query.FormulaSort != nil || len(query.FieldSorts) != 0 ||
		query.IncludeTotal || query.ViewID != "" || len(query.QuickFilterIDs) != 0 {
		return errs.Invalid("invalid_cross_project_record_query", "跨项目查询统一使用创建时间倒序和查询级分页")
	}
	return normalizeRecordQuery(query)
}

func normalizeCrossProjectRecordSharedCriteria(shared workitemquery.CrossProjectRecordSharedCriteria) (workitemquery.CrossProjectRecordSharedCriteria, error) {
	if !validDefinitionIDs(shared.TypeKeys, 80) {
		return workitemquery.CrossProjectRecordSharedCriteria{}, errs.Invalid("invalid_cross_project_record_query", "共享类型键须有效且不重复，最多 80 项")
	}
	var validSearch bool
	shared.Search, validSearch = normalizeRecordQuerySearch(shared.Search)
	if !validSearch {
		return workitemquery.CrossProjectRecordSharedCriteria{}, errs.Invalid("invalid_cross_project_record_query", "共享搜索词最多 200 字")
	}
	if len(shared.TypeKeys) == 0 && shared.Search == "" && shared.Filter == nil {
		return workitemquery.CrossProjectRecordSharedCriteria{}, errs.Invalid("invalid_cross_project_record_query", "共享查询须包含类型键、搜索词或字段筛选条件")
	}
	shared.TypeKeys = slices.Sorted(slices.Values(shared.TypeKeys))
	var err error
	shared.Filter, err = normalizePortableFilter(shared.Filter)
	return shared, err
}

func supportsPortableFieldKind(kind string) bool {
	switch kind {
	case "text", "number", "boolean", "select", "multi_select", "date", "date_range", "percentage", "url", "tags":
		return true
	default:
		return false
	}
}

func normalizePortableFilter(filter *workitemquery.PortableFilter) (*workitemquery.PortableFilter, error) {
	if filter == nil {
		return nil, nil
	}
	nodes := 0
	normalized, err := normalizePortableFilterNode(*filter, 1, &nodes)
	if err != nil {
		return nil, err
	}
	return &normalized, nil
}

func normalizePortableFilterNode(node workitemquery.PortableFilter, depth int, nodes *int) (workitemquery.PortableFilter, error) {
	(*nodes)++
	if depth > 4 || *nodes > 32 {
		return workitemquery.PortableFilter{}, invalidRecordFilter("跨空间筛选条件最多 4 层、32 个节点")
	}
	if node.All != nil || node.Any != nil {
		if (node.All != nil && node.Any != nil) || node.FieldKey != "" || node.FieldKind != "" || node.Operator != "" || node.Value != nil || node.AnchorFieldID != "" {
			return workitemquery.PortableFilter{}, invalidRecordFilter("每个跨空间筛选节点只能是一个条件组或字段条件")
		}
		children, target := node.All, &node.All
		if node.Any != nil {
			children, target = node.Any, &node.Any
		}
		if len(children) == 0 || len(children) > 32-*nodes {
			return workitemquery.PortableFilter{}, invalidRecordFilter("跨空间筛选条件组不能为空或超出节点数量上限")
		}
		group := make([]workitemquery.PortableFilter, len(children))
		for i, child := range children {
			var err error
			group[i], err = normalizePortableFilterNode(child, depth+1, nodes)
			if err != nil {
				return workitemquery.PortableFilter{}, err
			}
		}
		*target = group
		return node, nil
	}
	if !workitemquery.ConfigIdentifier.MatchString(node.FieldKey) || !supportsPortableFieldKind(node.FieldKind) {
		return workitemquery.PortableFilter{}, invalidRecordFilter("跨空间筛选条件须使用有效字段标识符和摘要字段类型")
	}
	if node.AnchorFieldID != "" {
		return workitemquery.PortableFilter{}, errs.Invalid("invalid_related_view_filter", "关联视图锚点筛选条件无效")
	}
	switch node.Operator {
	case "is_empty", "is_set":
		if node.Value != nil {
			return workitemquery.PortableFilter{}, invalidRecordFilter("为空和有值条件无需提供比较值")
		}
	case "eq", "ne", "lt", "lte", "gt", "gte", "contains":
		var err error
		node.Value, err = configengine.NormalizeRecordFilterValue(node.Value)
		if err != nil {
			return workitemquery.PortableFilter{}, err
		}
	default:
		return workitemquery.PortableFilter{}, invalidRecordFilter("筛选运算符不受支持")
	}
	if _, _, _, err := portableFilterOperand(node); err != nil {
		return workitemquery.PortableFilter{}, err
	}
	return node, nil
}

func portableFilterOperand(filter workitemquery.PortableFilter) (jsonKind string, valueRaw json.RawMessage, valueText string, err error) {
	field := configengine.RecordFilterField{Kind: filter.FieldKind, MaxTagValues: maxFilterTagValues}
	input := workitemquery.RecordQueryFilter{Operator: filter.Operator, Value: filter.Value}
	if (field.Kind != "select" && field.Kind != "multi_select") || filter.Operator == "is_empty" || filter.Operator == "is_set" {
		return configengine.CompileRecordFilterOperand(input, field)
	}
	const optionLabelMax = 120
	if field.Kind == "select" && (filter.Operator == "eq" || filter.Operator == "ne") {
		var label string
		if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
			return "string", slices.Clone(filter.Value), "", nil
		}
	}
	if field.Kind == "multi_select" {
		switch filter.Operator {
		case "eq", "ne":
			var labels []string
			if json.Unmarshal(filter.Value, &labels) == nil && labels != nil && !slices.ContainsFunc(labels, func(label string) bool {
				return !configText(label, optionLabelMax) || strings.TrimSpace(label) != label
			}) {
				return "array", slices.Clone(filter.Value), "", nil
			}
		case "contains":
			var label string
			if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
				return "array", nil, label, nil
			}
		}
	}
	return "", nil, "", invalidRecordFilter("跨空间单选须比较选项名称，多选须比较选项名称列表或检查是否包含一个名称")
}

func normalizeCrossProjectRecordTypeMappings(mappings []workitemquery.CrossProjectRecordTypeMapping, sharedTypeKeys []string) ([]workitemquery.CrossProjectRecordTypeMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if len(mappings) > workitemquery.MaxCrossProjectRecordTypeMappings {
		return nil, errs.Invalid("invalid_cross_project_record_query", "单个项目最多支持 80 条共享类型映射")
	}
	mappings = slices.Clone(mappings)
	slices.SortFunc(mappings, func(a, b workitemquery.CrossProjectRecordTypeMapping) int { return cmp.Compare(a.TypeKey, b.TypeKey) })
	for i, mapping := range mappings {
		if !slices.Contains(sharedTypeKeys, mapping.TypeKey) || !workitemquery.ConfigIdentifier.MatchString(mapping.ProjectTypeKey) {
			return nil, errs.Invalid("invalid_cross_project_record_query", "类型映射须引用已选共享类型键，并提供有效的项目类型键")
		}
		if i > 0 && mappings[i-1].TypeKey == mapping.TypeKey {
			return nil, errs.Invalid("invalid_cross_project_record_query", "同一共享类型在一个项目下只能设置一条映射")
		}
	}
	return mappings, nil
}

func resolveCrossProjectRecordTypeKeys(sharedTypeKeys []string, mappings []workitemquery.CrossProjectRecordTypeMapping) []string {
	if len(mappings) == 0 {
		return sharedTypeKeys
	}
	byKey := make(map[string]string, len(mappings))
	for _, mapping := range mappings {
		byKey[mapping.TypeKey] = mapping.ProjectTypeKey
	}
	resolved := make([]string, 0, len(sharedTypeKeys))
	for _, key := range sharedTypeKeys {
		if mapped, found := byKey[key]; found {
			key = mapped
		}
		resolved = append(resolved, key)
	}
	slices.Sort(resolved)
	return slices.Compact(resolved)
}

func collectCrossProjectFilterFields(node workitemquery.PortableFilter, choiceComparisons map[string]bool) {
	if node.FieldKey != "" {
		choiceComparisons[node.FieldKey] = choiceComparisons[node.FieldKey] ||
			((node.FieldKind == "select" || node.FieldKind == "multi_select") && node.Operator != "is_empty" && node.Operator != "is_set")
		return
	}
	children := node.All
	if node.Any != nil {
		children = node.Any
	}
	for _, child := range children {
		collectCrossProjectFilterFields(child, choiceComparisons)
	}
}

func normalizeCrossProjectRecordFieldMappings(mappings []workitemquery.CrossProjectRecordFieldMapping, sharedFieldKeys map[string]bool) ([]workitemquery.CrossProjectRecordFieldMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if len(mappings) > workitemquery.MaxCrossProjectRecordFieldMappings {
		return nil, errs.Invalid("invalid_cross_project_record_query", "单个项目最多支持 32 条共享字段映射")
	}
	mappings = slices.Clone(mappings)
	slices.SortFunc(mappings, func(a, b workitemquery.CrossProjectRecordFieldMapping) int {
		return cmp.Or(cmp.Compare(a.FieldKey, b.FieldKey), cmp.Compare(a.TypeKey, b.TypeKey))
	})
	for i, mapping := range mappings {
		choiceComparison, found := sharedFieldKeys[mapping.FieldKey]
		if !found || !workitemquery.ConfigIdentifier.MatchString(mapping.ProjectFieldKey) ||
			(mapping.TypeKey != "" && !workitemquery.ConfigIdentifier.MatchString(mapping.TypeKey)) {
			return nil, errs.Invalid("invalid_cross_project_record_query", "字段映射须引用共享筛选或排序的字段键，并提供有效的项目字段键和可选类型键")
		}
		if i > 0 && mappings[i-1].FieldKey == mapping.FieldKey && mappings[i-1].TypeKey == mapping.TypeKey {
			return nil, errs.Invalid("invalid_cross_project_record_query", "同一共享字段在一个项目或工作项类型下只能设置一条映射")
		}
		options, err := normalizeCrossProjectRecordOptionMappings(mapping.OptionMappings, choiceComparison)
		if err != nil {
			return nil, err
		}
		mappings[i].OptionMappings = options
	}
	return mappings, nil
}

func normalizeCrossProjectRecordOptionMappings(mappings []workitemquery.CrossProjectRecordOptionMapping, choiceComparison bool) ([]workitemquery.CrossProjectRecordOptionMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if !choiceComparison || len(mappings) > workitemquery.MaxCrossProjectRecordOptionMappings {
		return nil, errs.Invalid("invalid_cross_project_record_query", "选项映射须用于共享单选或多选比较条件，每条字段映射最多 80 个选项")
	}
	mappings = slices.Clone(mappings)
	slices.SortFunc(mappings, func(a, b workitemquery.CrossProjectRecordOptionMapping) int { return cmp.Compare(a.Label, b.Label) })
	projectLabels := make(map[string]bool, len(mappings))
	validLabel := func(label string) bool {
		return utf8.ValidString(label) && configText(label, 120) && strings.TrimSpace(label) == label
	}
	for i, mapping := range mappings {
		if !validLabel(mapping.Label) || !validLabel(mapping.ProjectLabel) {
			return nil, errs.Invalid("invalid_cross_project_record_query", "共享和项目选项名称须为不含首尾空白的有效名称，最多 120 字")
		}
		if (i > 0 && mappings[i-1].Label == mapping.Label) || projectLabels[mapping.ProjectLabel] {
			return nil, errs.Invalid("invalid_cross_project_record_query", "共享和项目选项名称须一一对应")
		}
		projectLabels[mapping.ProjectLabel] = true
	}
	return mappings, nil
}

// Compiled portable filter tree for static SQL execution.
type compiledPortableFilterNode struct {
	Idx               int                          `json:"idx"`
	Parent            int                          `json:"parent"`
	Depth             int                          `json:"depth"`
	Op                string                       `json:"op"`
	DefaultFieldKey   string                       `json:"defaultFieldKey,omitempty"`
	TypeFieldKeys     map[string]string            `json:"typeFieldKeys,omitempty"`
	FieldKind         string                       `json:"fieldKind,omitempty"`
	JSONKind          string                       `json:"jsonKind,omitempty"`
	Operator          string                       `json:"operator,omitempty"`
	Value             json.RawMessage              `json:"value,omitempty"`
	ValueText         string                       `json:"valueText,omitempty"`
	HasOptionMappings bool                         `json:"hasOptionMappings,omitempty"`
	DefaultOptionMap  map[string]string            `json:"defaultOptionMap,omitempty"`
	TypeOptionMaps    map[string]map[string]string `json:"typeOptionMaps,omitempty"`
}

func resolveFieldMappingSpec(fieldKey string, mappings []workitemquery.CrossProjectRecordFieldMapping) (
	defaultFieldKey string,
	typeFieldKeys map[string]string,
	hasOptionMappings bool,
	defaultOptionMap map[string]string,
	typeOptionMaps map[string]map[string]string,
) {
	defaultFieldKey = fieldKey
	for _, mapping := range mappings {
		if mapping.FieldKey != fieldKey {
			continue
		}
		if mapping.TypeKey == "" {
			defaultFieldKey = mapping.ProjectFieldKey
			if len(mapping.OptionMappings) > 0 {
				hasOptionMappings = true
				defaultOptionMap = make(map[string]string, len(mapping.OptionMappings))
				for _, opt := range mapping.OptionMappings {
					defaultOptionMap[opt.Label] = opt.ProjectLabel
				}
			}
			continue
		}
		if typeFieldKeys == nil {
			typeFieldKeys = make(map[string]string)
		}
		typeFieldKeys[mapping.TypeKey] = mapping.ProjectFieldKey
		if typeOptionMaps == nil {
			typeOptionMaps = make(map[string]map[string]string)
		}
		optMap := make(map[string]string, len(mapping.OptionMappings))
		if len(mapping.OptionMappings) > 0 {
			hasOptionMappings = true
			for _, opt := range mapping.OptionMappings {
				optMap[opt.Label] = opt.ProjectLabel
			}
		}
		// Record an explicit empty map when a type-specific mapping has no option mappings
		// so it overrides (does not inherit) defaultOptionMap in SQL lookup.
		typeOptionMaps[mapping.TypeKey] = optMap
	}
	if !hasOptionMappings {
		typeOptionMaps = nil
	}
	return defaultFieldKey, typeFieldKeys, hasOptionMappings, defaultOptionMap, typeOptionMaps
}

func compilePortableFilter(filter workitemquery.PortableFilter, mappings []workitemquery.CrossProjectRecordFieldMapping) ([]compiledPortableFilterNode, error) {
	var nodes []compiledPortableFilterNode
	var walk func(node workitemquery.PortableFilter, parent, depth int) error
	walk = func(node workitemquery.PortableFilter, parent, depth int) error {
		idx := len(nodes)
		if node.All != nil || node.Any != nil {
			op := "all"
			children := node.All
			if node.Any != nil {
				op = "any"
				children = node.Any
			}
			nodes = append(nodes, compiledPortableFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: op})
			for _, child := range children {
				if err := walk(child, idx, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if node.AnchorFieldID != "" {
			nodes = append(nodes, compiledPortableFilterNode{Idx: idx, Parent: parent, Depth: depth, Op: "false"})
			return nil
		}
		jsonKind, valueRaw, valueText, err := portableFilterOperand(node)
		if err != nil {
			return err
		}
		defaultFieldKey, typeFieldKeys, hasOptMaps, defaultOptMap, typeOptMaps := resolveFieldMappingSpec(node.FieldKey, mappings)
		if node.Operator == "is_empty" || node.Operator == "is_set" || (node.FieldKind != "select" && node.FieldKind != "multi_select") {
			hasOptMaps, defaultOptMap, typeOptMaps = false, nil, nil
		}
		nodes = append(nodes, compiledPortableFilterNode{
			Idx:               idx,
			Parent:            parent,
			Depth:             depth,
			Op:                "leaf",
			DefaultFieldKey:   defaultFieldKey,
			TypeFieldKeys:     typeFieldKeys,
			FieldKind:         node.FieldKind,
			JSONKind:          jsonKind,
			Operator:          node.Operator,
			Value:             valueRaw,
			ValueText:         valueText,
			HasOptionMappings: hasOptMaps,
			DefaultOptionMap:  defaultOptMap,
			TypeOptionMaps:    typeOptMaps,
		})
		return nil
	}
	if err := walk(filter, -1, 1); err != nil {
		return nil, err
	}
	return nodes, nil
}

func extractFlatPortableLeaves(filter workitemquery.PortableFilter, mappings []workitemquery.CrossProjectRecordFieldMapping) ([]compiledPortableFilterNode, bool, bool, error) {
	var leaves []compiledPortableFilterNode
	isScalarOnly := true
	var walk func(node workitemquery.PortableFilter) (bool, error)
	walk = func(node workitemquery.PortableFilter) (bool, error) {
		if node.Any != nil {
			return false, nil
		}
		if node.All != nil {
			for _, child := range node.All {
				ok, err := walk(child)
				if err != nil || !ok {
					return false, err
				}
			}
			return true, nil
		}
		if node.AnchorFieldID != "" {
			return false, nil
		}
		jsonKind, valueRaw, valueText, err := portableFilterOperand(node)
		if err != nil {
			return false, err
		}
		defaultFieldKey, typeFieldKeys, hasOptMaps, defaultOptMap, typeOptMaps := resolveFieldMappingSpec(node.FieldKey, mappings)
		if node.Operator == "is_empty" || node.Operator == "is_set" || (node.FieldKind != "select" && node.FieldKind != "multi_select") {
			hasOptMaps, defaultOptMap, typeOptMaps = false, nil, nil
		}
		if node.FieldKind == "multi_select" || hasOptMaps {
			isScalarOnly = false
		}
		leaves = append(leaves, compiledPortableFilterNode{
			Idx:               len(leaves),
			Parent:            -1,
			Depth:             1,
			Op:                "leaf",
			DefaultFieldKey:   defaultFieldKey,
			TypeFieldKeys:     typeFieldKeys,
			FieldKind:         node.FieldKind,
			JSONKind:          jsonKind,
			Operator:          node.Operator,
			Value:             valueRaw,
			ValueText:         valueText,
			HasOptionMappings: hasOptMaps,
			DefaultOptionMap:  defaultOptMap,
			TypeOptionMaps:    typeOptMaps,
		})
		return true, nil
	}
	ok, err := walk(filter)
	if err != nil || !ok || len(leaves) == 0 {
		return nil, false, false, err
	}
	return leaves, true, isScalarOnly, nil
}

func (plan *projectRecordQuery) addCrossProjectSharedCriteria(shared *workitemquery.CrossProjectRecordSharedCriteria, project workitemquery.CrossRecordProjectQuery) error {
	if shared == nil {
		return nil
	}
	if len(shared.TypeKeys) != 0 {
		plan.spec.SharedTypeKeys = resolveCrossProjectRecordTypeKeys(shared.TypeKeys, project.TypeMappings)
	}
	if shared.Search != "" {
		plan.spec.SharedSearch = shared.Search
	}
	if shared.Filter != nil {
		nodes, err := compilePortableFilter(*shared.Filter, project.FieldMappings)
		if err != nil {
			return err
		}
		plan.portableNodes = nodes
		plan.hasPortableFilter = true
		flatLeaves, isFlat, isScalarOnly, err := extractFlatPortableLeaves(*shared.Filter, project.FieldMappings)
		if err != nil {
			return err
		}
		if isFlat {
			plan.portableFlatLeaves = flatLeaves
			if isScalarOnly {
				plan.hasPortableFlatScalar = true
			} else {
				plan.hasPortableFlatChoice = true
			}
		} else {
			plan.hasPortableTree = true
		}
	}
	return nil
}

// Static SQL fragments for portable filter evaluation.
const (
	sqlPortableNodesCTE = `portable_nodes AS MATERIALIZED (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			COALESCE(el->>'defaultFieldKey', '') AS default_field_key,
			COALESCE(el->'typeFieldKeys', '{}'::jsonb) AS type_field_keys,
			COALESCE(el->>'fieldKind', '') AS field_kind,
			COALESCE(el->>'jsonKind', '') AS json_kind,
			COALESCE(el->>'operator', '') AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text,
			COALESCE((el->>'hasOptionMappings')::boolean, false) AS has_option_mappings,
			COALESCE(el->'defaultOptionMap', '{}'::jsonb) AS default_option_map,
			COALESCE(el->'typeOptionMaps', '{}'::jsonb) AS type_option_maps
		FROM jsonb_array_elements(`

	sqlPortableFilterCTERef = `WITH pleaf AS (
		SELECT n.idx, n.parent, n.depth, n.op,
			CASE n.op
			WHEN 'true' THEN true
			WHEN 'false' THEN false
			WHEN 'leaf' THEN COALESCE((
				EXISTS (
					SELECT 1 FROM field_defs portable_field
					WHERE (portable_field.tenant_id, portable_field.project_id, portable_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
					  AND portable_field.Kind = n.field_kind
					  AND portable_field.key = CASE
						WHEN n.type_field_keys = '{}'::jsonb THEN n.default_field_key
						ELSE COALESCE((
							SELECT n.type_field_keys ->> kind.key
							FROM entity_types kind
							WHERE (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
							  AND n.type_field_keys ? kind.key
						), n.default_field_key)
					  END
					  AND (`

	sqlPortableOptionMapExpr = `CASE
		WHEN n.type_option_maps = '{}'::jsonb THEN n.default_option_map
		ELSE COALESCE((
			SELECT n.type_option_maps -> kind.key
			FROM entity_types kind
			WHERE (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
			  AND n.type_option_maps ? kind.key
		), n.default_option_map)
	END`

	sqlPortableMappedLabelsSubquery = `(
		SELECT CASE WHEN count(*) FILTER (WHERE mapped.label IS NOT NULL AND NOT EXISTS (
			SELECT 1 FROM field_options mapped_option
			WHERE (mapped_option.tenant_id, mapped_option.project_id, mapped_option.type_id, mapped_option.field_id) =
				  (portable_field.tenant_id, portable_field.project_id, portable_field.type_id, portable_field.id)
			  AND mapped_option.label = mapped.label
		)) = 0 THEN COALESCE(jsonb_agg(COALESCE(mapped.label, shared.label) ORDER BY shared.ordinality), '[]'::jsonb) END
		FROM jsonb_array_elements_text(
			CASE
			WHEN n.operator = 'contains' THEN jsonb_build_array(n.val_text)
			WHEN n.field_kind = 'select' THEN jsonb_build_array(n.val #>> '{}')
			ELSE n.val END
		) WITH ORDINALITY shared(label, ordinality)
		CROSS JOIN LATERAL (SELECT (` + sqlPortableOptionMapExpr + `) ->> shared.label AS label) mapped
	)`

	sqlPortableFlatFieldHead = `NOT EXISTS (
		SELECT 1 FROM portable_nodes n
		WHERE NOT EXISTS (
			SELECT 1 FROM field_defs portable_field
			WHERE (portable_field.tenant_id, portable_field.project_id, portable_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
			  AND portable_field.Kind = n.field_kind
			  AND portable_field.key = CASE
				WHEN n.type_field_keys = '{}'::jsonb THEN n.default_field_key
				ELSE COALESCE((
					SELECT n.type_field_keys ->> kind.key
					FROM entity_types kind
					WHERE (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
					  AND n.type_field_keys ? kind.key
				), n.default_field_key)
			  END
			  AND (`

	sqlPortableScalarMatch = `CASE
		WHEN n.operator = 'is_empty' THEN
			(r.attributes->portable_field.id) IS NULL
			OR (r.attributes->portable_field.id) = 'null'::jsonb
			OR (n.field_kind IN ('text','rich_text') AND (r.attributes->portable_field.id) = '""'::jsonb)
			OR (n.json_kind = 'array' AND (r.attributes->portable_field.id) = '[]'::jsonb)
		WHEN n.operator = 'is_set' THEN
			jsonb_typeof(r.attributes->portable_field.id) = n.json_kind
			AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->portable_field.id) <> '""'::jsonb)
			AND (n.json_kind <> 'array' OR (r.attributes->portable_field.id) <> '[]'::jsonb)
		WHEN n.field_kind = 'select' THEN
			jsonb_typeof(r.attributes->portable_field.id) = 'string'
			AND EXISTS (
				SELECT 1 FROM field_options portable_option
				WHERE (portable_option.tenant_id, portable_option.project_id, portable_option.type_id, portable_option.field_id) =
					  (portable_field.tenant_id, portable_field.project_id, portable_field.type_id, portable_field.id)
				  AND portable_option.id = (r.attributes->>portable_field.id)
				  AND CASE n.operator
					WHEN 'eq' THEN to_jsonb(portable_option.label) = n.val
					WHEN 'ne' THEN to_jsonb(portable_option.label) <> n.val
					ELSE false END
			)
		ELSE CASE n.operator
			WHEN 'eq' THEN
				jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND (r.attributes->portable_field.id) = n.val
			WHEN 'ne' THEN
				jsonb_typeof(r.attributes->portable_field.id) = n.json_kind
				AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->portable_field.id) <> '""'::jsonb)
				AND (n.json_kind <> 'array' OR (r.attributes->portable_field.id) <> '[]'::jsonb)
				AND (r.attributes->portable_field.id) <> n.val
			WHEN 'contains' THEN
				CASE WHEN n.json_kind = 'array' THEN
					jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND ((r.attributes->portable_field.id) ? n.val_text)
				ELSE
					jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND strpos(lower(r.attributes->>portable_field.id), lower(n.val_text)) > 0
				END
			WHEN 'lt' THEN
				jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
					THEN (r.attributes->>portable_field.id) COLLATE "C" < (n.val_text COLLATE "C")
					ELSE (r.attributes->portable_field.id) < n.val END
			WHEN 'lte' THEN
				jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
					THEN (r.attributes->>portable_field.id) COLLATE "C" <= (n.val_text COLLATE "C")
					ELSE (r.attributes->portable_field.id) <= n.val END
			WHEN 'gt' THEN
				jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
					THEN (r.attributes->>portable_field.id) COLLATE "C" > (n.val_text COLLATE "C")
					ELSE (r.attributes->portable_field.id) > n.val END
			WHEN 'gte' THEN
				jsonb_typeof(r.attributes->portable_field.id) = n.json_kind AND CASE WHEN n.field_kind = 'date'
					THEN (r.attributes->>portable_field.id) COLLATE "C" >= (n.val_text COLLATE "C")
					ELSE (r.attributes->portable_field.id) >= n.val END
			ELSE false END
		END`

	sqlPortableFilterBodyOnly = `)
					  AND CASE
					  WHEN n.operator = 'is_empty' THEN
						(r.attributes->portable_field.id) IS NULL
						OR (r.attributes->portable_field.id) = 'null'::jsonb
						OR (n.field_kind IN ('text','rich_text') AND (r.attributes->portable_field.id) = '""'::jsonb)
						OR (n.json_kind = 'array' AND (r.attributes->portable_field.id) = '[]'::jsonb)
					  WHEN n.operator = 'is_set' THEN
						jsonb_typeof(r.attributes->portable_field.id) = n.json_kind
						AND (n.field_kind NOT IN ('text','rich_text') OR (r.attributes->portable_field.id) <> '""'::jsonb)
						AND (n.json_kind <> 'array' OR (r.attributes->portable_field.id) <> '[]'::jsonb)
					  WHEN n.field_kind = 'select' THEN
						jsonb_typeof(r.attributes->portable_field.id) = 'string'
						AND EXISTS (
							SELECT 1 FROM field_options portable_option
							WHERE (portable_option.tenant_id, portable_option.project_id, portable_option.type_id, portable_option.field_id) =
								  (portable_field.tenant_id, portable_field.project_id, portable_field.type_id, portable_field.id)
							  AND portable_option.id = (r.attributes->>portable_field.id)
							  AND CASE n.operator
								WHEN 'eq' THEN to_jsonb(portable_option.label) = CASE WHEN n.has_option_mappings THEN (` + sqlPortableMappedLabelsSubquery + ` -> 0) ELSE n.val END
								WHEN 'ne' THEN to_jsonb(portable_option.label) <> CASE WHEN n.has_option_mappings THEN (` + sqlPortableMappedLabelsSubquery + ` -> 0) ELSE n.val END
								ELSE false END
						)
					  WHEN n.field_kind = 'multi_select' THEN
						jsonb_typeof(r.attributes->portable_field.id) = 'array'
						AND EXISTS (
							SELECT 1 FROM (
								SELECT CASE WHEN count(portable_option.id) = count(*) THEN
									COALESCE(jsonb_agg(portable_option.label ORDER BY selected.ordinality), '[]'::jsonb) END AS labels
								FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.attributes->portable_field.id) = 'array' THEN r.attributes->portable_field.id ELSE '[]'::jsonb END)
									WITH ORDINALITY selected(value, ordinality)
								LEFT JOIN field_options portable_option ON
									(portable_option.tenant_id, portable_option.project_id, portable_option.type_id, portable_option.field_id) =
									(portable_field.tenant_id, portable_field.project_id, portable_field.type_id, portable_field.id)
									AND jsonb_typeof(selected.value) = 'string' AND portable_option.id = (selected.value #>> '{}')
							) portable_selection
							WHERE CASE n.operator
								WHEN 'eq' THEN jsonb_typeof(portable_selection.labels) = 'array'
									AND portable_selection.labels = CASE WHEN n.has_option_mappings THEN ` + sqlPortableMappedLabelsSubquery + ` ELSE n.val END
								WHEN 'ne' THEN jsonb_typeof(portable_selection.labels) = 'array'
									AND portable_selection.labels <> '[]'::jsonb
									AND portable_selection.labels <> CASE WHEN n.has_option_mappings THEN ` + sqlPortableMappedLabelsSubquery + ` ELSE n.val END
								WHEN 'contains' THEN jsonb_typeof(portable_selection.labels) = 'array'
									AND portable_selection.labels ? CASE WHEN n.has_option_mappings THEN (` + sqlPortableMappedLabelsSubquery + ` ->> 0) ELSE n.val_text END
								ELSE false END
						)
					  ELSE ` + sqlPortableScalarMatch + `
					  END`

	sqlPortableFilterBody = sqlPortableFilterBodyOnly + `
				)
			), false)
			ELSE NULL::boolean END AS ok
		FROM portable_nodes n
	)`

	sqlPortableFilterRollupSuffix = `, pd3 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM pleaf c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM pleaf c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM pleaf l WHERE l.depth = 3
	), pd2 AS (
		SELECT l.idx, l.parent, l.depth, l.op,
			CASE l.op
			WHEN 'all' THEN COALESCE((SELECT bool_and(c.ok) FROM pd3 c WHERE c.parent = l.idx), true)
			WHEN 'any' THEN COALESCE((SELECT bool_or(c.ok) FROM pd3 c WHERE c.parent = l.idx), false)
			ELSE l.ok END AS ok
		FROM pleaf l WHERE l.depth = 2
	)
	SELECT COALESCE(
		CASE l.op
		WHEN 'all' THEN (SELECT bool_and(c.ok) FROM pd2 c WHERE c.parent = l.idx)
		WHEN 'any' THEN (SELECT bool_or(c.ok) FROM pd2 c WHERE c.parent = l.idx)
		ELSE l.ok END,
		false)
	FROM pleaf l WHERE l.idx = 0`
)

// Cross-project cursor helpers.
func crossProjectRecordQueryFingerprint(subject authz.Subject, input workitemquery.CrossProjectRecordQueryInput) (string, error) {
	memberID, appID, installationID := subjectIdentityParts(subject)
	raw, err := json.Marshal(struct {
		Identity [4]string
		Projects []workitemquery.CrossRecordProjectQuery
		Shared   *workitemquery.CrossProjectRecordSharedCriteria `json:",omitempty"`
		Sort     *workitemquery.CrossProjectRecordSort           `json:",omitempty"`
	}{[4]string{subject.TenantID(), memberID, appID, installationID}, input.Projects, input.Shared, input.Sort})
	return recordQueryChecksum(raw), err
}

func encodeCrossProjectRecordCursor(position crossProjectRecordCursor) (string, error) {
	raw, err := json.Marshal(position)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeCrossProjectRecordCursor(input workitemquery.CrossProjectRecordQueryInput, scope string) (crossProjectRecordCursor, error) {
	if input.Cursor == "" {
		return crossProjectRecordCursor{}, nil
	}
	badCursor := errs.Invalid("invalid_cursor", "跨项目工作项查询分页标识无效或不属于此查询")
	if len(input.Cursor) > 4096 {
		return crossProjectRecordCursor{}, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	if err != nil || !utf8.Valid(raw) {
		return crossProjectRecordCursor{}, badCursor
	}
	var position crossProjectRecordCursor
	if json.Unmarshal(raw, &position) != nil || position.Scope != scope || position.Config == "" || position.Directory == "" ||
		!ValidWorkItemID(position.RecordID) || position.CreatedAt.IsZero() ||
		!slices.ContainsFunc(input.Projects, func(project workitemquery.CrossRecordProjectQuery) bool {
			return project.ProjectID == position.ProjectID
		}) {
		return crossProjectRecordCursor{}, badCursor
	}
	if input.Sort == nil && (position.Version != 1 || position.SortRevision != "") ||
		input.Sort != nil && (position.Version != 2 || !workitemquery.WorkItemRevision(position.SortRevision).Valid()) {
		return crossProjectRecordCursor{}, badCursor
	}
	return position, nil
}

// Cross-project created_at paging.
type crossProjectRecordCandidate struct {
	id          string
	createdAt   time.Time
	sourceIndex int
}

func crossProjectRecordCreatedPage(ctx context.Context, limit int, page workitemquery.CrossProjectRecordQueryPage, position crossProjectRecordCursor,
	sources []crossProjectRecordSource, scope, config, directory string,
) (workitemquery.CrossProjectRecordQueryPage, error) {
	candidates := make([]crossProjectRecordCandidate, 0, limit)
	for i, source := range sources {
		rows, err := source.createdCandidates(ctx, i, position, limit+1)
		if err != nil {
			return workitemquery.CrossProjectRecordQueryPage{}, err
		}
		candidates = append(candidates, rows...)
	}
	slices.SortFunc(candidates, func(a, b crossProjectRecordCandidate) int {
		return compareCrossProjectRecordCandidates(a, b, sources)
	})
	more := len(candidates) > limit
	candidates = candidates[:min(len(candidates), limit)]
	items, err := hydrateCrossProjectRecordCandidates(ctx, sources, candidates)
	if err != nil {
		return workitemquery.CrossProjectRecordQueryPage{}, err
	}
	page.Items = items
	if more {
		last := candidates[len(candidates)-1]
		page.NextCursor, err = encodeCrossProjectRecordCursor(crossProjectRecordCursor{
			Version: 1, Scope: scope, Config: config, Directory: directory,
			ProjectID: sources[last.sourceIndex].project.ProjectID, RecordID: last.id, CreatedAt: last.createdAt.UTC(),
		})
	}
	return page, err
}

func (source crossProjectRecordSource) isUnfilteredCreatedFast() bool {
	p := source.plan
	return p.formulaPlan == nil && !p.hasFlatAnd && !p.hasTreeFilter && !p.hasPortableFilter &&
		p.spec.isEmpty() && len(p.statusIDs) == 0 && len(p.typeIDs) == 0
}

func (source crossProjectRecordSource) createdCandidates(ctx context.Context, sourceIndex int, position crossProjectRecordCursor, limit int) ([]crossProjectRecordCandidate, error) {
	if source.plan.spec.AlwaysFalse {
		return nil, nil
	}
	access := source.plan.access
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	scanCandidate := func(row platformdb.RowScanner) (crossProjectRecordCandidate, error) {
		candidate := crossProjectRecordCandidate{sourceIndex: sourceIndex}
		err := row.Scan(&candidate.id, &candidate.createdAt)
		return candidate, err
	}

	if source.isUnfilteredCreatedFast() {
		var (
			rows *sql.Rows
			err  error
		)
		if admin {
			lifecycle := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
			base := `SELECT r.id, r.created_at FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + lifecycle
			switch {
			case position.RecordID == "":
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $3`, tenantID, projectID, limit)
			case projectID < position.ProjectID:
				rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) <= ($3::timestamptz, $4::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $5`,
					tenantID, projectID, position.CreatedAt, position.RecordID, limit)
			default:
				rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($3::timestamptz, $4::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $5`,
					tenantID, projectID, position.CreatedAt, position.RecordID, limit)
			}
		} else {
			visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.Active)
			base := `SELECT r.id, r.created_at FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible
			switch {
			case position.RecordID == "":
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $4`, tenantID, projectID, memberID, limit)
			case projectID < position.ProjectID:
				rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) <= ($4::timestamptz, $5::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $6`,
					tenantID, projectID, memberID, position.CreatedAt, position.RecordID, limit)
			default:
				rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($4::timestamptz, $5::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $6`,
					tenantID, projectID, memberID, position.CreatedAt, position.RecordID, limit)
			}
		}
		if err != nil {
			return nil, err
		}
		return platformdb.ScanRows(rows, scanCandidate)
	}

	if source.plan.spec.isLight() && !source.plan.hasTreeFilter && !source.plan.hasPortableTree && source.plan.formulaPlan == nil {
		return source.createdCandidatesLight(ctx, sourceIndex, position, limit)
	}

	if _, err := access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, err
	}

	var restrictIDs []string
	hasRestrictIDs := false
	if source.plan.formulaPlan != nil {
		ids, err := source.plan.formulaRecordIDs(ctx)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return nil, nil
		}
		restrictIDs = ids
		hasRestrictIDs = true
	} else {
		restrictIDs = []string{}
	}

	specJSON, err := json.Marshal(source.plan.spec)
	if err != nil {
		return nil, err
	}
	filterJSON := []byte("[]")
	switch {
	case source.plan.hasFlatAnd:
		filterJSON, err = json.Marshal(source.plan.flatAndLeaves)
	case source.plan.hasTreeFilter:
		filterJSON, err = json.Marshal(source.plan.filterNodes)
	}
	if err != nil {
		return nil, err
	}
	portableJSON := []byte("[]")
	if source.plan.hasPortableFilter {
		portableJSON, err = json.Marshal(source.plan.portableNodes)
		if err != nil {
			return nil, err
		}
	}

	typeIDs := sliceOrEmpty(source.plan.typeIDs)
	statusIDs := sliceOrEmpty(source.plan.statusIDs)
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))

	commonWhere := `SELECT r.id, r.created_at FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (NOT $11::boolean OR r.id = ANY($12::uuid[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)`
	portableCheck := ` AND (NOT $9::boolean OR (` + sqlPortableFilterCTERef + portableRead + sqlPortableFilterBody + sqlPortableFilterRollupSuffix + `))`

	var rows *sql.Rows
	switch {
	case source.plan.hasFlatAnd:
		base := `WITH ` + sqlFilterNodesCTE + `$13::jsonb) AS el), ` + sqlPortableNodesCTE + `$10::jsonb) AS el) ` + commonWhere +
			` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
					= (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (` + filterRead + `)))))` + portableCheck
		switch {
		case position.RecordID == "":
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, string(filterJSON))
		case projectID < position.ProjectID:
			rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) <= ($14::timestamptz, $15::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, string(filterJSON), position.CreatedAt, position.RecordID)
		default:
			rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($14::timestamptz, $15::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, string(filterJSON), position.CreatedAt, position.RecordID)
		}
	case source.plan.hasTreeFilter:
		base := `WITH ` + sqlFilterNodesCTE + `$13::jsonb) AS el), ` + sqlPortableNodesCTE + `$10::jsonb) AS el) ` + commonWhere +
			` AND (` + sqlFilterNodesCTERef + sqlFilterLeafFieldPrefix + filterRead + sqlFilterLeafFieldSuffix + sqlFilterNodesRollupSuffix + `)` + portableCheck
		switch {
		case position.RecordID == "":
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, string(filterJSON))
		case projectID < position.ProjectID:
			rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) <= ($14::timestamptz, $15::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, string(filterJSON), position.CreatedAt, position.RecordID)
		default:
			rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($14::timestamptz, $15::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, string(filterJSON), position.CreatedAt, position.RecordID)
		}
	default:
		base := `WITH ` + sqlPortableNodesCTE + `$10::jsonb) AS el) ` + commonWhere + portableCheck
		switch {
		case position.RecordID == "":
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs)
		case projectID < position.ProjectID:
			rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) <= ($13::timestamptz, $14::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, position.CreatedAt, position.RecordID)
		default:
			rows, err = access.tx.QueryContext(ctx, base+` AND (r.created_at, r.id) < ($13::timestamptz, $14::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, source.plan.hasPortableFilter, string(portableJSON), hasRestrictIDs, restrictIDs, position.CreatedAt, position.RecordID)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanCandidate)
}

func (source crossProjectRecordSource) createdCandidatesLight(ctx context.Context, sourceIndex int, position crossProjectRecordCursor, limit int) ([]crossProjectRecordCandidate, error) {
	access := source.plan.access
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	typeIDs := sliceOrEmpty(source.plan.typeIDs)
	statusIDs := sliceOrEmpty(source.plan.statusIDs)
	specJSON, err := json.Marshal(source.plan.spec)
	if err != nil {
		return nil, err
	}
	var filterJSON []byte
	if source.plan.hasFlatAnd {
		filterJSON, err = json.Marshal(source.plan.flatAndLeaves)
		if err != nil {
			return nil, err
		}
	}
	var portableJSON []byte
	if source.plan.hasPortableFilter {
		portableJSON, err = json.Marshal(source.plan.portableFlatLeaves)
		if err != nil {
			return nil, err
		}
	}

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))

	commonWhere := `SELECT r.id, r.created_at FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaLight + `)`

	hasCursor := position.RecordID != ""
	tieLE := projectID < position.ProjectID
	cursorCreatedAt := position.CreatedAt
	cursorRecordID := position.RecordID
	if !hasCursor {
		cursorCreatedAt = time.Unix(0, 0).UTC()
		cursorRecordID = "00000000-0000-0000-0000-000000000000"
	}
	cursorAndOrder := ` AND (NOT $9::boolean OR CASE WHEN $10::boolean THEN (r.created_at, r.id) <= ($11::timestamptz, $12::uuid) ELSE (r.created_at, r.id) < ($11::timestamptz, $12::uuid) END) ORDER BY r.created_at DESC, r.id DESC LIMIT $8`
	flatLocalPred := ` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
		SELECT 1 FROM field_defs filter_field
		WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
		  AND (` + filterRead + `)))))`
	flatPortableScalarPred := ` AND ` + sqlPortableFlatFieldHead + portableRead + `) AND (` + sqlPortableScalarMatch + `)))`
	flatPortableChoicePred := ` AND ` + sqlPortableFlatFieldHead + portableRead + sqlPortableFilterBodyOnly + `))`

	var rows *sql.Rows
	switch {
	case !source.plan.hasPortableFilter && !source.plan.hasFlatAnd:
		rows, err = access.tx.QueryContext(ctx, commonWhere+cursorAndOrder,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, hasCursor, tieLE, cursorCreatedAt, cursorRecordID)
	case !source.plan.hasPortableFilter && source.plan.hasFlatAnd:
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlFilterNodesCTE+`$13::jsonb) AS el) `+commonWhere+flatLocalPred+cursorAndOrder,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, hasCursor, tieLE, cursorCreatedAt, cursorRecordID, string(filterJSON))
	case source.plan.hasPortableFlatScalar && !source.plan.hasFlatAnd:
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+commonWhere+flatPortableScalarPred+cursorAndOrder,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, hasCursor, tieLE, cursorCreatedAt, cursorRecordID, string(portableJSON))
	case source.plan.hasPortableFlatScalar && source.plan.hasFlatAnd:
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+commonWhere+flatLocalPred+flatPortableScalarPred+cursorAndOrder,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, hasCursor, tieLE, cursorCreatedAt, cursorRecordID, string(portableJSON), string(filterJSON))
	case source.plan.hasPortableFlatChoice && !source.plan.hasFlatAnd:
		if _, err := access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return nil, err
		}
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el) `+commonWhere+flatPortableChoicePred+cursorAndOrder,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, hasCursor, tieLE, cursorCreatedAt, cursorRecordID, string(portableJSON))
	default:
		if _, err := access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return nil, err
		}
		rows, err = access.tx.QueryContext(ctx, `WITH `+sqlPortableNodesCTE+`$13::jsonb) AS el), `+sqlFilterNodesCTE+`$14::jsonb) AS el) `+commonWhere+flatLocalPred+flatPortableChoicePred+cursorAndOrder,
			tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, limit, hasCursor, tieLE, cursorCreatedAt, cursorRecordID, string(portableJSON), string(filterJSON))
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (crossProjectRecordCandidate, error) {
		candidate := crossProjectRecordCandidate{sourceIndex: sourceIndex}
		err := row.Scan(&candidate.id, &candidate.createdAt)
		return candidate, err
	})
}

func compareCrossProjectRecordCandidates(a, b crossProjectRecordCandidate, sources []crossProjectRecordSource) int {
	if order := b.createdAt.Compare(a.createdAt); order != 0 {
		return order
	}
	if order := cmp.Compare(b.id, a.id); order != 0 {
		return order
	}
	return cmp.Compare(sources[b.sourceIndex].project.ProjectID, sources[a.sourceIndex].project.ProjectID)
}

func hydrateCrossProjectRecordCandidates(ctx context.Context, sources []crossProjectRecordSource,
	candidates []crossProjectRecordCandidate,
) ([]workitemquery.CrossProjectRecordQueryItem, error) {
	type sourcePage struct {
		ids     []string
		indexes []int
	}
	pages := make([]sourcePage, len(sources))
	for i, candidate := range candidates {
		packed := &pages[candidate.sourceIndex]
		packed.ids = append(packed.ids, candidate.id)
		packed.indexes = append(packed.indexes, i)
	}
	items := make([]workitemquery.CrossProjectRecordQueryItem, len(candidates))
	for i, source := range sources {
		packed := pages[i]
		if len(packed.ids) == 0 {
			continue
		}
		requested := recordQueryFields(source.input, source.plan.view)
		rows, err := readFormulaQueryRows(ctx, source.plan.access, packed.ids, requested, true)
		if err != nil {
			return nil, err
		}
		for j, index := range packed.indexes {
			item := rows[j].RecordQueryItem
			item.CanEdit = source.plan.access.canEdit
			items[index] = workitemquery.CrossProjectRecordQueryItem{ProjectID: source.project.ProjectID, RecordQueryItem: item}
		}
	}
	return items, nil
}

// Cross-project scalar sorted paging.
type crossProjectRecordSortCandidate struct {
	crossProjectRecordCandidate
	fieldID    string
	generation int64
	value      *string
	number     *big.Rat
}

type crossProjectRecordSortSource struct {
	source           crossProjectRecordSource
	sort             workitemquery.CrossProjectRecordSort
	cast             string
	defaultFieldKey  string
	typeFieldKeys    string
	specJSON         string
	filterJSON       string
	portableJSON     string
	portableFlatJSON string
	hasRestrictIDs   bool
	restrictIDs      []string
	alwaysEmpty      bool
}

func crossProjectRecordSortedPage(ctx context.Context, input workitemquery.CrossProjectRecordQueryInput, page workitemquery.CrossProjectRecordQueryPage,
	position crossProjectRecordCursor, sources []crossProjectRecordSource, scope, config, directory string,
) (workitemquery.CrossProjectRecordQueryPage, error) {
	plans := make([]crossProjectRecordSortSource, 0, len(sources))
	for _, source := range sources {
		plan, err := prepareCrossProjectRecordSortSource(ctx, source, *input.Sort)
		if err != nil {
			return workitemquery.CrossProjectRecordQueryPage{}, err
		}
		plans = append(plans, plan)
	}
	var anchor crossProjectRecordSortCandidate
	if position.RecordID != "" {
		var err error
		anchor, err = readCrossProjectRecordSortAnchor(ctx, plans, position)
		if err != nil {
			return workitemquery.CrossProjectRecordQueryPage{}, err
		}
	}
	descending := input.Sort.Direction == "desc"
	candidates := make([]crossProjectRecordSortCandidate, 0, input.Limit)
	for i, plan := range plans {
		rows, err := plan.candidates(ctx, i, position, anchor, descending, input.Limit+1)
		if err != nil {
			return workitemquery.CrossProjectRecordQueryPage{}, err
		}
		candidates = append(candidates, rows...)
	}
	slices.SortFunc(candidates, func(a, b crossProjectRecordSortCandidate) int {
		if order := compareCrossProjectSortValues(a, b, descending); order != 0 {
			return order
		}
		return compareCrossProjectRecordCandidates(a.crossProjectRecordCandidate, b.crossProjectRecordCandidate, sources)
	})
	more := len(candidates) > input.Limit
	candidates = candidates[:min(len(candidates), input.Limit)]

	keys := make([]crossProjectRecordCandidate, len(candidates))
	for i, candidate := range candidates {
		keys[i] = candidate.crossProjectRecordCandidate
	}
	items, err := hydrateCrossProjectRecordCandidates(ctx, sources, keys)
	if err != nil {
		return workitemquery.CrossProjectRecordQueryPage{}, err
	}
	page.Items = items
	if more {
		last := candidates[len(candidates)-1]
		projectID := sources[last.sourceIndex].project.ProjectID
		sortRevision, err := last.visibleSortRevision(scope, projectID)
		if err != nil {
			return workitemquery.CrossProjectRecordQueryPage{}, err
		}
		cursor, err := encodeCrossProjectRecordCursor(crossProjectRecordCursor{
			Version: 2, Scope: scope, Config: config, Directory: directory,
			ProjectID: projectID, RecordID: last.id, CreatedAt: last.createdAt, SortRevision: sortRevision,
		})
		if err != nil {
			return workitemquery.CrossProjectRecordQueryPage{}, err
		}
		page.NextCursor = cursor
	}
	return page, nil
}

func prepareCrossProjectRecordSortSource(ctx context.Context, source crossProjectRecordSource, sort workitemquery.CrossProjectRecordSort) (crossProjectRecordSortSource, error) {
	cast := "text"
	switch sort.FieldKind {
	case "number", "percentage":
		cast = "numeric"
	case "boolean":
		cast = "boolean"
	}
	if source.plan.spec.AlwaysFalse {
		return crossProjectRecordSortSource{source: source, sort: sort, cast: cast, alwaysEmpty: true}, nil
	}
	var restrictIDs []string
	hasRestrictIDs := false
	if source.plan.formulaPlan != nil {
		ids, err := source.plan.formulaRecordIDs(ctx)
		if err != nil {
			return crossProjectRecordSortSource{}, err
		}
		if len(ids) == 0 {
			return crossProjectRecordSortSource{source: source, sort: sort, cast: cast, alwaysEmpty: true}, nil
		}
		restrictIDs = ids
		hasRestrictIDs = true
	} else {
		restrictIDs = []string{}
	}

	defaultKey, typeKeys, _, _, _ := resolveFieldMappingSpec(sort.FieldKey, source.project.FieldMappings)
	typeKeysJSON := []byte("{}")
	if len(typeKeys) > 0 {
		var err error
		typeKeysJSON, err = json.Marshal(typeKeys)
		if err != nil {
			return crossProjectRecordSortSource{}, err
		}
	}
	specJSON, err := json.Marshal(source.plan.spec)
	if err != nil {
		return crossProjectRecordSortSource{}, err
	}
	filterJSON := []byte("[]")
	switch {
	case source.plan.hasFlatAnd:
		filterJSON, err = json.Marshal(source.plan.flatAndLeaves)
	case source.plan.hasTreeFilter:
		filterJSON, err = json.Marshal(source.plan.filterNodes)
	}
	if err != nil {
		return crossProjectRecordSortSource{}, err
	}
	portableJSON := []byte("[]")
	if source.plan.hasPortableFilter {
		portableJSON, err = json.Marshal(source.plan.portableNodes)
		if err != nil {
			return crossProjectRecordSortSource{}, err
		}
	}
	portableFlatJSON := []byte("[]")
	if source.plan.hasPortableFlatScalar || source.plan.hasPortableFlatChoice {
		portableFlatJSON, err = json.Marshal(source.plan.portableFlatLeaves)
		if err != nil {
			return crossProjectRecordSortSource{}, err
		}
	}
	return crossProjectRecordSortSource{
		source:           source,
		sort:             sort,
		cast:             cast,
		defaultFieldKey:  defaultKey,
		typeFieldKeys:    string(typeKeysJSON),
		specJSON:         string(specJSON),
		filterJSON:       string(filterJSON),
		portableJSON:     string(portableJSON),
		portableFlatJSON: string(portableFlatJSON),
		hasRestrictIDs:   hasRestrictIDs,
		restrictIDs:      restrictIDs,
	}, nil
}

const (
	sqlCrossProjectSortSelect = `SELECT r.id, r.created_at, sort_cell.value::text, COALESCE(sort_cell.field_id,''), COALESCE(sort_cell.generation,0) FROM records r LEFT JOIN LATERAL (`

	sqlCrossProjectSortValueText    = `SELECT CASE WHEN jsonb_typeof(r.attributes->sort_field.id) = 'string' THEN NULLIF(r.attributes->>sort_field.id, '') END COLLATE "C" AS value, sort_field.id AS field_id, COALESCE(clock.generation,0) AS generation`
	sqlCrossProjectSortValueNumeric = `SELECT CASE WHEN jsonb_typeof(r.attributes->sort_field.id) = 'number' THEN (r.attributes->>sort_field.id)::numeric END AS value, sort_field.id AS field_id, COALESCE(clock.generation,0) AS generation`
	sqlCrossProjectSortValueBool    = `SELECT CASE WHEN jsonb_typeof(r.attributes->sort_field.id) = 'boolean' THEN (r.attributes->>sort_field.id)::boolean END AS value, sort_field.id AS field_id, COALESCE(clock.generation,0) AS generation`

	sqlCrossProjectSortFieldJoin = ` FROM field_defs sort_field
		LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
			=(sort_field.tenant_id,sort_field.project_id,r.id,sort_field.id)
		WHERE (sort_field.tenant_id, sort_field.project_id, sort_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND sort_field.Kind = $14::text
		  AND sort_field.key = CASE
			WHEN $16::jsonb = '{}'::jsonb THEN $15::text
			ELSE COALESCE((
				SELECT $16::jsonb ->> kind.key
				FROM entity_types kind
				WHERE (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
				  AND $16::jsonb ? kind.key
			), $15::text)
		  END
		  AND `

	sqlCrossProjectSortFieldJoinLight = ` FROM field_defs sort_field
		LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
			=(sort_field.tenant_id,sort_field.project_id,r.id,sort_field.id)
		WHERE (sort_field.tenant_id, sort_field.project_id, sort_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND sort_field.Kind = $9::text
		  AND sort_field.key = CASE
			WHEN $11::jsonb = '{}'::jsonb THEN $10::text
			ELSE COALESCE((
				SELECT $11::jsonb ->> kind.key
				FROM entity_types kind
				WHERE (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
				  AND $11::jsonb ? kind.key
			), $10::text)
		  END
		  AND `

	sqlCrossProjectSortFieldClose = `) sort_cell ON true WHERE r.tenant_id = $1 AND r.project_id = $2 AND `
)

func (plan crossProjectRecordSortSource) isLightSortPath() bool {
	p := plan.source.plan
	return p.spec.isLight() && !p.hasTreeFilter && !p.hasPortableTree && !plan.hasRestrictIDs
}

func (plan crossProjectRecordSortSource) queryAnchorRow(ctx context.Context, recordID string) (crossProjectRecordSortCandidate, bool, error) {
	if plan.alwaysEmpty {
		return crossProjectRecordSortCandidate{}, false, nil
	}
	if plan.isLightSortPath() {
		return plan.queryAnchorRowLight(ctx, recordID)
	}
	if _, err := plan.source.plan.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return crossProjectRecordSortCandidate{}, false, err
	}
	access := plan.source.plan.access
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	typeIDs := sliceOrEmpty(plan.source.plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.source.plan.statusIDs)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))
	sortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("sort_field"), authzsql.Param(3), authzsql.Param(4))

	commonPred := visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (NOT $12::boolean OR r.id = ANY($13::uuid[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)` +
		` AND (NOT $10::boolean OR (` + sqlPortableFilterCTERef + portableRead + sqlPortableFilterBody + sqlPortableFilterRollupSuffix + `))` +
		` AND r.id = $17::uuid`

	var row *sql.Row
	switch plan.cast {
	case "numeric":
		head := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el), ` + sqlPortableNodesCTE + `$11::jsonb) AS el) ` +
			sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoin + sortRead + sqlCrossProjectSortFieldClose + commonPred
		switch {
		case plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, head+` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((`+sqlFilterValueMatchR+`) AND ($4::boolean OR n.part = 'property' OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (`+filterRead+`))))) LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		case plan.source.plan.hasTreeFilter:
			row = access.tx.QueryRowContext(ctx, head+` AND (`+sqlFilterNodesCTERef+sqlFilterLeafFieldPrefix+filterRead+sqlFilterLeafFieldSuffix+sqlFilterNodesRollupSuffix+`) LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		default:
			row = access.tx.QueryRowContext(ctx, head+` LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		}
	case "boolean":
		head := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el), ` + sqlPortableNodesCTE + `$11::jsonb) AS el) ` +
			sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoin + sortRead + sqlCrossProjectSortFieldClose + commonPred
		switch {
		case plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, head+` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((`+sqlFilterValueMatchR+`) AND ($4::boolean OR n.part = 'property' OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (`+filterRead+`))))) LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		case plan.source.plan.hasTreeFilter:
			row = access.tx.QueryRowContext(ctx, head+` AND (`+sqlFilterNodesCTERef+sqlFilterLeafFieldPrefix+filterRead+sqlFilterLeafFieldSuffix+sqlFilterNodesRollupSuffix+`) LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		default:
			row = access.tx.QueryRowContext(ctx, head+` LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		}
	default:
		head := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el), ` + sqlPortableNodesCTE + `$11::jsonb) AS el) ` +
			sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoin + sortRead + sqlCrossProjectSortFieldClose + commonPred
		switch {
		case plan.source.plan.hasFlatAnd:
			row = access.tx.QueryRowContext(ctx, head+` AND NOT EXISTS (SELECT 1 FROM filter_nodes n WHERE NOT ((`+sqlFilterValueMatchR+`) AND ($4::boolean OR n.part = 'property' OR EXISTS (
				SELECT 1 FROM field_defs filter_field
				WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
				  AND (`+filterRead+`))))) LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		case plan.source.plan.hasTreeFilter:
			row = access.tx.QueryRowContext(ctx, head+` AND (`+sqlFilterNodesCTERef+sqlFilterLeafFieldPrefix+filterRead+sqlFilterLeafFieldSuffix+sqlFilterNodesRollupSuffix+`) LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		default:
			row = access.tx.QueryRowContext(ctx, head+` LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, 1, plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs, plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys, recordID)
		}
	}
	anchor, err := scanCrossProjectRecordSortCandidate(row, plan.cast, 0)
	if errors.Is(err, sql.ErrNoRows) {
		return crossProjectRecordSortCandidate{}, false, nil
	}
	if err != nil {
		return crossProjectRecordSortCandidate{}, false, err
	}
	return anchor, true, nil
}

func readCrossProjectRecordSortAnchor(ctx context.Context, plans []crossProjectRecordSortSource, position crossProjectRecordCursor) (crossProjectRecordSortCandidate, error) {
	for _, plan := range plans {
		if plan.source.project.ProjectID != position.ProjectID {
			continue
		}
		anchor, found, err := plan.queryAnchorRow(ctx, position.RecordID)
		if err != nil {
			return crossProjectRecordSortCandidate{}, err
		}
		if !found {
			continue
		}
		revision, err := anchor.visibleSortRevision(position.Scope, position.ProjectID)
		if err != nil {
			return crossProjectRecordSortCandidate{}, err
		}
		if revision == position.SortRevision && anchor.createdAt.Equal(position.CreatedAt) {
			return anchor, nil
		}
		break
	}
	return crossProjectRecordSortCandidate{}, errs.Conflict("stale_query_cursor", "排序位置的工作项或字段已更新，从查询首屏重新加载")
}

func (plan crossProjectRecordSortSource) candidates(ctx context.Context, index int, position crossProjectRecordCursor,
	anchor crossProjectRecordSortCandidate, descending bool, limit int,
) ([]crossProjectRecordSortCandidate, error) {
	if plan.alwaysEmpty {
		return nil, nil
	}
	if plan.isLightSortPath() {
		return plan.candidatesLight(ctx, index, position, anchor, descending, limit)
	}
	if _, err := plan.source.plan.access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, err
	}
	access := plan.source.plan.access
	tenantID, projectID := access.tenantID(), access.projectID
	memberID, admin := access.memberID(), access.admin
	typeIDs := sliceOrEmpty(plan.source.plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.source.plan.statusIDs)

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	portableRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))
	sortRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("sort_field"), authzsql.Param(3), authzsql.Param(4))

	commonPred := visible +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (NOT $12::boolean OR r.id = ANY($13::uuid[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)` +
		` AND (NOT $10::boolean OR (` + sqlPortableFilterCTERef + portableRead + sqlPortableFilterBody + sqlPortableFilterRollupSuffix + `))`

	// Encode filter predicate cleanly inside unified CTE (note: when neither flatAnd nor treeFilter is set, $17=false skips filter evaluation).
	hasFilter := plan.source.plan.hasFlatAnd || plan.source.plan.hasTreeFilter
	isFlat := plan.source.plan.hasFlatAnd

	// Cursor parameters:
	// $17: hasFilter, $18: isFlat
	// $19: hasCursor (bool), $20: anchorIsNull (bool), $21: anchorVal (text, '' when null),
	// $22: tieLessOrEqual (bool: projectID < position.ProjectID), $23: cursorCreatedAt (timestamptz), $24: cursorRecordID (uuid)
	hasCursor := position.RecordID != ""
	anchorIsNull := anchor.value == nil
	anchorVal := ""
	if anchor.value != nil {
		anchorVal = *anchor.value
	}
	tieLE := projectID < position.ProjectID
	cursorCreatedAt := position.CreatedAt
	cursorRecordID := position.RecordID
	if !hasCursor {
		cursorCreatedAt = time.Unix(0, 0).UTC()
		cursorRecordID = "00000000-0000-0000-0000-000000000000"
	}

	filterPred := ` AND (NOT $17::boolean OR CASE WHEN $18::boolean THEN NOT EXISTS (
		SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
			SELECT 1 FROM field_defs filter_field
			WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
			  AND (` + filterRead + `))))
	) ELSE (` + sqlFilterNodesCTERef + sqlFilterLeafFieldPrefix + filterRead + sqlFilterLeafFieldSuffix + sqlFilterNodesRollupSuffix + `) END)`

	tieExpr := `CASE WHEN $22::boolean THEN (r.created_at, r.id) <= ($23::timestamptz, $24::uuid) ELSE (r.created_at, r.id) < ($23::timestamptz, $24::uuid) END`

	var (
		rows *sql.Rows
		err  error
	)
	switch plan.cast {
	case "numeric":
		head := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el), ` + sqlPortableNodesCTE + `$11::jsonb) AS el) ` +
			sqlCrossProjectSortSelect + sqlCrossProjectSortValueNumeric + sqlCrossProjectSortFieldJoin + sortRead + sqlCrossProjectSortFieldClose + commonPred + filterPred
		if descending {
			rows, err = access.tx.QueryContext(ctx, head+` AND (NOT $19::boolean OR CASE WHEN $20::boolean THEN (sort_cell.value IS NULL AND `+tieExpr+`)
				ELSE (sort_cell.value IS NULL OR sort_cell.value < NULLIF($21::text, '')::numeric OR (sort_cell.value = NULLIF($21::text, '')::numeric AND `+tieExpr+`)) END)
				ORDER BY sort_cell.value DESC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, limit,
				plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs,
				plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
				hasFilter, isFlat, hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
		} else {
			rows, err = access.tx.QueryContext(ctx, head+` AND (NOT $19::boolean OR CASE WHEN $20::boolean THEN (sort_cell.value IS NULL AND `+tieExpr+`)
				ELSE (sort_cell.value IS NULL OR sort_cell.value > NULLIF($21::text, '')::numeric OR (sort_cell.value = NULLIF($21::text, '')::numeric AND `+tieExpr+`)) END)
				ORDER BY sort_cell.value ASC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, limit,
				plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs,
				plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
				hasFilter, isFlat, hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
		}
	case "boolean":
		head := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el), ` + sqlPortableNodesCTE + `$11::jsonb) AS el) ` +
			sqlCrossProjectSortSelect + sqlCrossProjectSortValueBool + sqlCrossProjectSortFieldJoin + sortRead + sqlCrossProjectSortFieldClose + commonPred + filterPred
		if descending {
			rows, err = access.tx.QueryContext(ctx, head+` AND (NOT $19::boolean OR CASE WHEN $20::boolean THEN (sort_cell.value IS NULL AND `+tieExpr+`)
				ELSE (sort_cell.value IS NULL OR sort_cell.value < NULLIF($21::text, '')::boolean OR (sort_cell.value = NULLIF($21::text, '')::boolean AND `+tieExpr+`)) END)
				ORDER BY sort_cell.value DESC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, limit,
				plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs,
				plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
				hasFilter, isFlat, hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
		} else {
			rows, err = access.tx.QueryContext(ctx, head+` AND (NOT $19::boolean OR CASE WHEN $20::boolean THEN (sort_cell.value IS NULL AND `+tieExpr+`)
				ELSE (sort_cell.value IS NULL OR sort_cell.value > NULLIF($21::text, '')::boolean OR (sort_cell.value = NULLIF($21::text, '')::boolean AND `+tieExpr+`)) END)
				ORDER BY sort_cell.value ASC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, limit,
				plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs,
				plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
				hasFilter, isFlat, hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
		}
	default:
		head := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el), ` + sqlPortableNodesCTE + `$11::jsonb) AS el) ` +
			sqlCrossProjectSortSelect + sqlCrossProjectSortValueText + sqlCrossProjectSortFieldJoin + sortRead + sqlCrossProjectSortFieldClose + commonPred + filterPred
		if descending {
			rows, err = access.tx.QueryContext(ctx, head+` AND (NOT $19::boolean OR CASE WHEN $20::boolean THEN (sort_cell.value IS NULL AND `+tieExpr+`)
				ELSE (sort_cell.value IS NULL OR sort_cell.value < ($21::text COLLATE "C") OR (sort_cell.value = ($21::text COLLATE "C") AND `+tieExpr+`)) END)
				ORDER BY sort_cell.value DESC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, limit,
				plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs,
				plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
				hasFilter, isFlat, hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
		} else {
			rows, err = access.tx.QueryContext(ctx, head+` AND (NOT $19::boolean OR CASE WHEN $20::boolean THEN (sort_cell.value IS NULL AND `+tieExpr+`)
				ELSE (sort_cell.value IS NULL OR sort_cell.value > ($21::text COLLATE "C") OR (sort_cell.value = ($21::text COLLATE "C") AND `+tieExpr+`)) END)
				ORDER BY sort_cell.value ASC NULLS LAST, r.created_at DESC, r.id DESC LIMIT $9`,
				tenantID, projectID, memberID, admin, plan.specJSON, typeIDs, statusIDs, plan.filterJSON, limit,
				plan.source.plan.hasPortableFilter, plan.portableJSON, plan.hasRestrictIDs, plan.restrictIDs,
				plan.sort.FieldKind, plan.defaultFieldKey, plan.typeFieldKeys,
				hasFilter, isFlat, hasCursor, anchorIsNull, anchorVal, tieLE, cursorCreatedAt, cursorRecordID)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (crossProjectRecordSortCandidate, error) {
		return scanCrossProjectRecordSortCandidate(row, plan.cast, index)
	})
}

func scanCrossProjectRecordSortCandidate(row platformdb.RowScanner, cast string, sourceIndex int) (crossProjectRecordSortCandidate, error) {
	candidate := crossProjectRecordSortCandidate{crossProjectRecordCandidate: crossProjectRecordCandidate{sourceIndex: sourceIndex}}
	if err := row.Scan(&candidate.id, &candidate.createdAt, &candidate.value, &candidate.fieldID, &candidate.generation); err != nil {
		return candidate, err
	}
	if candidate.value != nil && cast == "numeric" {
		number, valid := new(big.Rat).SetString(*candidate.value)
		if !valid {
			return candidate, errors.New("invalid cross-project sort number")
		}
		candidate.number = number
	}
	return candidate, nil
}

func (candidate crossProjectRecordSortCandidate) visibleSortRevision(scope, projectID string) (string, error) {
	wire, err := json.Marshal(struct {
		Scope, ProjectID, RecordID, FieldID string
		Generation                          int64
		Value                               *string
	}{scope, projectID, candidate.id, candidate.fieldID, candidate.generation, candidate.value})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(wire)
	return hex.EncodeToString(hash[:]), nil
}

func compareCrossProjectSortValues(a, b crossProjectRecordSortCandidate, descending bool) int {
	if a.value == nil {
		if b.value == nil {
			return 0
		}
		return 1
	}
	if b.value == nil {
		return -1
	}
	var order int
	if a.number != nil {
		order = a.number.Cmp(b.number)
	} else {
		order = cmp.Compare(*a.value, *b.value)
	}
	if descending {
		return -order
	}
	return order
}
