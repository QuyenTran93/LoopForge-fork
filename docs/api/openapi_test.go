package apidocs

import (
	"bufio"
	"bytes"
	"regexp"
	"strings"
	"testing"

	"agentflow/internal/application"

	"github.com/goccy/go-yaml"
)

var pathParameterPattern = regexp.MustCompile(`\{[^}]+\}`)

func TestOpenAPICoversEveryPublicOperation(t *testing.T) {
	covered := map[string]bool{}
	operationIDs := map[string]bool{}
	scanner := bufio.NewScanner(bytes.NewReader(OpenAPI))
	currentPath := ""
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "  /") && strings.HasSuffix(line, ":") {
			currentPath = strings.TrimSuffix(strings.TrimSpace(line), ":")
			continue
		}
		trimmed := strings.TrimSpace(line)
		if currentPath != "" && strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "      ") {
			method := strings.TrimSuffix(trimmed, ":")
			switch method {
			case "get", "post", "put", "delete":
				covered[strings.ToUpper(method)+" "+normalizePath(currentPath)] = true
			}
		}
		if strings.HasPrefix(trimmed, "operationId:") {
			id := strings.TrimSpace(strings.TrimPrefix(trimmed, "operationId:"))
			if id == "" || operationIDs[id] {
				t.Fatalf("missing or duplicate operationId %q", id)
			}
			operationIDs[id] = true
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	for _, op := range application.PublicOperations() {
		key := op.Method + " " + normalizePath(op.Path)
		if !covered[key] {
			t.Errorf("OpenAPI does not cover %s (%s)", op.Name, key)
		}
	}
	if len(operationIDs) < len(application.PublicOperations()) {
		t.Fatalf("OpenAPI operations = %d, public manifest = %d", len(operationIDs), len(application.PublicOperations()))
	}
}

func TestOpenAPIExcludesInternalControlPlane(t *testing.T) {
	text := string(OpenAPI)
	for _, forbidden := range []string{"/signals:", "/api/otel/", "/leases", "sandbox-reclaim"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("OpenAPI contains internal control-plane marker %q", forbidden)
		}
	}
}

func normalizePath(path string) string {
	return pathParameterPattern.ReplaceAllString(path, "{}")
}

// The MCP tool schemas are derived from this file and silently fall back to
// untyped bodies when it does not parse, so a YAML error must fail here.
func TestOpenAPIIsValidYAML(t *testing.T) {
	var contract map[string]any
	if err := yaml.Unmarshal(OpenAPI, &contract); err != nil {
		t.Fatalf("openapi.yaml does not parse: %v", err)
	}
	if paths, _ := contract["paths"].(map[string]any); len(paths) == 0 {
		t.Fatal("openapi.yaml has no paths")
	}
}

// openAPISchemaKeywords are the keys a schema object of this contract uses;
// anything else in a schema is text cut off by an unquoted comma in an
// inline map (review 28a25e8d F8).
var openAPISchemaKeywords = map[string]bool{
	"type": true, "description": true, "items": true, "properties": true, "required": true, "enum": true,
	"format": true, "$ref": true, "additionalProperties": true, "maxItems": true, "minItems": true,
	"maxLength": true, "minLength": true, "minimum": true, "maximum": true, "default": true, "example": true,
	"examples": true, "oneOf": true, "anyOf": true, "allOf": true, "nullable": true, "pattern": true,
	"maxProperties": true, "minProperties": true, "readOnly": true, "writeOnly": true, "deprecated": true,
	"title": true, "const": true, "uniqueItems": true, "contentEncoding": true, "contentMediaType": true,
}

func TestOpenAPIBundleSchemasHaveNoStrayKeys(t *testing.T) {
	var doc map[string]any
	if err := yaml.Unmarshal(OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	schemas, _ := doc["components"].(map[string]any)["schemas"].(map[string]any)
	var walk func(path string, node any)
	walk = func(path string, node any) {
		m, ok := node.(map[string]any)
		if !ok {
			return
		}
		for key, value := range m {
			if !openAPISchemaKeywords[key] && !strings.HasPrefix(key, "x-") {
				t.Errorf("%s: unexpected schema key %q", path, key)
			}
			switch key {
			case "properties":
				props, _ := value.(map[string]any)
				for name, prop := range props {
					walk(path+"."+name, prop)
				}
			case "items", "additionalProperties":
				walk(path+"."+key, value)
			case "oneOf", "anyOf", "allOf":
				list, _ := value.([]any)
				for _, item := range list {
					walk(path+"."+key, item)
				}
			}
		}
	}
	found := 0
	for name, schema := range schemas {
		if strings.HasPrefix(name, "Bundle") {
			found++
			walk(name, schema)
		}
	}
	if found == 0 {
		t.Fatal("no Bundle schemas")
	}
	shared := schemas["BundleImportRequest"].(map[string]any)["properties"].(map[string]any)["target"].(map[string]any)["properties"].(map[string]any)["shared"].(map[string]any)
	if desc, _ := shared["description"].(string); !strings.Contains(desc, "role, rule, skill, sandbox profile and LOOP") || !strings.Contains(desc, "environment values") {
		t.Fatalf("target.shared description = %q", desc)
	}
	importOp := doc["paths"].(map[string]any)["/api/bundles/import"].(map[string]any)["post"].(map[string]any)
	if desc, _ := importOp["description"].(string); !strings.Contains(desc, "sandbox overwrite replaces the stored") || !strings.Contains(desc, "keeps no revision") {
		t.Fatalf("importBundle description must document that a sandbox overwrite keeps no revision: %q", desc)
	}
}

// An unquoted " #" starts a YAML comment and silently cuts a description off
// (review a3ae47c5 F20): the save warnings description must parse whole.
func TestOpenAPISaveWarningsDescriptionIsNotCutOff(t *testing.T) {
	var doc map[string]any
	if err := yaml.Unmarshal(OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	var walk func(node any)
	walk = func(node any) {
		switch v := node.(type) {
		case map[string]any:
			for key, value := range v {
				if s, ok := value.(string); ok && key == "description" && strings.HasPrefix(s, "Non-fatal save warnings") {
					found = true
					if !strings.HasSuffix(s, "(a fixed marker, never a branch name).") || !strings.Contains(s, "issue #N changed from X") {
						t.Errorf("save warnings description is cut off: %q", s)
					}
				}
				walk(value)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(doc)
	if !found {
		t.Fatal("save warnings description not found")
	}
}
