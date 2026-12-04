package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
)

const (
	MaxCrossRecordProjects              = 200
	MaxCrossProjectRecordSources        = 200
	MaxCrossProjectRecordFieldMappings  = 32
	MaxCrossProjectRecordOptionMappings = 80
	MaxCrossProjectRecordTypeMappings   = 80
)

type CrossProjectRecordQueryInput struct {
	Projects []CrossRecordProjectQuery         `json:"projects"`
	Shared   *CrossProjectRecordSharedCriteria `json:"shared,omitempty"`
	Sort     *CrossProjectRecordSort           `json:"sort,omitempty"`
	Limit    int                               `json:"limit,omitempty"`
	Cursor   string                            `json:"cursor,omitempty"`
}

type CrossProjectRecordSort struct {
	FieldKey  string `json:"fieldKey"`
	FieldKind string `json:"fieldKind"`
	Direction string `json:"direction"`
}

func (sort CrossProjectRecordSort) Valid() bool {
	if !configIdentifier.MatchString(sort.FieldKey) || (sort.Direction != "asc" && sort.Direction != "desc") {
		return false
	}
	switch sort.FieldKind {
	case "text", "number", "percentage", "date", "boolean", "url":
		return true
	default:
		return false
	}
}

type CrossProjectRecordSharedCriteria struct {
	TypeKeys []string                     `json:"typeKeys,omitempty"`
	Search   string                       `json:"search,omitempty"`
	Filter   *CrossSpaceRelatedViewFilter `json:"filter,omitempty"`
}

type CrossRecordProjectQuery struct {
	ProjectID     string                           `json:"projectId"`
	Query         RecordQueryInput                 `json:"query,omitzero"`
	TypeQueries   []CrossProjectRecordTypeQuery    `json:"typeQueries,omitempty"`
	FieldMappings []CrossProjectRecordFieldMapping `json:"fieldMappings,omitempty"`
	TypeMappings  []CrossProjectRecordTypeMapping  `json:"typeMappings,omitempty"`
}

type CrossProjectRecordTypeQuery struct {
	TypeID string           `json:"typeId"`
	Query  RecordQueryInput `json:"query,omitzero"`
}

type CrossProjectRecordTypeMapping struct {
	TypeKey        string `json:"typeKey"`
	ProjectTypeKey string `json:"projectTypeKey"`
}

type CrossProjectRecordFieldMapping struct {
	FieldKey        string                            `json:"fieldKey"`
	ProjectFieldKey string                            `json:"projectFieldKey"`
	TypeKey         string                            `json:"typeKey,omitempty"`
	OptionMappings  []CrossProjectRecordOptionMapping `json:"optionMappings,omitempty"`
}

type CrossProjectRecordOptionMapping struct {
	Label        string `json:"label"`
	ProjectLabel string `json:"projectLabel"`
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
	project CrossRecordProjectQuery
	input   RecordQueryInput
	plan    projectRecordQuery
	canEdit bool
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

	// Authorize the entire explicit scope before resolving any project-local field definitions.
	projects, err := authorizeCrossProjectRecordSources(ctx, tx, actor, input.Projects)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	page := CrossProjectRecordQueryPage{
		Items:            make([]CrossProjectRecordQueryItem, 0, input.Limit),
		ProjectRevisions: make([]CrossRecordProjectRevision, len(input.Projects)),
	}
	for i, project := range input.Projects {
		page.ProjectRevisions[i] = CrossRecordProjectRevision{ProjectID: project.ProjectID, ConfigRevision: projects[i].revision}
	}

	scope, err := crossProjectRecordQueryFingerprint(actor, input)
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
	sources := make([]crossProjectRecordSource, 0, len(projects))
	directoryRevisions := make([]*int64, 0, len(projects))
	for i, project := range input.Projects {
		for _, local := range crossProjectRecordSourceQueries(project) {
			plan, err := prepareProjectRecordQuery(ctx, projects[i].access, local)
			if err != nil {
				return CrossProjectRecordQueryPage{}, err
			}
			if err := plan.query.addCrossProjectSharedCriteria(input.Shared, project); err != nil {
				return CrossProjectRecordQueryPage{}, err
			}
			sources = append(sources, crossProjectRecordSource{project: project, input: local, plan: plan, canEdit: projects[i].canEdit})
			directoryRevisions = append(directoryRevisions, plan.query.businessLineDirectoryRevision)
		}
	}
	rawDirectory, err := json.Marshal(directoryRevisions)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	directory := recordQueryChecksum(rawDirectory)
	if position.RecordID != "" && position.Directory != directory {
		return CrossProjectRecordQueryPage{}, conflict("stale_query_cursor", "业务线目录已更新，从查询首屏重新加载")
	}
	if input.Sort != nil {
		page, err = crossProjectRecordSortedPage(ctx, input, page, position, sources, scope, config, directory)
	} else {
		page, err = crossProjectRecordCreatedPage(ctx, input.Limit, page, position, sources, scope, config, directory)
	}
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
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
	revisions, err := loadWorkItemRevisionScope(ctx, tx, actor, targets, authzsql.Active)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	hierarchy, err := loadRecordHierarchySummaries(ctx, tx, actor, scopes)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	for i, summary := range hierarchy {
		item := &page.Items[i]
		item.Parent, item.ChildCount = summary.parent, &summary.childCount
		item.WorkItemRevision = revisions[workItemRevisionKey{item.ProjectID, item.ID}]
		if item.WorkItemRevision == "" {
			return CrossProjectRecordQueryPage{}, invisibleRecord()
		}
	}
	return page, tx.Commit()
}

