package store

import (
	"context"
	"database/sql"
	"errors"
)

type workItemTypeReuseComponent struct {
	source  ProjectTemplateImportReference
	local   ProjectTemplateImportReference
	key     string
	claimed bool
}

func scanWorkItemTypeReuseComponent(row scanner) (workItemTypeReuseComponent, error) {
	var item workItemTypeReuseComponent
	err := row.Scan(&item.source.Kind, &item.source.ID, &item.local.ID, &item.key, &item.claimed)
	item.local.Kind = item.source.Kind
	return item, err
}

func (scope configScope) checkWorkItemTypeReuseClaims(ctx context.Context, revision int64, definition ProjectDefinition) error {
	claims, err := queryRows(ctx, scope.tx, scanWorkItemTypeReuseComponent, `SELECT kind,source_id,local_id,local_key,claimed
		FROM work_item_type_reuse_components WHERE (tenant_id,target_project_id)=($1,$2)
		AND claimed AND reuse_id IS DISTINCT FROM NULLIF($3,'')::uuid ORDER BY kind,local_id`, scope.args(scope.reuseWriteID)...)
	if err != nil || len(claims) == 0 {
		return err
	}
	current, err := loadProjectDefinition(ctx, scope.tx, scope.tenant, scope.project, revision)
	if err != nil {
		return err
	}
	currentByID := definitionComponentIndex(projectImportComponents(current))
	proposedByID := definitionComponentIndex(projectImportComponents(definition))
	for _, claim := range claims {
		before, beforeExists := currentByID[claim.local]
		after, afterExists := proposedByID[claim.local]
		if !beforeExists || !afterExists || !sameDefinition(before.Definition, after.Definition) {
			return conflict("work_item_type_reuse_read_only", "复用的工作项类型和依赖定义为只读，解绑后才能编辑")
		}
	}
	return nil
}

