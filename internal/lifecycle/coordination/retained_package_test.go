package coordination

import (
	"encoding/json"
	"testing"
)

func TestRetainedPackageBootstrapSelectorFields(t *testing.T) {
	for _, extra := range []string{"package", "receipt", "receipt-and-package", "unknown"} {
		t.Run(extra, func(t *testing.T) {
			pin := map[string]string{"Path": "/fixture/manifest.json", "SHA256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
			association := map[string]any{"binding": pin, "argv": pin}
			if extra == "receipt-and-package" {
				association["receipt"], association["package"] = pin, pin
			} else {
				association[extra] = pin
			}
			raw, err := json.Marshal(map[string]any{"schema": "cairn.unit-bootstrap/2", "associations": map[string]any{"member": association}})
			if err != nil {
				t.Fatal(err)
			}
			tree, err := retainedPackageJSON(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := bootstrapExtensionKeys(tree); (err == nil) != (extra == "package" || extra == "receipt") {
				t.Fatalf("selector %s: %v", extra, err)
			}
		})
	}
}