func crossProjectRecordSourceQueries(project CrossRecordProjectQuery) []RecordQueryInput {
	if len(project.TypeQueries) == 0 {
		return []RecordQueryInput{project.Query}
	}
	queries := make([]RecordQueryInput, 0, len(project.TypeQueries))
	for _, source := range project.TypeQueries {
		query := source.Query
		query.TypeIDs = []string{source.TypeID}
		queries = append(queries, query)
	}
	return queries
}

func normalizeCrossProjectRecordQuery(input *CrossProjectRecordQueryInput) error {
	if len(input.Projects) == 0 || len(input.Projects) > MaxCrossRecordProjects {
		return invalid("invalid_cross_project_record_query", "请选择 1 至 200 个项目")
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
			return invalid("invalid_cross_project_record_query", "跨项目排序须指定有效的字段键、标量字段类型和方向")
		}
		if _, exists := sharedFieldKeys[input.Sort.FieldKey]; !exists {
			sharedFieldKeys[input.Sort.FieldKey] = false
		}
	}
	input.Projects = slices.Clone(input.Projects)
	slices.SortFunc(input.Projects, func(a, b CrossRecordProjectQuery) int { return cmp.Compare(a.ProjectID, b.ProjectID) })
	totalSources := 0
	for i := range input.Projects {
		project := &input.Projects[i]
		if !configIdentifier.MatchString(project.ProjectID) || (i > 0 && input.Projects[i-1].ProjectID == project.ProjectID) {
			return invalid("invalid_cross_project_record_query", "项目标识须有效且不能重复")
		}
		totalSources += max(1, len(project.TypeQueries))
		if totalSources > MaxCrossProjectRecordSources {
			return invalid("invalid_cross_project_record_query", "跨项目查询最多支持 200 个数据来源")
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
		return invalid("invalid_cross_project_record_query", "每页须查询 1 至 100 条工作项")
	}
	return nil
}

func normalizeCrossProjectRecordSourceQueries(project *CrossRecordProjectQuery) error {
	if len(project.TypeQueries) == 0 {
		project.TypeQueries = nil
		return normalizeCrossProjectRecordSourceQuery(&project.Query)
	}
	if !reflect.ValueOf(project.Query).IsZero() {
		return invalid("invalid_cross_project_record_query", "同一项目须在项目查询与工作项类型来源中选择一种")
	}
	project.TypeQueries = slices.Clone(project.TypeQueries)
	slices.SortFunc(project.TypeQueries, func(a, b CrossProjectRecordTypeQuery) int { return cmp.Compare(a.TypeID, b.TypeID) })
	for i := range project.TypeQueries {
		source := &project.TypeQueries[i]
		if !configIdentifier.MatchString(source.TypeID) || (i > 0 && project.TypeQueries[i-1].TypeID == source.TypeID) {
			return invalid("invalid_cross_project_record_query", "项目的工作项类型来源标识须有效且不能重复")
		}
		if source.Query.TypeIDs != nil {
			return invalid("invalid_cross_project_record_query", "工作项类型来源的查询由来源标识确定类型")
		}
		if err := normalizeCrossProjectRecordSourceQuery(&source.Query); err != nil {
			return err
		}
	}
	return nil
}

func normalizeCrossProjectRecordSourceQuery(query *RecordQueryInput) error {
	if query.Limit != 0 || query.Cursor != "" || query.Sort != "" || query.FormulaSort != nil || query.ViewID != "" {
		return invalid("invalid_cross_project_record_query", "跨项目查询统一使用创建时间倒序和查询级分页")
	}
	return normalizeRecordQuery(query)
}