func (scope configScope) prepareWorkItemTypeReuseDefinition(ctx context.Context, baseRevision int64, item workItemTypeReuseState,
	source ProjectDefinition) (ProjectDefinition, []workItemTypeReuseComponent, string, bool, error) {
	var result ProjectDefinition
	current, err := loadProjectDefinition(ctx, scope.tx, scope.tenant, scope.project, baseRevision)
	if err != nil {
		return result, nil, "", false, err
	}
	mappings, err := queryRows(ctx, scope.tx, scanWorkItemTypeReuseComponent, `SELECT kind,source_id,local_id,local_key,claimed
		FROM work_item_type_reuse_components WHERE (tenant_id,target_project_id,reuse_id)=($1,$2,$3)`, scope.args(item.ID)...)
	if err != nil {
		return result, nil, "", false, err
	}
	mappedBySource := make(map[ProjectTemplateImportReference]workItemTypeReuseComponent, len(mappings))
	mappedByLocal := make(map[ProjectTemplateImportReference]workItemTypeReuseComponent, len(mappings))
	for _, mapping := range mappings {
		mappedBySource[mapping.source], mappedByLocal[mapping.local] = mapping, mapping
	}
	currentComponents := projectImportComponents(current)
	currentByID := definitionComponentIndex(currentComponents)
	components := projectImportComponents(source)
	retained, err := scope.retainRetiredReviewComponents(ctx, item.SourceTypeID, currentByID, definitionComponentIndex(components), mappings)
	if err != nil {
		return result, nil, "", false, err
	}
	occupiedKeys := make(map[ProjectTemplateImportReference]bool, len(currentComponents)+len(mappings))
	mappingCount := 0
	for _, component := range currentComponents {
		if mapping := mappedByLocal[component.Ref]; mapping.claimed {
			mappingCount++
			if !retained[component.Ref] {
				continue
			}
		}
		occupiedKeys[ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: component.Key}] = true
		appendProjectImportComponent(&result, component)
	}
	// Reserve historical keys for dependencies that may be reintroduced.
	// A dependency retained as local configuration keeps its own key.
	for _, mapping := range mappings {
		if mapping.key != "" {
			occupiedKeys[ProjectTemplateImportReference{Kind: mapping.local.Kind, ID: mapping.key}] = true
		}
	}
	selected := make([]workItemTypeReuseComponent, 0, len(components))
	ids := make(map[ProjectTemplateImportReference]string, len(components))
	for _, component := range components {
		mapping, exists := mappedBySource[component.Ref]
		_, localExists := currentByID[mapping.local]
		// An unclaimed component still present in the project belongs to the
		// project now. A renewed source dependency needs its own copy.
		if !exists || (!mapping.claimed && localExists) {
			id, err := newSystemID()
			if err != nil {
				return result, nil, "", false, err
			}
			mapping = workItemTypeReuseComponent{source: component.Ref, local: ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: id}, key: component.Key}
			if component.Ref.Kind == projectDefinitionReviewElement {
				// For library elements the key is also the persisted component identity.
				// Keys from removed dependencies can remain reserved by other links.
				mapping.key = "reuse-" + id
				mapping.local.ID = mapping.key
			} else if component.Key != "" {
				key := ProjectTemplateImportReference{Kind: component.Ref.Kind, ID: component.Key}
				if occupiedKeys[key] {
					key.ID = "reuse-" + id
					mapping.key = key.ID
				}
				occupiedKeys[key] = true
			}
		}
		mapping.claimed = true
		selected = append(selected, mapping)
		ids[component.Ref] = mapping.local.ID
	}
	var local ProjectDefinition
	for i, component := range components {
		appendProjectImportComponent(&local, rewriteProjectImportComponent(component, ids, selected[i].key, component.Name))
	}
	remapProjectDefinitionGroups(&local, item.groupMappings)
	if err := normalizeProjectDefinition(&local); err != nil {
		return result, nil, "", false, err
	}
	changed := mappingCount != len(selected)
	for _, component := range projectImportComponents(local) {
		previous := currentByID[component.Ref]
		changed = changed || !sameDefinition(previous.Definition, component.Definition)
		appendProjectImportComponent(&result, component)
	}
	if err := normalizeProjectDefinition(&result); err != nil {
		return result, nil, "", false, err
	}
	targetTypeID := ids[ProjectTemplateImportReference{Kind: projectDefinitionType, ID: item.SourceTypeID}]
	return result, selected, targetTypeID, changed, nil
}

