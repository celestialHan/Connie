package host

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCollaborationToolDescriptions(t *testing.T) {
	for _, keys := range []map[string][]string{toolKeys, workerToolKeys} {
		for _, spec := range specs(keys) {
			name := spec["name"].(string)
			description, _ := spec["description"].(string)
			if description == "" {
				t.Errorf("missing description for %s", name)
			}
			if name != "inbox" && name != "log" {
				continue
			}
			raw, err := json.Marshal(spec["inputSchema"])
			if err != nil {
				t.Fatal(err)
			}
			var schema struct {
				Properties map[string]struct{ Type, Description string }
			}
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			field := "after"
			if name == "inbox" {
				field = "offset"
				if !strings.Contains(description, "action=read") || !strings.Contains(description, "action=ack") {
					t.Errorf("missing inbox instructions: %s", description)
				}
			}
			cursor := schema.Properties[field]
			if cursor.Type != "string" || !strings.Contains(cursor.Description, "next_"+field) {
				t.Errorf("missing pagination instructions for %s: %s", name, raw)
			}
		}
	}
}
