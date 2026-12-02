package store

import "strings"

// PanoramaViewEditInput updates the caller's visible portion of saved settings.
// Omitted sections keep their existing value. An empty list clears the visible
// entries in its section, and an empty defaults object explicitly clears it.
type PanoramaViewEditInput struct {
	Revision                 PanoramaSettingsRevision          `json:"revision"`
	Name                     *string                           `json:"name,omitempty"`
	Sort                     *string                           `json:"sort,omitempty"`
	Sources                  *[]PanoramaViewSource             `json:"sources,omitempty"`
	Columns                  *[]PanoramaViewColumn             `json:"columns,omitempty"`
	DefaultOperations        *PanoramaViewOperations           `json:"defaultOperations,omitempty"`
	WorkloadTimelineDefaults *PanoramaWorkloadTimelineDefaults `json:"workloadTimelineDefaults,omitempty"`
}

func normalizePanoramaViewEdit(input PanoramaViewEditInput) (PanoramaViewEditInput, error) {
	if !ValidPanoramaSettingsRevision(input.Revision) {
		return PanoramaViewEditInput{}, invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if !configText(name, 120) {
			return PanoramaViewEditInput{}, invalid("invalid_panorama_view", "请提供有效的视图名称")
		}
		input.Name = &name
	}
	if input.Sort != nil {
		switch *input.Sort {
		case recordQueryCreatedDesc, recordQueryCreatedAsc, recordQueryTitleAsc, recordQueryTitleDesc:
		default:
			return PanoramaViewEditInput{}, invalid("invalid_panorama_view", "请选择有效的排序方式")
		}
	}
	if input.Sources != nil && len(*input.Sources) > 0 {
		sources, _, err := normalizePanoramaSourceMappings(*input.Sources, nil)
		if err != nil {
			return PanoramaViewEditInput{}, err
		}
		input.Sources = &sources
	}
	if input.Columns != nil && len(*input.Columns) > maxPanoramaColumns {
		return PanoramaViewEditInput{}, invalid("panorama_view_limit", "单次最多编辑 20 个映射列")
	}
	if input.DefaultOperations != nil {
		operations, err := normalizePanoramaOperations(*input.DefaultOperations)
		if err != nil {
			return PanoramaViewEditInput{}, err
		}
		input.DefaultOperations = &operations
	}
	if input.WorkloadTimelineDefaults != nil {
		defaults, err := normalizePanoramaWorkloadViewDefaults(input.WorkloadTimelineDefaults)
		if err != nil {
			return PanoramaViewEditInput{}, err
		}
		if defaults == nil {
			defaults = &PanoramaWorkloadTimelineDefaults{}
		}
		input.WorkloadTimelineDefaults = defaults
	}
	return input, nil
}
