package event

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestEventCatalogOpenDataSchemas(t *testing.T) {
	var check func(string, any)
	check = func(path string, value any) {
		switch node := value.(type) {
		case map[string]any:
			for key, child := range node {
				if (key == "additionalProperties" || key == "unevaluatedProperties") && child == false {
					t.Errorf("%s/%s closes event data", path, key)
				}
				check(path+"/"+key, child)
			}
		case []any:
			for i, child := range node {
				check(fmt.Sprintf("%s/%d", path, i), child)
			}
		}
	}
	for _, event := range EventCatalog() {
		// Inspect the published JSON shape, including typed slices of schemas.
		raw, err := json.Marshal(event.DataSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		check(event.Type+"/dataSchema", schema)
	}
}