// A review component can leave the synchronized closure while
// the project still needs that configuration for local definitions or work items.
func (scope configScope) retainRetiredReviewComponents(ctx context.Context, primaryTypeID string,
	current, source map[ProjectTemplateImportReference]projectImportComponent, mappings []workItemTypeReuseComponent,
) (map[ProjectTemplateImportReference]bool, error) {
	offClosure := make(map[ProjectTemplateImportReference]bool)
	claimed := make(map[ProjectTemplateImportReference]bool, len(mappings))
	var types []string
	var reviewRoots []ProjectTemplateImportReference
	for _, mapping := range mappings {
		if !mapping.claimed {
			continue
		}
		claimed[mapping.local] = true
		if _, retainedBySource := source[mapping.source]; retainedBySource {
			continue
		}
		offClosure[mapping.local] = true
		if mapping.source.Kind == projectDefinitionType && mapping.source.ID != primaryTypeID {
			types = append(types, mapping.local.ID)
			reviewRoots = append(reviewRoots, mapping.local)
		}
		if mapping.source.Kind == projectDefinitionReviewElement {
			reviewRoots = append(reviewRoots, mapping.local)
		}
	}
	var issueRelations []string
	for ref, component := range current {
		workflow, isWorkflow := component.Definition.(ProjectWorkflow)
		if !claimed[ref] || !isWorkflow || workflow.NodeFlow == nil {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.Issues == nil {
				continue
			}
			relation := ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: node.Issues.RelationID}
			if offClosure[relation] {
				issueRelations = append(issueRelations, relation.ID)
				reviewRoots = append(reviewRoots, relation)
			}
		}
	}
	if len(reviewRoots) == 0 {
		return nil, nil
	}
	var used []ProjectTemplateImportReference
	if len(types) > 0 {
		var err error
		used, err = queryRows(ctx, scope.tx, func(row scanner) (ProjectTemplateImportReference, error) {
			ref := ProjectTemplateImportReference{Kind: projectDefinitionType}
			err := row.Scan(&ref.ID)
			return ref, err
		}, `SELECT DISTINCT type_id FROM records
			WHERE (tenant_id,project_id)=($1,$2) AND type_id=ANY($3::text[])`, scope.args(types)...)
		if err != nil {
			return nil, err
		}
	}
	if len(issueRelations) > 0 {
		relations, err := queryRows(ctx, scope.tx, func(row scanner) (ProjectTemplateImportReference, error) {
			ref := ProjectTemplateImportReference{Kind: projectDefinitionRelation}
			err := row.Scan(&ref.ID)
			return ref, err
		}, `SELECT relation_id FROM record_review_issues
			WHERE (tenant_id,project_id)=($1,$2) AND relation_id=ANY($3::text[])
			UNION SELECT relation_id FROM record_links
			WHERE (tenant_id,project_id)=($1,$2) AND relation_id=ANY($3::text[])`, scope.args(issueRelations)...)
		if err != nil {
			return nil, err
		}
		used = append(used, relations...)
	}
	reviewDependencies := retiredWorkItemTypeReuseClosure(current, offClosure, reviewRoots)
	for ref, component := range current {
		if !claimed[ref] {
			for _, dependency := range component.Dependencies {
				if reviewDependencies[dependency] {
					used = append(used, dependency)
				}
			}
		}
	}
	return retiredWorkItemTypeReuseClosure(current, offClosure, used), nil
}

func retiredWorkItemTypeReuseClosure(current map[ProjectTemplateImportReference]projectImportComponent,
	offClosure map[ProjectTemplateImportReference]bool, pending []ProjectTemplateImportReference,
) map[ProjectTemplateImportReference]bool {
	retained := make(map[ProjectTemplateImportReference]bool)
	for i := 0; i < len(pending); i++ {
		ref := pending[i]
		if !offClosure[ref] || retained[ref] {
			continue
		}
		retained[ref] = true
		pending = append(pending, current[ref].Dependencies...)
	}
	return retained
}

func (scope configScope) persistWorkItemTypeReuseComponents(ctx context.Context, id string, components []workItemTypeReuseComponent) error {
	if err := scope.exec(ctx, `UPDATE work_item_type_reuse_components SET claimed=false
		WHERE (tenant_id,target_project_id,reuse_id)=($1,$2,$3) AND claimed`, id); err != nil {
		return err
	}
	for _, component := range components {
		if err := scope.exec(ctx, `INSERT INTO work_item_type_reuse_components
			(tenant_id,target_project_id,reuse_id,kind,source_id,local_id,local_key,claimed)
			VALUES ($1,$2,$3,$4,$5,$6,$7,true) ON CONFLICT (tenant_id,target_project_id,reuse_id,kind,source_id)
			DO UPDATE SET claimed=true,local_id=excluded.local_id,local_key=excluded.local_key`, id, component.source.Kind, component.source.ID, component.local.ID, component.key); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) workItemTypeReuseDraftRevision(ctx context.Context) (int64, error) {
	var revision int64
	var published bool
	err := scope.tx.QueryRowContext(ctx, `SELECT draft.revision,
		EXISTS(SELECT 1 FROM project_config_revisions c
			WHERE (c.tenant_id,c.project_id,c.definition_draft_revision)=(draft.tenant_id,draft.project_id,draft.revision))
		FROM project_definition_drafts draft WHERE (draft.tenant_id,draft.project_id)=($1,$2)`,
		scope.args()...).Scan(&revision, &published)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err == nil && !published {
		return 0, conflict("work_item_type_reuse_local_draft", "项目存在未发布的定义草稿，复用更新将在草稿发布后继续")
	}
	return revision, err
}