func normalizeCrossProjectRecordSharedCriteria(shared CrossProjectRecordSharedCriteria) (CrossProjectRecordSharedCriteria, error) {
	if !validDefinitionIDs(shared.TypeKeys, 80) {
		return CrossProjectRecordSharedCriteria{}, invalid("invalid_cross_project_record_query", "共享类型键须有效且不重复，最多 80 项")
	}
	var validSearch bool
	shared.Search, validSearch = normalizeRecordQuerySearch(shared.Search)
	if !validSearch {
		return CrossProjectRecordSharedCriteria{}, invalid("invalid_cross_project_record_query", "共享搜索词最多 200 字")
	}
	if len(shared.TypeKeys) == 0 && shared.Search == "" && shared.Filter == nil {
		return CrossProjectRecordSharedCriteria{}, invalid("invalid_cross_project_record_query", "共享查询须包含类型键、搜索词或字段筛选条件")
	}
	shared.TypeKeys = slices.Sorted(slices.Values(shared.TypeKeys))
	var err error
	shared.Filter, err = normalizeCrossSpaceRelatedViewFilter(shared.Filter)
	return shared, err
}

func normalizeCrossProjectRecordTypeMappings(mappings []CrossProjectRecordTypeMapping, sharedTypeKeys []string) ([]CrossProjectRecordTypeMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if len(mappings) > MaxCrossProjectRecordTypeMappings {
		return nil, invalid("invalid_cross_project_record_query", "单个项目最多支持 80 条共享类型映射")
	}
	mappings = slices.Clone(mappings)
	slices.SortFunc(mappings, func(a, b CrossProjectRecordTypeMapping) int { return cmp.Compare(a.TypeKey, b.TypeKey) })
	for i, mapping := range mappings {
		if !slices.Contains(sharedTypeKeys, mapping.TypeKey) || !configIdentifier.MatchString(mapping.ProjectTypeKey) {
			return nil, invalid("invalid_cross_project_record_query", "类型映射须引用已选共享类型键，并提供有效的项目类型键")
		}
		if i > 0 && mappings[i-1].TypeKey == mapping.TypeKey {
			return nil, invalid("invalid_cross_project_record_query", "同一共享类型在一个项目下只能设置一条映射")
		}
	}
	return mappings, nil
}

