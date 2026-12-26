package configengine

import "slices"

type SprintRelation struct {
	ID             string
	SprintIsSource bool
}

// SprintConfig keeps scope changes and reports on the same relation directions.
type SprintConfig struct {
	bySprintType map[string][]SprintRelation
	byRelation   map[string]SprintRelation
	byItemType   map[string]SprintRelation
}

func BuildSprintConfig(definition ProjectDefinition) SprintConfig {
	cfg := SprintConfig{
		bySprintType: make(map[string][]SprintRelation),
		byRelation:   make(map[string]SprintRelation),
		byItemType:   make(map[string]SprintRelation),
	}
	relations := indexBy(definition.Relations, func(rel Relation) string { return rel.ID })
	for _, kind := range definition.Types {
		if kind.Sprint == nil || len(kind.Sprint.ItemRelationIDs) == 0 {
			continue
		}
		for _, relID := range kind.Sprint.ItemRelationIDs {
			rel, exists := relations[relID]
			if !exists {
				continue
			}
			itemTypeID, ok := SprintItemRelationTarget(rel, kind.ID)
			if !ok {
				continue
			}
			entry := SprintRelation{ID: rel.ID, SprintIsSource: rel.SourceTypeID == kind.ID}
			cfg.bySprintType[kind.ID] = append(cfg.bySprintType[kind.ID], entry)
			cfg.byRelation[rel.ID] = entry
			cfg.byItemType[itemTypeID] = entry
		}
	}
	return cfg
}

func (c SprintConfig) Empty() bool {
	return len(c.bySprintType) == 0
}

func (c SprintConfig) HasType(typeID string) bool {
	_, ok := c.bySprintType[typeID]
	return ok
}

func (c SprintConfig) Relation(id string) (SprintRelation, bool) {
	rel, ok := c.byRelation[id]
	return rel, ok
}

func (c SprintConfig) ItemRelation(typeID string) (SprintRelation, bool) {
	rel, ok := c.byItemType[typeID]
	return rel, ok
}

func (c SprintConfig) SplitRelations(sprintTypeID string) (sourceRelIDs, targetRelIDs []string) {
	for _, rel := range c.bySprintType[sprintTypeID] {
		if rel.SprintIsSource {
			sourceRelIDs = append(sourceRelIDs, rel.ID)
		} else {
			targetRelIDs = append(targetRelIDs, rel.ID)
		}
	}
	return sourceRelIDs, targetRelIDs
}

func (c SprintConfig) TypeIDs() []string {
	ids := make([]string, 0, len(c.bySprintType))
	for id := range c.bySprintType {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
