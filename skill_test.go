// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/httpclient"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/media"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openaiclient"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openinferenceclient"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/transform"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/wsclient"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/base"
	sinkmjpeg "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/mjpeg"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/webhook"
	sinkws "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	srchttp "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/http"
	srcmjpeg "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/mjpeg"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/rtsp"
	srcws "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/websocket"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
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
// that describes services writes. Its summary of the format must name, as a
// key (`key`), every key a descriptor has and the keys of each of its
// objects: a key it does not mention is one an agent building a graph would
// not know how to use.
func TestSkills_GraphSkillKnowsTheKeysOfADescriptor(t *testing.T) {
	schema := readSchema(t, serviceSchema)
	summary, err := os.ReadFile(filepath.Join("skills", "build-service-graph", "references", "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	definitions, _ := schema["$defs"].(map[string]any)
	// resolve returns the object a property holds: its $ref followed, and for
	// a list, its items.
	var resolve func(property map[string]any) map[string]any
	resolve = func(property map[string]any) map[string]any {
		if ref, ok := property["$ref"].(string); ok {
			property, _ = definitions[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
		}
		if items, ok := property["items"].(map[string]any); ok {
			return resolve(items)
		}
		return property
	}
	properties, _ := schema["properties"].(map[string]any)
	if len(properties) < 8 {
		t.Fatalf("expected the properties of a service descriptor, found %d", len(properties))
	}
	keys := 0
	for key, property := range properties {
		names := []string{key}
		inner, _ := resolve(property.(map[string]any))["properties"].(map[string]any)
		for name := range inner {
			names = append(names, name)
		}
		for _, name := range names {
			keys++
			if !strings.Contains(string(summary), "`"+name+"`") {
				t.Errorf("skills/build-service-graph/references/brief.md does not mention the key %q of a service descriptor (under %s)", name, key)
			}
		}
	}
	if keys < 30 {
		t.Fatalf("expected the keys of the objects of a descriptor too, found %d", keys)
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
// JSON Schemas shipped with the skills, and no code of the application reads
// these documents: the dry run takes its answers per node (--answer), not
// from a descriptor. The examples the skills show and the catalog they ship
// are checked here, with the small part of JSON Schema those schemas use.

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
				"additionalProperties", "items", "enum", "const", "oneOf", "pattern", "minItems", "minLength":
			default:
				t.Fatalf("%s: the keyword %q is not one this test knows how to check", schemaPath, keyword)
			}
		}
		if want, ok := schema["const"]; ok && want != value {
			problems = append(problems, fmt.Sprintf("%s: must be %v, is %v", where, want, value))
		}
		if branches := asList(schema["oneOf"]); len(branches) > 0 {
			// Exactly one branch holds: each is checked on its own.
			held := 0
			for _, branch := range branches {
				saved := problems
				problems = nil
				check(branch.(map[string]any), value, where)
				if len(problems) == 0 {
					held++
				}
				problems = saved
			}
			if held != 1 {
				problems = append(problems, fmt.Sprintf("%s: must match exactly one of %d forms, matches %d", where, len(branches), held))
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
// to make their own. Every task has a model and every model a way of
// serving it, and every example of the repository it cites exists.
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
	tasks := asList(catalog["tasks"])
	if len(tasks) == 0 {
		t.Fatal("the basic catalog has no task")
	}
	for _, task := range tasks {
		task, _ := task.(map[string]any)
		models := asList(task["models"])
		if len(models) == 0 {
			t.Errorf("task %v has no model", task["id"])
		}
		for _, model := range models {
			model, _ := model.(map[string]any)
			if len(asList(model["serving"])) == 0 {
				t.Errorf("model %v of task %v has no way of serving it", model["id"], task["id"])
			}
		}
	}
	cited := 0
	for _, path := range catalogExamplePattern.FindAllString(string(data), -1) {
		cited++
		if _, err := os.Stat(filepath.FromSlash(path)); err != nil {
			t.Errorf("the catalog cites %s, which does not exist", path)
		}
	}
	if cited == 0 {
		t.Error("the catalog cites no example: the paths are no longer found")
	}
}

// catalogExamplePattern finds a folder or a file of examples/, as the model
// catalog cites them in its text.
var catalogExamplePattern = regexp.MustCompile(`examples/[A-Za-z0-9_./-]*[A-Za-z0-9_-]`)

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
	// A case expects a result or is dropped: one of the two, not both.
	for name, c := range map[string]map[string]any{
		"neither": {},
		"both":    {"expect": "body.n == 1", "dropped": true},
		"false":   {"dropped": false},
	} {
		c["name"], c["sample"] = "x", map[string]any{"file": "x.wav"}
		brief := map[string]any{"name": "x", "data": map[string]any{"media": "audio", "source": map[string]any{"kind": "rtsp"}}, "tasks": []any{"x"}, "cases": []any{c}}
		if problems := checkDocument(t, briefSchema, brief, false); len(problems) == 0 {
			t.Errorf("a case with %s of expect and dropped must be refused", name)
		}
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

// catalogField is a setting as the catalog of the build-service-graph skill
// describes it.
type catalogField struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Doc    string         `json:"doc"`
	Fields []catalogField `json:"fields"`
}

type catalogKind struct {
	Doc    string         `json:"doc"`
	Fields []catalogField `json:"fields"`
}

// The catalog of the build-service-graph skill (assets/catalog.json)
// describes the code (see AGENTS.md): every kind registered in the binary
// and no other, and for each kind every setting of its configuration type
// and no other, the keys of objects included; and the same for the keys of
// a graph file and the settings of the composite nodes. A kind or a setting
// added, removed or renamed without updating the catalog fails this test.
// (The operations of the media and openai nodes, and the functions of
// expressions, are checked by tests of their packages.)
func TestSkills_CatalogDescribesTheCode(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("skills", "build-service-graph", "assets", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Updated string `json:"updated"`
		Graph   struct {
			File   []catalogField `json:"file"`
			Node   []catalogField `json:"node"`
			Queue  []catalogField `json:"queue"`
			Output []catalogField `json:"output"`
		} `json:"graph"`
		Sources   map[string]catalogKind `json:"sources"`
		Sinks     map[string]catalogKind `json:"sinks"`
		Nodes     map[string]catalogKind `json:"nodes"`
		NodeTypes map[string]catalogKind `json:"node_types"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("assets/catalog.json is not JSON: %v", err)
	}
	if document.Updated == "" {
		t.Error("assets/catalog.json does not say when it was updated")
	}

	// The kinds, against the registries.
	for section, compare := range map[string]struct {
		described  map[string]catalogKind
		registered []string
	}{
		"sources": {document.Sources, sources.RegistrySingleton.GetKinds()},
		"sinks":   {document.Sinks, sinks.RegistrySingleton.GetKinds()},
		"nodes":   {document.Nodes, nodes.RegistrySingleton.GetKinds()},
	} {
		var described []string
		for kind := range compare.described {
			described = append(described, kind)
		}
		sort.Strings(described)
		registered := append([]string(nil), compare.registered...)
		sort.Strings(registered)
		if strings.Join(described, " ") != strings.Join(registered, " ") {
			t.Errorf("%s: the catalog describes %v, the binary registers %v", section, described, registered)
		}
		for kind, k := range compare.described {
			if k.Doc == "" {
				t.Errorf("%s.%s has no description", section, kind)
			}
		}
	}

	// The settings, against the configuration types; nil for a kind that
	// reads no settings.
	configurations := map[string]any{
		"sources.http": srchttp.Configuration{}, "sources.websocket": srcws.Configuration{},
		"sources.mjpeg": srcmjpeg.Configuration{}, "sources.rtsp": rtsp.Configuration{},
		"sinks.webhook": webhook.Configuration{}, "sinks.websocket": sinkws.Configuration{},
		"sinks.mjpeg": sinkmjpeg.Configuration{}, "sinks.file": base.Configuration{},
		"sinks.folder": base.FolderConfiguration{}, "sinks.stdout": nil, "sinks.ignore": nil, "sinks.errorlog": nil,
		"nodes.http": httpclient.Configuration{}, "nodes.websocket": wsclient.Configuration{},
		"nodes.transform": transform.Configuration{}, "nodes.media": media.Configuration{},
		"nodes.openinference": openinferenceclient.Configuration{}, "nodes.openai": openaiclient.Configuration{},
		"node_types.ensemble": flow.EnsembleSpec{}, "node_types.foreach": flow.ForEachSpec{},
		"node_types.sequence": nil, "node_types.switch": nil, "node_types.service": nil,
	}
	for section, kinds := range map[string]map[string]catalogKind{"sources": document.Sources, "sinks": document.Sinks, "nodes": document.Nodes, "node_types": document.NodeTypes} {
		for kind, k := range kinds {
			name := section + "." + kind
			configuration, known := configurations[name]
			if !known {
				t.Errorf("%s: this test does not know its configuration type: add it to the map above", name)
				continue
			}
			if configuration == nil {
				if len(k.Fields) > 0 {
					t.Errorf("%s reads no settings, and the catalog describes %d", name, len(k.Fields))
				}
				continue
			}
			for _, problem := range compareSettings(reflect.TypeOf(configuration), k.Fields, name+".") {
				t.Error(problem)
			}
		}
	}
	for name, compare := range map[string]struct {
		configuration any
		fields        []catalogField
	}{
		"graph.file": {model.Graph{}, document.Graph.File}, "graph.node": {model.Node{}, document.Graph.Node},
		"graph.queue": {model.QueueSpec{}, document.Graph.Queue}, "graph.output": {model.OutputEntry{}, document.Graph.Output},
	} {
		for _, problem := range compareSettings(reflect.TypeOf(compare.configuration), compare.fields, name+".") {
			t.Error(problem)
		}
	}
}

// compareSettings compares the settings a catalog describes with the
// members of the type they are read into (by JSON tag, embedded structs
// included), and the keys of every object, in both directions.
func compareSettings(structType reflect.Type, fields []catalogField, prefix string) []string {
	var problems []string
	members := jsonMembers(structType)
	described := map[string]bool{}
	for _, field := range fields {
		name := prefix + field.Name
		described[field.Name] = true
		if field.Type == "" || field.Doc == "" {
			problems = append(problems, fmt.Sprintf("%s has no type or no description", name))
		}
		member, ok := members[field.Name]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s is described, and the code has no such setting", name))
			continue
		}
		// The keys of an object, or of the elements of a list or a map, are
		// compared whenever the code reads them into a struct, whether the
		// catalog lists them or not. spec of a kind is a map of any: its
		// keys are those of the kind, described on their own.
		inner := member
		for inner.Kind() == reflect.Pointer || inner.Kind() == reflect.Slice || inner.Kind() == reflect.Array || inner.Kind() == reflect.Map {
			inner = inner.Elem()
		}
		if describedApart[inner] {
			// graph.node, graph.queue, graph.output: compared on their own.
		} else if inner.Kind() == reflect.Struct && len(jsonMembers(inner)) > 0 {
			problems = append(problems, compareSettings(inner, field.Fields, name+".")...)
		} else if len(field.Fields) > 0 {
			problems = append(problems, fmt.Sprintf("%s lists keys, and the code reads it into %s, which has none", name, member))
		}
	}
	for name := range members {
		if !described[name] {
			problems = append(problems, fmt.Sprintf("%s%s is a setting of the code, and the catalog does not describe it", prefix, name))
		}
	}
	sort.Strings(problems)
	return problems
}

// describedApart are the types the catalog describes in a section of their
// own, which the settings that hold them refer to.
var describedApart = map[reflect.Type]bool{
	reflect.TypeOf(model.Node{}): true, reflect.TypeOf(model.QueueSpec{}): true, reflect.TypeOf(model.OutputEntry{}): true,
}

func jsonMembers(structType reflect.Type) map[string]reflect.Type {
	for structType.Kind() == reflect.Pointer {
		structType = structType.Elem()
	}
	members := map[string]reflect.Type{}
	for i := 0; i < structType.NumField(); i++ {
		member := structType.Field(i)
		name := strings.Split(member.Tag.Get("json"), ",")[0]
		if member.Anonymous && name == "" {
			for inner, innerType := range jsonMembers(member.Type) {
				members[inner] = innerType
			}
			continue
		}
		if !member.IsExported() || name == "" || name == "-" {
			continue
		}
		members[name] = member.Type
	}
	return members
}