func resolveCrossProjectRecordTypeKeys(sharedTypeKeys []string, mappings []CrossProjectRecordTypeMapping) []string {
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

func collectCrossProjectFilterFields(node CrossSpaceRelatedViewFilter, choiceComparisons map[string]bool) {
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

func normalizeCrossProjectRecordFieldMappings(mappings []CrossProjectRecordFieldMapping, sharedFieldKeys map[string]bool) ([]CrossProjectRecordFieldMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if len(mappings) > MaxCrossProjectRecordFieldMappings {
		return nil, invalid("invalid_cross_project_record_query", "单个项目最多支持 32 条共享字段映射")
	}
	mappings = slices.Clone(mappings)
	slices.SortFunc(mappings, func(a, b CrossProjectRecordFieldMapping) int {
		return cmp.Or(cmp.Compare(a.FieldKey, b.FieldKey), cmp.Compare(a.TypeKey, b.TypeKey))
	})
	for i, mapping := range mappings {
		choiceComparison, found := sharedFieldKeys[mapping.FieldKey]
		if !found || !configIdentifier.MatchString(mapping.ProjectFieldKey) ||
			(mapping.TypeKey != "" && !configIdentifier.MatchString(mapping.TypeKey)) {
			return nil, invalid("invalid_cross_project_record_query", "字段映射须引用共享筛选或排序的字段键，并提供有效的项目字段键和可选类型键")
		}
		if i > 0 && mappings[i-1].FieldKey == mapping.FieldKey && mappings[i-1].TypeKey == mapping.TypeKey {
			return nil, invalid("invalid_cross_project_record_query", "同一共享字段在一个项目或工作项类型下只能设置一条映射")
		}
		options, err := normalizeCrossProjectRecordOptionMappings(mapping.OptionMappings, choiceComparison)
		if err != nil {
			return nil, err
		}
		mappings[i].OptionMappings = options
	}
	return mappings, nil
}

func normalizeCrossProjectRecordOptionMappings(mappings []CrossProjectRecordOptionMapping, choiceComparison bool) ([]CrossProjectRecordOptionMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if !choiceComparison || len(mappings) > MaxCrossProjectRecordOptionMappings {
		return nil, invalid("invalid_cross_project_record_query", "选项映射须用于共享单选或多选比较条件，每条字段映射最多 80 个选项")
	}
	mappings = slices.Clone(mappings)
	slices.SortFunc(mappings, func(a, b CrossProjectRecordOptionMapping) int { return cmp.Compare(a.Label, b.Label) })
	projectLabels := make(map[string]bool, len(mappings))
	validLabel := func(label string) bool {
		return utf8.ValidString(label) && configText(label, 120) && strings.TrimSpace(label) == label
	}
	for i, mapping := range mappings {
		if !validLabel(mapping.Label) || !validLabel(mapping.ProjectLabel) {
			return nil, invalid("invalid_cross_project_record_query", "共享和项目选项名称须为不含首尾空白的有效名称，最多 120 字")
		}
		if (i > 0 && mappings[i-1].Label == mapping.Label) || projectLabels[mapping.ProjectLabel] {
			return nil, invalid("invalid_cross_project_record_query", "共享和项目选项名称须一一对应")
		}
		projectLabels[mapping.ProjectLabel] = true
	}
	return mappings, nil
}

func (query *recordQueryStatement) addCrossProjectSharedCriteria(shared *CrossProjectRecordSharedCriteria, project CrossRecordProjectQuery) error {
	if shared == nil {
		return nil
	}
	if len(shared.TypeKeys) != 0 {
		typeKeys := resolveCrossProjectRecordTypeKeys(shared.TypeKeys, project.TypeMappings)
		query.predicates = append(query.predicates, `r.type_id IN (SELECT kind.id FROM entity_types kind
			WHERE (kind.tenant_id,kind.project_id) = (`+query.tenantParam+`,`+query.projectParam+`)
			AND kind.key = ANY(`+query.bind(typeKeys)+`::text[]))`)
	}
	if shared.Search != "" {
		query.addSearch(shared.Search)
	}
	fieldKeySQL, choiceOperandSQL := query.crossProjectSharedFieldResolvers(project.FieldMappings)
	filter, err := crossSpaceRelatedViewFilterPredicateWithFieldKey(shared.Filter, query.bind, query.memberExpr(), query.adminParam, fieldKeySQL, choiceOperandSQL)
	if err != nil {
		return err
	}
	if filter != "" {
		query.predicates = append(query.predicates, filter)
	}
	return nil
}

func (query *recordQueryStatement) crossProjectSharedFieldResolvers(mappings []CrossProjectRecordFieldMapping) (func(string) string, func(CrossSpaceRelatedViewFilter, string) string) {
	if len(mappings) == 0 {
		return nil, nil
	}
	byField := make(map[string][]CrossProjectRecordFieldMapping)
	hasChoiceMappings := make(map[string]bool)
	for _, mapping := range mappings {
		byField[mapping.FieldKey] = append(byField[mapping.FieldKey], mapping)
		hasChoiceMappings[mapping.FieldKey] = hasChoiceMappings[mapping.FieldKey] || len(mapping.OptionMappings) != 0
	}
	typeIDs := make(map[string]string)
	resolveTypeID := func(key string) string {
		if _, found := typeIDs[key]; !found {
			// The project type subquery depends only on request parameters.
			typeIDs[key] = "(SELECT kind.id FROM entity_types kind WHERE (kind.tenant_id,kind.project_id,kind.key) = (" +
				query.tenantParam + "," + query.projectParam + "," + query.bind(key) + "::text))"
		}
		return typeIDs[key]
	}
	resolveByType := func(key string, fallback func() string, resolve func(CrossProjectRecordFieldMapping) string) string {
		typeMappings := byField[key]
		var initial string
		if len(typeMappings) > 0 && typeMappings[0].TypeKey == "" {
			initial = resolve(typeMappings[0])
			typeMappings = typeMappings[1:]
		} else {
			initial = fallback()
		}
		if len(typeMappings) == 0 {
			return initial
		}
		var expression strings.Builder
		expression.WriteString("(CASE r.type_id")
		for _, mapping := range typeMappings {
			expression.WriteString(" WHEN " + resolveTypeID(mapping.TypeKey) + " THEN " + resolve(mapping))
		}
		expression.WriteString(" ELSE " + initial + " END)")
		return expression.String()
	}
	fieldKeys := make(map[string]string)
	fieldKeySQL := func(key string) string {
		if _, found := fieldKeys[key]; !found {
			fieldKeys[key] = resolveByType(key, func() string { return query.bind(key) + "::text" }, func(mapping CrossProjectRecordFieldMapping) string {
				return query.bind(mapping.ProjectFieldKey) + "::text"
			})
		}
		return fieldKeys[key]
	}
	optionMaps := make(map[string]string)
	choiceOperandSQL := func(filter CrossSpaceRelatedViewFilter, operand string) string {
		if !hasChoiceMappings[filter.FieldKey] {
			return query.bind(operand)
		}
		options, found := optionMaps[filter.FieldKey]
		if !found {
			const empty = "'{}'::jsonb"
			options = resolveByType(filter.FieldKey, func() string { return empty }, func(mapping CrossProjectRecordFieldMapping) string {
				if len(mapping.OptionMappings) == 0 {
					return empty
				}
				labels := make(map[string]string, len(mapping.OptionMappings))
				for _, option := range mapping.OptionMappings {
					labels[option.Label] = option.ProjectLabel
				}
				return query.bind(labels) + "::jsonb"
			})
			optionMaps[filter.FieldKey] = options
		}
		return crossProjectChoiceOperandSQL(filter, query.bind(operand), options)
	}
	return fieldKeySQL, choiceOperandSQL
}

func crossProjectChoiceOperandSQL(filter CrossSpaceRelatedViewFilter, operand, options string) string {
	input := operand + "::jsonb"
	if filter.Operator == "contains" {
		input = "jsonb_build_array(" + operand + "::text)"
	} else if filter.FieldKind == "select" {
		input = "jsonb_build_array(" + input + ")"
	}
	// Validate explicitly mapped targets in the same field definition used
	// by the permission-checked predicate. SQL NULL makes every comparison fail.
	result := `(SELECT CASE WHEN count(*) FILTER (WHERE mapped.label IS NOT NULL AND NOT EXISTS (
		SELECT 1 FROM field_options mapped_option
		WHERE (mapped_option.tenant_id,mapped_option.project_id,mapped_option.type_id,mapped_option.field_id) =
			  (portable_field.tenant_id,portable_field.project_id,portable_field.type_id,portable_field.id)
		  AND mapped_option.label = mapped.label
	)) = 0 THEN COALESCE(jsonb_agg(COALESCE(mapped.label, shared.label) ORDER BY shared.ordinality), '[]'::jsonb) END
	FROM jsonb_array_elements_text(` + input + `) WITH ORDINALITY shared(label, ordinality)
	CROSS JOIN LATERAL (SELECT ` + options + ` ->> shared.label AS label) mapped)`
	if filter.Operator == "contains" {
		return "(" + result + " ->> 0)"
	}
	if filter.FieldKind == "select" {
		return "(" + result + " -> 0)::text"
	}
	return result + "::text"
}

func crossProjectRecordQueryFingerprint(actor Principal, input CrossProjectRecordQueryInput) (string, error) {
	raw, err := json.Marshal(struct {
		Identity [4]string
		Projects []CrossRecordProjectQuery
		Shared   *CrossProjectRecordSharedCriteria `json:",omitempty"`
		Sort     *CrossProjectRecordSort           `json:",omitempty"`
	}{[4]string{actor.TenantID, actor.MemberID, actor.AppID, actor.InstallationID}, input.Projects, input.Shared, input.Sort})
	return recordQueryChecksum(raw), err
}

func encodeCrossProjectRecordCursor(position crossProjectRecordCursor) (string, error) {
	raw, err := json.Marshal(position)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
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
	if json.Unmarshal(raw, &position) != nil || position.Scope != scope || position.Config == "" || position.Directory == "" ||
		!ValidWorkItemID(position.RecordID) || position.CreatedAt.IsZero() ||
		!slices.ContainsFunc(input.Projects, func(project CrossRecordProjectQuery) bool { return project.ProjectID == position.ProjectID }) {
		return crossProjectRecordCursor{}, badCursor
	}
	if input.Sort == nil && (position.Version != 1 || position.SortRevision != "") ||
		input.Sort != nil && (position.Version != 2 || !WorkItemRevision(position.SortRevision).Valid()) {
		return crossProjectRecordCursor{}, badCursor
	}
	return position, nil
}

func (query *recordQueryStatement) crossProjectRecordPositionPredicate(projectID string, position crossProjectRecordCursor) string {
	// UUIDs and scope identifiers have a stable byte order. Across two projects an exact UUID/time tie is
	// resolved by the project ID. Each SQL branch needs only its project-local pair as a bound.
	comparison := " < "
	if projectID < position.ProjectID {
		comparison = " <= "
	}
	return "(r.created_at, r.id)" + comparison +
		"(" + query.bind(position.CreatedAt) + "::timestamptz, " + query.bind(position.RecordID) + "::uuid)"
}
