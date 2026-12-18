// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// ─── The skills folder ───────────────────────────────────────────────────────

var frontmatterPattern = regexp.MustCompile(`(?s)\A---\n(.*?)\n---\n`)

// skills/ is laid out for the `skills` command line tool, which installs
// from it (`npx skills add <this repository>`): one folder per skill, with a
// SKILL.md in the form the Agent Skills specification (agentskills.io) asks
// for. The tool and the agents rely on that form.
func TestSkills_FollowTheSpecification(t *testing.T) {
	entries, err := os.ReadDir("skills")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, entry := range entries {
		// Nothing but skill folders: a file here would be published as part
		// of none, and a folder without SKILL.md is not a skill.
		if !entry.IsDir() {
			t.Errorf("skills/%s: the folder holds skill folders only", entry.Name())
			continue
		}
		folder := filepath.Join("skills", entry.Name())
		data, err := os.ReadFile(filepath.Join(folder, "SKILL.md"))
		if err != nil {
			t.Errorf("%s has no SKILL.md", folder)
			continue
		}
		found++
		match := frontmatterPattern.FindSubmatch(data)
		if match == nil {
			t.Errorf("%s/SKILL.md does not start with a YAML frontmatter", folder)
			continue
		}
		var front struct {
			Name          string            `json:"name"`
			Description   string            `json:"description"`
			License       string            `json:"license"`
			Compatibility string            `json:"compatibility"`
			Metadata      map[string]string `json:"metadata"`
			AllowedTools  string            `json:"allowed-tools"`
		}
		if err := yaml.UnmarshalStrict(match[1], &front); err != nil {
			t.Errorf("%s/SKILL.md: frontmatter: %v", folder, err)
			continue
		}
		if front.Name != entry.Name() {
			t.Errorf("%s/SKILL.md: the name of a skill is the name of its folder, got %q", folder, front.Name)
		}
		if !regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`).MatchString(front.Name) || len(front.Name) > 64 {
			t.Errorf("%s/SKILL.md: name %q must be at most 64 lower-case letters, digits and single hyphens", folder, front.Name)
		}
		if front.Description == "" || len(front.Description) > 1024 {
			t.Errorf("%s/SKILL.md: the description must have 1 to 1024 characters, has %d", folder, len(front.Description))
		}
		if len(front.Compatibility) > 500 {
			t.Errorf("%s/SKILL.md: compatibility must have at most 500 characters, has %d", folder, len(front.Compatibility))
		}
		if lines := strings.Count(string(data), "\n"); lines > 500 {
			t.Errorf("%s/SKILL.md has %d lines: the specification asks to keep it under 500", folder, lines)
		}
		// The files SKILL.md points at exist, one level below it.
		references := regexp.MustCompile("\\]\\(([^)#:]+)\\)|`((?:references|assets|scripts)/[^`\\s]+)`")
		for _, link := range references.FindAllSubmatch(data, -1) {
			target := string(link[1]) + string(link[2])
			if _, err := os.Stat(filepath.Join(folder, filepath.FromSlash(target))); err != nil {
				t.Errorf("%s/SKILL.md refers to %s, which does not exist", folder, target)
			}
		}
	}
	if found == 0 {
		t.Fatal("expected at least one skill in skills/")
	}
}

// The skill that builds graphs reads service descriptors, which the skill
// that describes services writes. Its summary of the format must name every
// key a descriptor has: a key it does not mention is one an agent building a
// graph would not know how to use.
func TestSkills_GraphSkillKnowsTheKeysOfADescriptor(t *testing.T) {
	schema, err := os.ReadFile(filepath.Join("skills", "describe-service", "assets", "service.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Properties map[string]any `json:"properties"`
	}
	if err := yaml.Unmarshal(schema, &document); err != nil {
		t.Fatal(err)
	}
	summary, err := os.ReadFile(filepath.Join("skills", "build-service-graph", "references", "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(document.Properties) < 8 {
		t.Fatalf("expected the properties of a service descriptor, found %d", len(document.Properties))
	}
	for key := range document.Properties {
		if !strings.Contains(string(summary), "`"+key+"`") {
			t.Errorf("skills/build-service-graph/references/brief.md does not mention the key %q of a service descriptor", key)
		}
	}
}

// ─── What the skill teaches is true of this build ────────────────────────────

var yamlBlockPattern = regexp.MustCompile("(?s)```yaml\n(.*?)```")

// skillDocuments returns the Markdown files of the skills: path to content.
func skillDocuments(t *testing.T) map[string]string {
	t.Helper()
	documents := map[string]string{}
	err := filepath.WalkDir("skills", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		documents[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return documents
}

// Every YAML block of the skills is checked as what it is: a graph is
// validated; a list of nodes is validated inside a graph; a brief, a service
// descriptor or a model catalog is checked against its JSON Schema. An agent copies these blocks: one
// that this build refuses would teach it a mistake.
func TestSkill_YAMLBlocksAreValid(t *testing.T) {
	graphs, fragments, documents := 0, 0, 0
	for path, text := range skillDocuments(t) {
		for i, match := range yamlBlockPattern.FindAllStringSubmatch(text, -1) {
			block := match[1]
			where := path + ", YAML block " + string(rune('0'+(i+1)/10)) + string(rune('0'+(i+1)%10))
			var keys map[string]any
			_ = yaml.Unmarshal([]byte(block), &keys)
			switch {
			case strings.HasPrefix(block, "- type:"):
				// Nodes: checked as the body of a sequence. The graph has an
				// output, so that the nodes that need one (vad) are accepted.
				graph := "input:\n  kind: http\noutput:\n  kind: stdout\nflow:\n  type: sequence\n  nodes:\n" + indent(block, "    ")
				if err := validateConfig(writeGraph(t, graph), nil, &strings.Builder{}); err != nil {
					t.Errorf("%s (nodes): %v", where, err)
				}
				fragments++
			case keys["flow"] != nil:
				if err := validateConfig(writeGraph(t, block), nil, &strings.Builder{}); err != nil {
					t.Errorf("%s (graph): %v", where, err)
				}
				graphs++
			case isCatalog(keys):
				for _, problem := range checkCatalogDocument(t, keys) {
					t.Errorf("%s (model catalog): %s", where, problem)
				}
				documents++
			case keys["tasks"] != nil:
				for _, problem := range checkDocument(t, briefSchema, keys, false) {
					t.Errorf("%s (brief): %s", where, problem)
				}
				documents++
			case keys["protocol"] != nil:
				for _, problem := range checkDocument(t, serviceSchema, keys, false) {
					t.Errorf("%s (service descriptor): %s", where, problem)
				}
				documents++
			case keys["outputs"] != nil:
				// The outputs section of a graph, on its own.
				graph := "input:\n  kind: http\nflow:\n  type: service\n  config: {kind: transform, spec: {expr: 'body'}}\n" + block
				if err := validateConfig(writeGraph(t, graph), nil, &strings.Builder{}); err != nil {
					t.Errorf("%s (outputs): %v", where, err)
				}
				fragments++
			default:
				t.Errorf("%s: a YAML block this test does not know how to check:\n%s", where, block)
			}
		}
	}
	if graphs < 1 || fragments < 15 || documents < 4 {
		t.Fatalf("expected to find the YAML blocks of the skill: %d graphs, %d fragments, %d documents", graphs, fragments, documents)
	}
}

// ─── The documents of the skills, against their schemas ─────────────────────
//
// The brief, the service descriptor and the model catalog are defined by the
// JSON Schemas shipped with the skills: no code of the application reads
// these documents yet (the dry run will). Until it does, the examples the
// skills show and the catalog they ship are checked here, with the small
// part of JSON Schema those schemas use.

const (
	briefSchema   = "skills/build-service-graph/assets/brief.schema.json"
	serviceSchema = "skills/describe-service/assets/service.schema.json"
	catalogSchema = "skills/describe-service/assets/model-catalog.schema.json"
)

func readSchema(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := yaml.Unmarshal(data, &schema); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return schema
}

// checkDocument returns what in a document does not agree with a schema.
// Without its name, a document is checked as the service template of a
// catalog: a descriptor that has no name yet.
func checkDocument(t *testing.T, schemaPath string, document any, template bool) []string {
	t.Helper()
	root := readSchema(t, schemaPath)
	var problems []string
	var check func(schema map[string]any, value any, where string)
	check = func(schema map[string]any, value any, where string) {
		if ref, ok := schema["$ref"].(string); ok {
			target, ok := root["$defs"].(map[string]any)[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
			if !ok {
				t.Fatalf("%s: %s not found", schemaPath, ref)
			}
			schema = target
		}
		for keyword := range schema {
			switch keyword {
			case "$schema", "$id", "$defs", "$ref", "title", "description", "type", "properties", "required",
				"additionalProperties", "items", "enum", "pattern", "minItems", "minLength":
			default:
				t.Fatalf("%s: the keyword %q is not one this test knows how to check", schemaPath, keyword)
			}
		}
		if allowed, ok := schema["enum"].([]any); ok {
			found := false
			for _, option := range allowed {
				found = found || option == value
			}
			if !found {
				problems = append(problems, fmt.Sprintf("%s: %v is not one of %v", where, value, allowed))
			}
		}
		switch schema["type"] {
		case "object":
			object, ok := value.(map[string]any)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: must be a map", where))
				return
			}
			properties, _ := schema["properties"].(map[string]any)
			for _, name := range asList(schema["required"]) {
				if _, ok := object[name.(string)]; !ok && !(template && where == "$" && name == "name") {
					problems = append(problems, fmt.Sprintf("%s: %s is required", where, name))
				}
			}
			for key, item := range object {
				if property, ok := properties[key].(map[string]any); ok {
					check(property, item, where+"."+key)
				} else if extra, ok := schema["additionalProperties"].(map[string]any); ok {
					check(extra, item, where+"."+key)
				} else if schema["additionalProperties"] == false {
					problems = append(problems, fmt.Sprintf("%s: the key %q does not exist", where, key))
				}
			}
		case "array":
			list, ok := value.([]any)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: must be a list", where))
				return
			}
			if least, ok := schema["minItems"].(float64); ok && float64(len(list)) < least {
				problems = append(problems, fmt.Sprintf("%s: at least %v needed", where, least))
			}
			if items, ok := schema["items"].(map[string]any); ok {
				for i, item := range list {
					check(items, item, fmt.Sprintf("%s[%d]", where, i))
				}
			}
		case "string":
			text, ok := value.(string)
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: must be text, is %v", where, value))
				return
			}
			if least, ok := schema["minLength"].(float64); ok && float64(len(text)) < least {
				problems = append(problems, fmt.Sprintf("%s: is empty", where))
			}
			if pattern, ok := schema["pattern"].(string); ok && !regexp.MustCompile(pattern).MatchString(text) {
				problems = append(problems, fmt.Sprintf("%s: %q does not match %s", where, text, pattern))
			}
		case "integer", "number":
			number, ok := value.(float64)
			if !ok || (schema["type"] == "integer" && number != float64(int64(number))) {
				problems = append(problems, fmt.Sprintf("%s: must be a %s, is %v", where, schema["type"], value))
			}
		case "boolean":
			if _, ok := value.(bool); !ok {
				problems = append(problems, fmt.Sprintf("%s: must be true or false, is %v", where, value))
			}
		}
	}
	check(root, document, "$")
	return problems
}

// checkCatalogDocument checks a model catalog against its schema, and the
// service template of every way of serving against the schema of the service
// descriptor: a template is a descriptor without a name, which says nothing
// that only a real service has (a status, a deployment, examples).
func checkCatalogDocument(t *testing.T, catalog map[string]any) []string {
	t.Helper()
	problems := checkDocument(t, catalogSchema, catalog, false)
	for _, task := range asList(catalog["tasks"]) {
		task, _ := task.(map[string]any)
		for _, model := range asList(task["models"]) {
			model, _ := model.(map[string]any)
			for _, serving := range asList(model["serving"]) {
				serving, _ := serving.(map[string]any)
				where := fmt.Sprintf("%v/%v/%v", task["id"], model["id"], serving["id"])
				template, _ := serving["service"].(map[string]any)
				for _, problem := range checkDocument(t, serviceSchema, template, true) {
					problems = append(problems, where+": service: "+problem)
				}
				for _, key := range []string{"name", "status", "deployment", "examples"} {
					if _, ok := template[key]; ok {
						problems = append(problems, fmt.Sprintf("%s: service is a template and has no %s", where, key))
					}
				}
			}
		}
	}
	return problems
}

func asList(value any) []any {
	list, _ := value.([]any)
	return list
}

// The catalog shipped with the describe-service skill agrees with its schema:
// an agent copies service descriptors out of it, and a user copies the file
// to make their own. What an entry says was run is an example of the
// repository.
func TestSkills_ShippedCatalogIsValid(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("skills", "describe-service", "assets", "model-catalog.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]any
	if err := yaml.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, problem := range checkCatalogDocument(t, catalog) {
		t.Error(problem)
	}
	tasks, servings := asList(catalog["tasks"]), 0
	for _, task := range tasks {
		for _, model := range asList(task.(map[string]any)["models"]) {
			for _, serving := range asList(model.(map[string]any)["serving"]) {
				servings++
				verified, _ := serving.(map[string]any)["verified"].(string)
				for _, word := range strings.Fields(verified) {
					word = strings.TrimRight(word, ",")
					if strings.HasPrefix(word, "examples/") {
						if _, err := os.Stat(filepath.FromSlash(word)); err != nil {
							t.Errorf("an entry says it was run in %s, which does not exist", word)
						}
					}
				}
			}
		}
	}
	if len(tasks) < 10 || servings < len(tasks) {
		t.Fatalf("expected the tasks of the basic catalog, found %d tasks and %d ways of serving", len(tasks), servings)
	}
}

// The checker itself refuses what a schema refuses: without this, a test
// that passes would say nothing.
func TestSkills_SchemaCheckRefusesWhatIsWrong(t *testing.T) {
	var descriptor map[string]any
	if err := yaml.Unmarshal([]byte(`
name: Detector
protocol: rest
endpoint: {url: "http://x", port: 8081}
request:
  tensors: [{name: images, datatype: FP32, shape: [1, "3"]}]
capabilities: {tools: "no"}
examples: [{name: one}]
`), &descriptor); err != nil {
		t.Fatal(err)
	}
	problems := strings.Join(checkDocument(t, serviceSchema, descriptor, false), "\n")
	for _, expected := range []string{
		`$.name: "Detector" does not match`,
		"$.protocol: rest is not one of",
		`$.endpoint: the key "port" does not exist`,
		"$.request.tensors[0].shape[1]: must be a integer",
		"$.capabilities.tools: must be true or false",
		"$.examples[0]: response is required",
	} {
		if !strings.Contains(problems, expected) {
			t.Errorf("expected %q among:\n%s", expected, problems)
		}
	}
	if problems := checkDocument(t, briefSchema, map[string]any{"name": "x", "data": map[string]any{"media": "image"}}, false); len(problems) != 2 {
		t.Errorf("expected the missing tasks and source to be reported, got %v", problems)
	}
}

// isCatalog tells a model catalog from a brief: both have tasks, a list of
// sentences in a brief and of entries in a catalog.
func isCatalog(keys map[string]any) bool {
	tasks, _ := keys["tasks"].([]any)
	if len(tasks) == 0 {
		return false
	}
	_, entry := tasks[0].(map[string]any)
	return entry
}

func indent(text, prefix string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = prefix + line
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

var examplePathPattern = regexp.MustCompile("examples/[A-Za-z0-9_-]+/[A-Za-z0-9_./-]*[A-Za-z0-9_-]+(\\.yaml)?/?")

// The skill points an agent at example graphs for each pattern, and at the
// examples that have a brief. Every file it names exists, and every graph is
// valid.
func TestSkill_ExamplesItNamesExist(t *testing.T) {
	seen := map[string]bool{}
	for path, text := range skillDocuments(t) {
		for _, name := range examplePathPattern.FindAllString(text, -1) {
			if seen[name] {
				continue
			}
			seen[name] = true
			info, err := os.Stat(filepath.FromSlash(name))
			if err != nil {
				t.Errorf("%s names %s, which does not exist", path, name)
				continue
			}
			if info.IsDir() || !strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, "brief.yaml") {
				continue
			}
			if err := validateConfig(filepath.FromSlash(name), nil, &strings.Builder{}); err != nil {
				t.Errorf("%s names %s: %v", path, name, err)
			}
		}
	}
	if len(seen) < 15 {
		t.Fatalf("expected the index of examples of the skill, found %d paths", len(seen))
	}
}
