//go:build !mobile

package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/pb33f/libopenapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServeOpenAPI pins the served spec artifact: OpenAPI 3.1, every
// route present, and additionalProperties: false stamped onto each
// strict request schema — the discovery-time counterpart of the
// 400 request.unknown_field contract. Runs against the real embedded
// docs, so a generator regression or a strictBodySchemas entry that
// stops matching the generated spec fails here, not on a client.
func TestServeOpenAPI(t *testing.T) {
	c, rec := newTestContext("")
	if err := serveOpenAPI(c); err != nil {
		t.Fatalf("serveOpenAPI: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var spec map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatalf("served spec is not valid JSON: %v", err)
	}
	if v, _ := spec["openapi"].(string); v != "3.1.0" {
		t.Errorf("openapi = %q, want 3.1.0", v)
	}
	paths, _ := spec["paths"].(map[string]any)
	if len(paths) < 100 {
		t.Errorf("paths = %d, expected the full route catalog (>= 100)", len(paths))
	}
	components, _ := spec["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	if len(schemas) == 0 {
		t.Fatal("no components.schemas in served spec")
	}
	for _, name := range strictBodySchemas {
		schema, ok := schemas[name].(map[string]any)
		if !ok {
			t.Errorf("strict schema %s missing", name)
			continue
		}
		if ap, ok := schema["additionalProperties"].(bool); !ok || ap {
			t.Errorf("%s additionalProperties = %v, want false", name, schema["additionalProperties"])
		}
	}

	// Structural validity: build the full 3.1 model with a spec-aware
	// parser, so a generator or stamping regression that still yields
	// well-formed JSON — a dangling $ref, a malformed operation — fails
	// here instead of on a spec-reading client.
	doc, err := libopenapi.NewDocument(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("libopenapi rejected the served spec: %v", err)
	}
	model, err := doc.BuildV3Model()
	if err != nil {
		t.Fatalf("spec model error: %v", err)
	}
	if got := model.Model.Paths.PathItems.Len(); got != len(paths) {
		t.Errorf("modeled paths = %d, served paths = %d", got, len(paths))
	}
}

// TestOpenAPI_RequiredBodies: each body below is one schema with its required
// fields, so a JSON Schema validator accepts a valid body and refuses an
// incomplete one.
func TestOpenAPI_RequiredBodies(t *testing.T) {
	c, rec := newTestContext("")
	require.NoError(t, serveOpenAPI(c))
	require.Equal(t, http.StatusOK, rec.Code)
	var spec struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Required []string `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &spec))
	for path, want := range map[string]struct {
		schema   string
		required []string
	}{
		"/children/{childId}/acl/remove":    {"api.ACLRemoveRequest", []string{"identities"}},
		"/children/{childId}/acl/ownership": {"api.ACLOwnershipRequest", []string{"newOwner", "oldOwnerPerm"}},
		"/auth/derive":                      {"api.AuthDeriveRequest", []string{"mnemonic"}},
		"/auth/pair":                        {"api.AuthPairStartRequest", []string{"mode"}},
		"/auth/pair/{id}/code":              {"api.PairCodeRequest", []string{"code"}},
		"/devices/pair":                     {"api.DevicePairStartRequest", []string{"mode"}},
		"/tokens":                           {"api.TokenRequest", []string{"name"}},
		"/keys":                             {"api.KeyCreateRequest", []string{"name"}},
		"/key-requests":                     {"api.KeyRequestCreate", []string{"app", "name"}},
		"/key-requests/{id}/collect":        {"api.KeyCollectRequest", []string{"secret"}},
	} {
		var op struct {
			RequestBody struct {
				Content map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		}
		require.NoError(t, json.Unmarshal(spec.Paths[path]["post"], &op), path)
		body := op.RequestBody.Content["application/json"].Schema
		assert.Equal(t, "#/components/schemas/"+want.schema, body["$ref"], path)
		assert.NotContains(t, body, "oneOf", path)
		assert.ElementsMatch(t, want.required, spec.Components.Schemas[want.schema].Required, want.schema)
	}
}
