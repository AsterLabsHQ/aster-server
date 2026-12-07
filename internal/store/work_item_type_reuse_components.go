package store

import "context"

type workItemTypeReuseComponent struct {
	source, local ProjectTemplateImportReference
	key           string
	claimed       bool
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
