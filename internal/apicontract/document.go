package apicontract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/types"
	"sort"
	"strings"

	"github.com/halbritt/cairn/localapi"
)

// EnvelopeSchema is the only response envelope schema the API emits.
const EnvelopeSchema = "cairn.response/1"

// Document is the generated OpenAPI 3.1 contract.
type Document map[string]any

// Build assembles the contract for the extracted source.
func Build(source *Source) (Document, error) {
	r := newReflector()
	paths := map[string]any{}
	var unclassified []string
	served := map[string]bool{}
	for _, route := range source.Routes {
		// encoding/json also accepts a top-level null as the zero request. The
		// reserved protocol guard is verified and stripped before decoding, so
		// only the top-level accepted view carries it.
		requestSchema := nullable(withProtocolGuard(r, r.schema(route.Request, accepted)))
		canonicalRequest := r.schema(route.Request, canonical)
		responseSchema := r.schema(route.Response, canonical)
		for _, operation := range route.Operations {
			served[operation] = true
			properties := canonicalProperties(r, route.Request)
			retry, ok := retryClass(operation, properties)
			if !ok {
				unclassified = append(unclassified, operation)
			}
			allowed, classified := localapi.RemoteOperation(operation)
			remote := "denied"
			if !classified {
				remote = "unclassified"
			} else if allowed {
				remote = "allowed"
			} else if localapi.RemoteSessionOperation(operation) {
				remote = "session"
			}
			roles := []string{"agent", "observer"}
			remoteRoles := []string{}
			if remote == "session" {
				remoteRoles = []string{"agent"}
			}
			if remote == "allowed" {
				remoteRoles = []string{"agent"}
				for _, other := range localapi.RemoteRoleOperations() {
					if other == operation {
						remoteRoles = []string{"agent", "observer"}
					}
				}
			}
			sessionHeaders := "optional"
			if strings.HasPrefix(operation, "agent-") || operation == "session-direct-wake-observe" {
				sessionHeaders = "forbidden"
			}
			parameters := []any{
				map[string]any{"$ref": "#/components/parameters/AgentID"},
				map[string]any{"$ref": "#/components/parameters/ExecutionID"},
				map[string]any{"$ref": "#/components/parameters/Protocol"},
				map[string]any{"$ref": "#/components/parameters/RelayProtocol"},
				map[string]any{"$ref": "#/components/parameters/ClientDiagnostics"},
			}
			if operation == "expand" {
				parameters = append(parameters, map[string]any{"$ref": "#/components/parameters/SourceOpening"})
			}
			switch operation {
			case "create", "edit", "revise", "append", "replace", "set-sections", "cite", "supersede", "workstream-checkpoint":
				parameters = append(parameters, map[string]any{"$ref": "#/components/parameters/Writer"})
			}
			paths["/v1/"+operation] = map[string]any{"post": map[string]any{
				"operationId": operation,
				"requestBody": map[string]any{
					"required":    true,
					"description": "Exactly one JSON value. Accepted input: unknown fields are refused; absent and null fields decode as zero values; keys match case-insensitively (encoding/json). Send the canonical shape.",
					"content":     map[string]any{"application/json": map[string]any{"schema": requestSchema}},
				},
				"parameters": parameters,
				"responses": map[string]any{
					"200": map[string]any{
						"description": "Success envelope",
						"content":     map[string]any{"application/json": map[string]any{"schema": successEnvelope(r, source.Envelope, responseSchema)}},
					},
					"default": map[string]any{"$ref": "#/components/responses/Error"},
				},
				"x-cairn-canonical-request":          canonicalRequest,
				"x-cairn-go-types":                   map[string]string{"request": route.Request.String(), "response": route.Response.String()},
				"x-cairn-request-limit-bytes":        localapi.RequestBodyLimit(operation),
				"x-cairn-remote":                     remote,
				"x-cairn-remote-roles":               remoteRoles,
				"x-cairn-local-roles":                roles,
				"x-cairn-requires-local-destination": route.RequiresLocalDestination,
				"x-cairn-session-headers":            sessionHeaders,
				"x-cairn-retry":                      retry,
				"x-cairn-source":                     route.File,
			}}
		}
	}
	for _, spec := range localapi.Operations() {
		if !served[spec.Name] {
			unclassified = append(unclassified, spec.Name+" (stale entry)")
		}
	}
	if len(unclassified) > 0 {
		sort.Strings(unclassified)
		return nil, fmt.Errorf("operations without a retry classification: %s", strings.Join(unclassified, ", "))
	}
	for path, item := range paths {
		if item.(map[string]any)["post"].(map[string]any)["x-cairn-remote"] == "unclassified" {
			return nil, fmt.Errorf("%s has no remote allowlist decision", path)
		}
	}
	documented := map[string]bool{"Authorization": true, "Cairn-Agent-ID": true, "Cairn-Execution-ID": true, localapi.WriterHeader: true, localapi.ProtocolHeader: true, localapi.RelayProtocolHeader: true, localapi.ClientDiagnosticsHeader: true, localapi.SourceOpeningHeader: true}
	for _, header := range source.Headers {
		if !documented[header] {
			return nil, fmt.Errorf("request header %s is read by the server but not documented", header)
		}
	}
	envelope := r.schema(source.Envelope, canonical)
	if r.err != nil {
		return nil, r.err
	}
	errorEnvelope := map[string]any{
		"allOf": []any{envelope, map[string]any{
			"properties": map[string]any{
				"schema": map[string]any{"const": EnvelopeSchema},
				"ok":     map[string]any{"const": false},
				"status": map[string]any{"type": "string", "description": "Error code; see x-cairn-errors. Clients treat an unknown code as a refusal with that code."},
			},
			"not": map[string]any{"required": []string{"data"}},
		}},
	}
	var codes []any
	seenCodes := map[ErrorCode]bool{}
	for _, code := range source.Errors {
		if !seenCodes[code] {
			seenCodes[code] = true
			codes = append(codes, code)
		}
	}
	document := Document{
		"openapi":           "3.1.0",
		"jsonSchemaDialect": "https://json-schema.org/draft/2020-12/schema",
		"info": map[string]any{
			"title":       "Cairn agent API",
			"version":     EnvelopeSchema,
			"description": "Generated from localapi by internal/apicontract (make contract). Do not edit by hand. See docs/api-contract.md for semantics the schema cannot express.",
		},
		"servers": []any{
			map[string]any{"url": "http://cairn", "description": "Local Unix socket (~/.local/share/cairn/api.sock); the host name is ignored"},
			map[string]any{"url": "https://{host}", "description": "Central network listener (cairn serve --listen) reached through a relay; remote machine profiles only", "variables": map[string]any{"host": map[string]any{"default": "central.example.ts.net:8789"}}},
		},
		"security": []any{map[string]any{"bearer": []string{}}},
		"paths":    paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{"bearer": map[string]any{
				"type": "http", "scheme": "bearer",
				"description": "Authorization: Bearer <profile token>, at most 512 bytes. The token's configured profile fixes principal, collection, role (agent|observer) and destination (local|hosted); no request field can change them.",
			}},
			"parameters": map[string]any{
				"AgentID":           map[string]any{"name": "Cairn-Agent-ID", "in": "header", "required": false, "schema": map[string]any{"type": "string", "format": "uuid"}, "description": "Registered session UUID. Send together with Cairn-Execution-ID to act as that session's inbox; forbidden on agent-* directory operations."},
				"SourceOpening":     map[string]any{"name": localapi.SourceOpeningHeader, "in": "header", "required": false, "schema": map[string]any{"type": "string", "enum": []string{"1"}}, "description": "Response reader preserves source_opening. Required only when a partial note read returns an opening. Missing: 426 PROTOCOL_UNSUPPORTED before charging or cached delivery. Duplicate or any other value: 400 INVALID_REQUEST. Relays forward, never originate. Grants no authority; excluded from request identity."},
				"Protocol":          map[string]any{"name": localapi.ProtocolHeader, "in": "header", "required": false, "schema": map[string]any{"type": "string", "pattern": "^[1-9][0-9]{0,3}$"}, "description": "Wire protocol the client speaks: one canonical decimal value. Absent means protocol 1, or defers to the body guard. Malformed or duplicate: 400 INVALID_REQUEST. Outside the server's range: 426 PROTOCOL_UNSUPPORTED. Checked after authentication and before any effect; never affects authority."},
				"RelayProtocol":     map[string]any{"name": localapi.RelayProtocolHeader, "in": "header", "required": false, "schema": map[string]any{"type": "string", "pattern": "^[1-9][0-9]{0,3}$"}, "description": "Set by the relay to its own protocol, overwriting any client value; diagnostic only. Malformed: 400 INVALID_REQUEST."},
				"ClientDiagnostics": map[string]any{"name": localapi.ClientDiagnosticsHeader, "in": "header", "required": false, "schema": map[string]any{"type": "string", "maxLength": 4096, "pattern": "^[A-Za-z0-9_-]*$"}, "description": "Optional transport-only declaration of the calling client: unpadded base64url of one JSON object of schema " + localapi.ClientDiagnosticsSchema + " (at most 4096 encoded and 3072 decoded bytes). A reported claim, never identity: it selects no principal, machine, session or operation and never changes admission, bodies, retries or mutation identity. Missing, duplicate, oversized or invalid declarations are counted and ignored, not refused. Recorded only for authenticated requests, in memory, for the current server process; read back with POST /v1/clients."},
				"Writer":            map[string]any{"name": localapi.WriterHeader, "in": "header", "required": false, "schema": map[string]any{"type": "string", "maxLength": 1024, "pattern": "^[A-Za-z0-9_-]+$"}, "description": "Session a managed client writes ordinary memory for: unpadded base64url of one JSON object with agent_id and execution_id, or native_session_id alone; lifecycle capture adds finalization. Selects a session registered to the authenticated profile in the collection of the write; not a credential. In a campaign with a documentarian, repository-wide guidance written for a worker session is saved as a proposal and the reply carries a documentarian object. An agent_id not registered to the profile: 404 NOT_FOUND on the write. A replaced or ended execution, or an ended conversation of a campaign member: 409 STALE_SESSION. A native_session_id with no registration keeps the ordinary write; one that names several live sessions is 400 INVALID_REQUEST. Never sent with session headers. Malformed or duplicate: 400 INVALID_REQUEST. Excluded from request identity; a routed receipt is given only to its own writer."},
				"ExecutionID":       map[string]any{"name": "Cairn-Execution-ID", "in": "header", "required": false, "schema": map[string]any{"type": "string", "format": "uuid"}, "description": "Current execution UUID of the session named by Cairn-Agent-ID. A replaced or restored execution is refused with STALE_SESSION."},
			},
			"responses": map[string]any{"Error": map[string]any{
				"description": "Error envelope. HTTP status and code pairs are listed in x-cairn-errors.",
				"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}},
			}},
			"schemas": withError(r.schemas, errorEnvelope),
		},
		"x-cairn-errors":               codes,
		"x-cairn-store-codes":          source.StoreCodes,
		"x-cairn-default-error-status": source.DefaultCode,
		"x-cairn-request-headers":      source.Headers,
		"x-cairn-limits": map[string]any{
			"authorization-token-bytes": 512,
			"response-body-bytes":       localapi.ResponseBodyLimit,
			"max-request-body-bytes":    localapi.MaxRequestBodyLimit,
			"request-timeout-seconds":   30,
		},
		"x-cairn-retry-classes": retryClasses,
		"x-cairn-protocol": map[string]any{
			"min": localapi.Protocol.Min, "current": localapi.Protocol.Current,
			"header": localapi.ProtocolHeader, "relay-header": localapi.RelayProtocolHeader,
			"body-field": localapi.BodyProtocolField,
			"policy":     "docs/api-compatibility.md",
		},
	}
	return document, nil
}

