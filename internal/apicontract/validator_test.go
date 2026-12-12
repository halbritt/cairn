package apicontract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// schemaValidator checks JSON against the generated contract with an
// independent draft 2020-12 implementation. Component schemas become $defs.
type schemaValidator struct {
	defs   map[string]any
	strict bool
	mu     sync.Mutex
	cache  map[string]*jsonschema.Resolved
}

func newSchemaValidator(document []byte, strict bool) (*schemaValidator, error) {
	var parsed struct {
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(document, &parsed); err != nil {
		return nil, err
	}
	defs := parsed.Components.Schemas
	if strict {
		// Close generated Go struct schemas so a reply field the contract does
		// not describe fails. The published contract keeps responses open.
		closed := map[string]any{}
		for name, raw := range defs {
			schema := raw.(map[string]any)
			if _, open := schema["additionalProperties"]; !open && schema["x-go-type"] != nil {
				copy := map[string]any{"additionalProperties": false}
				for key, value := range schema {
					copy[key] = value
				}
				schema = copy
			}
			closed[name] = schema
		}
		defs = closed
	}
	// Resolve every definition up front so even an unused malformed
	// component fails the suite. Each request then needs only its own
	// transitive references, not a new copy of the entire contract.
	if _, err := resolveContractSchema(defs, map[string]any{}); err != nil {
		return nil, err
	}
	return &schemaValidator{defs: defs, strict: strict, cache: map[string]*jsonschema.Resolved{}}, nil
}

func (v *schemaValidator) Validate(schema any, body []byte) error {
	target, err := json.Marshal(schema)
	if err != nil {
		return err
	}
	key := string(target)
	v.mu.Lock()
	resolved, ok := v.cache[key]
	v.mu.Unlock()
	if !ok {
		resolved, err = resolveContractSchema(v.referencedDefs(schema), schema)
		if err != nil {
			return err
		}
		v.mu.Lock()
		v.cache[key] = resolved
		v.mu.Unlock()
	}
	var instance any
	if err := json.Unmarshal(body, &instance); err != nil {
		return err
	}
	return resolved.Validate(instance)
}

func resolveContractSchema(defs map[string]any, schema any) (*jsonschema.Resolved, error) {
	root := map[string]any{"$schema": "https://json-schema.org/draft/2020-12/schema", "$defs": defs, "allOf": []any{schema}}
	encoded, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	encoded = bytes.ReplaceAll(encoded, []byte("#/components/schemas/"), []byte("#/$defs/"))
	var parsed jsonschema.Schema
	if err := json.Unmarshal(encoded, &parsed); err != nil {
		return nil, fmt.Errorf("contract schema is not valid JSON Schema: %w", err)
	}
	resolved, err := parsed.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("contract schema does not resolve: %w", err)
	}
	return resolved, nil
}

// The generated contract uses plain component names. Fall back to the
// full set for other reference forms so the independent resolver remains
// responsible for validation.
func (v *schemaValidator) referencedDefs(schema any) map[string]any {
	found := map[string]any{}
	var visit func(any) bool
	visit = func(raw any) bool {
		switch x := raw.(type) {
		case []any:
			for _, item := range x {
				if !visit(item) {
					return false
				}
			}
		case map[string]any:
			for key, item := range x {
				if key == "$ref" {
					ref, ok := item.(string)
					name, local := strings.CutPrefix(ref, "#/components/schemas/")
					def, exists := v.defs[name]
					if !ok || !local || !exists || strings.ContainsAny(name, "~/%") {
						return false
					}
					if _, seen := found[name]; !seen {
						found[name] = def
						if !visit(def) {
							return false
						}
					}
				} else if strings.HasPrefix(key, "$") || !visit(item) {
					return false
				}
			}
		case string, float64, bool, nil:
		default:
			return false
		}
		return true
	}
	if !visit(schema) {
		return v.defs
	}
	return found
}

func TestComponentResolutionIncludesRecursiveAndUnusedSchemas(t *testing.T) {
	const document = `{"components":{"schemas":{"unused":{"type":"integer"},"node":{"type":"object","properties":{"next":{"$ref":"#/components/schemas/node"},"label":{"$ref":"#/components/schemas/text"}}},"text":{"type":"string"}}}}`
	v, err := newSchemaValidator([]byte(document), true)
	if err != nil {
		t.Fatal(err)
	}
	target := map[string]any{"$ref": "#/components/schemas/node"}
	if defs := v.referencedDefs(target); len(defs) != 2 || defs["text"] == nil || defs["node"] == nil {
		t.Fatalf("unexpected references: %v", defs)
	}
	if err := v.Validate(target, []byte(`{"next":{"label":"ok"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := v.Validate(target, []byte(`{"next":{"label":42}}`)); err == nil {
		t.Fatal("missed transitive validation error")
	}
	broken := strings.Replace(document, `"type":"integer"`, `"$ref":"#/components/schemas/absent"`, 1)
	if _, err := newSchemaValidator([]byte(broken), true); err == nil {
		t.Fatal("missed invalid unused schema")
	}
}
