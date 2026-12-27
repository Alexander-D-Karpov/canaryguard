// Команда openapi30 преобразует схему генератора из OpenAPI 3.1 в 3.0,
// исключает внутренние методы, указывает права из proto и добавляет пути для файлов.
package main

import (
	"fmt"
	"log"
	"maps"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

const schemaRef = "#/components/schemas/"

func main() {
	if len(os.Args) != 3 {
		log.Fatal("usage: openapi30 <generated.yaml> <files.yaml>")
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		log.Fatal(err)
	}
}

func run(path, filesPath string) error {
	doc, err := read(path)
	if err != nil {
		return err
	}
	files, err := read(filesPath)
	if err != nil {
		return err
	}
	downgrade(doc)
	doc["openapi"] = "3.0.3"
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		return fmt.Errorf("%s has no paths", path)
	}
	if err := applyScopes(paths); err != nil {
		return err
	}
	maps.Copy(paths, files)
	dropUnusedSchemas(doc)
	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

func read(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	return doc, yaml.Unmarshal(raw, &doc)
}

func applyScopes(paths map[string]any) error {
	for path, item := range paths {
		scope, err := scopeOf(path)
		if err != nil {
			return err
		}
		if scope == "internal" {
			delete(paths, path)
			continue
		}
		op, ok := item.(map[string]any)["post"].(map[string]any)
		if !ok {
			return fmt.Errorf("%s: no post operation", path)
		}
		op["security"] = security(scope)
		if scope != "public" {
			text, _ := op["description"].(string)
			op["description"] = strings.TrimSpace(text + "\n\nПраво " + scope + ".")
		}
	}
	return nil
}

func scopeOf(path string) (string, error) {
	name := protoreflect.FullName(strings.ReplaceAll(strings.TrimPrefix(path, "/"), "/", "."))
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	scope, _ := proto.GetExtension(d.Options(), v1.E_Scope).(string)
	if scope == "" {
		return "", fmt.Errorf("%s: no scope", path)
	}
	return scope, nil
}

func security(scope string) []any {
	by := func(names ...string) []any {
		out := []any{}
		for _, n := range names {
			out = append(out, map[string]any{n: []any{}})
		}
		return out
	}
	switch scope {
	case "public":
		return by()
	case "telemetry:write":
		return by("run")
	case "jobs:execute":
		return by("key")
	default:
		return by("key", "session")
	}
}

func dropUnusedSchemas(doc map[string]any) {
	components, _ := doc["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	used := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if name := strings.TrimPrefix(ref, schemaRef); !used[name] {
					used[name] = true
					walk(schemas[name])
				}
			}
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc["paths"])
	for name := range schemas {
		if !used[name] {
			delete(schemas, name)
		}
	}
}

func downgrade(v any) {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			downgrade(item)
		}
	case map[string]any:
		if examples, ok := v["examples"].([]any); ok && len(examples) > 0 {
			v["example"] = examples[0]
			delete(v, "examples")
		}
		if value, ok := v["const"]; ok {
			v["enum"] = []any{value}
			delete(v, "const")
		}
		if types, ok := v["type"].([]any); ok && len(types) == 2 && types[1] == "null" {
			v["type"] = types[0]
			v["nullable"] = true
		}
		if variants, ok := v["oneOf"].([]any); ok {
			nullable(v, variants)
		}
		for _, child := range v {
			downgrade(child)
		}
	}
}

// nullable заменяет вариант {type: "null"} признаком nullable.
func nullable(schema map[string]any, variants []any) {
	var rest []any
	for _, variant := range variants {
		if m, ok := variant.(map[string]any); !ok || m["type"] != "null" {
			rest = append(rest, variant)
		}
	}
	if len(rest) == len(variants) {
		return
	}
	schema["nullable"] = true
	schema["oneOf"] = rest
	if len(rest) != 1 {
		return
	}
	only, ok := rest[0].(map[string]any)
	if !ok {
		return
	}
	delete(schema, "oneOf")
	maps.Copy(schema, only)
}
