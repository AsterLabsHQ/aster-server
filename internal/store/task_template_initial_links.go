package store

func validateTaskTemplateInitialLinks(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) error {
	_, err := firstInvalidTaskTemplateInitialLink(template, items, relations)
	return err
}

func firstInvalidTaskTemplateInitialLink(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) (TaskTemplateItem, error) {
	edges := make(map[Link]bool)
	for _, item := range template.Items {
		if len(item.InitialLinks) > 40 {
			return item, invalidTaskTemplateInitialLinks(item, "最多可配置 40 条创建时关联")
		}
		for _, link := range item.InitialLinks {
			relation, exists := relations[link.RelationID]
			if !exists {
				return item, invalidTaskTemplateInitialLinks(item, "须选择当前配置中的关联定义")
			}
			otherTypeID := template.ParentTypeID
			if link.TargetItemID != "" {
				other, exists := items[link.TargetItemID]
				if !exists || other.ID == item.ID {
					return item, invalidTaskTemplateInitialLinks(item, "须关联父项或同一模板中的其他工序")
				}
				otherTypeID = other.TypeID
			}
			edge := Link{RelationID: link.RelationID, SourceID: item.ID, TargetID: link.TargetItemID}
			sourceTypeID, targetTypeID := item.TypeID, otherTypeID
			switch link.Direction {
			case "forward":
			case "reverse":
				edge.SourceID, edge.TargetID = edge.TargetID, edge.SourceID
				sourceTypeID, targetTypeID = targetTypeID, sourceTypeID
			default:
				return item, invalidTaskTemplateInitialLinks(item, "须指定有效的正向或反向")
			}
			if relation.SourceTypeID != sourceTypeID || relation.TargetTypeID != targetTypeID {
				return item, invalidTaskTemplateInitialLinks(item, "所选方向的关联两端须匹配工序与被关联项的类型")
			}
			if edges[edge] {
				return item, invalidTaskTemplateInitialLinks(item, "同一条业务关联只能声明一次")
			}
			edges[edge] = true
		}
	}
	return TaskTemplateItem{}, nil
}

func invalidTaskTemplateInitialLinks(item TaskTemplateItem, message string) error {
	return invalid("invalid_task_template_initial_links", "工序「"+item.Title+"」的创建时关联"+message)
}