// withProtocolGuard returns the top-level accepted request with the reserved
// protocol guard field, which serveJSON verifies and strips before decoding.
func withProtocolGuard(r *reflector, schema map[string]any) map[string]any {
	component := schema
	if ref, ok := schema["$ref"].(string); ok {
		component, _ = r.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
	}
	if component == nil || component["type"] != "object" {
		return schema
	}
	copy := map[string]any{}
	for key, value := range component {
		copy[key] = value
	}
	properties := map[string]any{localapi.BodyProtocolField: map[string]any{"type": "integer", "minimum": 1, "maximum": 9999, "description": "Reserved client minimum protocol guard; requires canonical decimal integer syntax, verified and removed before decoding. Older servers refuse it as an unknown field."}}
	for name, property := range component["properties"].(map[string]any) {
		properties[name] = property
	}
	copy["properties"] = properties
	return copy
}

func withError(schemas map[string]any, errorEnvelope map[string]any) map[string]any {
	out := map[string]any{"Error": errorEnvelope}
	for name, schema := range schemas {
		out[name] = schema
	}
	return out
}

// successEnvelope retains the real envelope's fields and requiredness, then
// specializes the otherwise-untyped data field for this operation.
func successEnvelope(r *reflector, envelope types.Type, data map[string]any) map[string]any {
	schema := r.schema(envelope, canonical)
	if ref, ok := schema["$ref"].(string); ok {
		schema = r.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
	}
	result := map[string]any{}
	for key, value := range schema {
		result[key] = value
	}
	properties := map[string]any{}
	for key, value := range schema["properties"].(map[string]any) {
		properties[key] = value
	}
	properties["schema"] = map[string]any{"const": EnvelopeSchema}
	properties["ok"] = map[string]any{"const": true}
	properties["status"] = map[string]any{"const": "OK"}
	properties["data"] = data
	required := append([]string{}, schema["required"].([]string)...)
	required = append(required, "data")
	sort.Strings(required)
	result["properties"], result["required"] = properties, required
	return result
}

// canonicalProperties lists the top-level JSON names of a request type.
func canonicalProperties(r *reflector, t types.Type) map[string]bool {
	properties := map[string]bool{}
	schema := r.schema(t, canonical)
	if ref, ok := schema["$ref"].(string); ok {
		schema, _ = r.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
	}
	if fields, ok := schema["properties"].(map[string]any); ok {
		for name := range fields {
			properties[name] = true
		}
	}
	return properties
}

// Marshal renders the document deterministically.
func (d Document) Marshal() ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(d); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// Generate loads the localapi source at dir and renders the contract.
func Generate(dir string) ([]byte, error) {
	source, err := Load(dir)
	if err != nil {
		return nil, err
	}
	document, err := Build(source)
	if err != nil {
		return nil, err
	}
	return document.Marshal()
}
