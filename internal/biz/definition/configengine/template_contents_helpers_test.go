package configengine

import "testing"

// templateContentsFromDefinition builds template contents the way a published template carries
// them: a normalized definition, the project configuration materialized from it, and project content.
func templateContentsFromDefinition(t *testing.T, definition ProjectDefinition, taskTemplates []TaskTemplate) projectTemplateContents {
	t.Helper()
	definition.Revision = 1
	if err := normalizeProjectDefinition(&definition); err != nil {
		t.Fatalf("normalize definition: %v", err)
	}
	if err := validateProjectPublication(definition); err != nil {
		t.Fatalf("validate definition: %v", err)
	}
	config := materializeProjectDefinition(definition)
	config.TaskTemplates = taskTemplates
	return projectTemplateContents{config: config, definition: definition}
}
