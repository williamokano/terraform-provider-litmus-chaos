package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"go.yaml.in/yaml/v3"
)

// experimentManifest is an Argo Workflow or CronWorkflow, as in JSON.
type experimentManifest map[string]any

// parseManifest reads a manifest in YAML, which includes JSON.
func parseManifest(text string) (experimentManifest, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var document any
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("it is empty")
		}
		return nil, err
	}
	for {
		var other any
		if err := decoder.Decode(&other); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		} else if other != nil {
			return nil, errors.New("it has several documents")
		}
	}
	raw, err := json.Marshal(document) // so that numbers are alike in YAML and JSON
	if err != nil {
		return nil, err
	}
	var manifest experimentManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest == nil {
		return nil, errors.New("it is not an object")
	}
	return manifest, nil
}

// at returns what is at some keys, or the zero value if there is no T.
func at[T any](value map[string]any, keys ...string) T {
	var item any = value
	for _, key := range keys {
		object, _ := item.(map[string]any)
		item = object[key]
	}
	result, _ := item.(T)
	return result
}

func (m experimentManifest) name() string      { return at[string](m, "metadata", "name") }
func (m experimentManifest) namespace() string { return at[string](m, "metadata", "namespace") }
func (m experimentManifest) isScheduled() bool { return at[string](m, "kind") == "CronWorkflow" }
func (m experimentManifest) schedule() string  { return at[string](m, "spec", "schedule") }

// target is what identifies it in the cluster.
func (m experimentManifest) target() [3]string {
	return [3]string{at[string](m, "kind"), m.namespace(), m.name()}
}

func (m experimentManifest) templates() []map[string]any {
	templates := at[[]any](m, "spec", "templates")
	if m.isScheduled() {
		templates = at[[]any](m, "spec", "workflowSpec", "templates")
	}
	var objects []map[string]any
	for _, template := range templates {
		if object, ok := template.(map[string]any); ok {
			objects = append(objects, object)
		}
	}
	return objects
}

// probeReference is an item of the probeRef annotation of a fault.
type probeReference struct {
	Name string `json:"name"`
	Mode string `json:"mode"`
}

var probeModes = []string{"SOT", "EOT", "Edge", "Continuous", "OnChaos"}

// check returns the names of the probes that the faults use, and what Litmus or its agent
// would refuse or silently ignore.
func (m experimentManifest) check() (probes []string, err error) {
	if kind := at[string](m, "kind"); kind != "Workflow" && kind != "CronWorkflow" {
		return nil, fmt.Errorf("its kind is %q, and has to be Workflow or CronWorkflow", kind)
	}
	if !strings.HasPrefix(at[string](m, "apiVersion"), "argoproj.io/") {
		return nil, errors.New("its apiVersion has to be argoproj.io/v1alpha1")
	}
	if m.name() == "" || m.namespace() == "" {
		return nil, errors.New("it needs metadata.name and metadata.namespace, the one of the agent")
	}
	if m.isScheduled() {
		if strings.TrimSpace(m.schedule()) == "" {
			return nil, errors.New("it has no spec.schedule")
		}
		if _, ok := at[map[string]any](m, "spec")["suspend"]; ok {
			return nil, errors.New("spec.suspend is not allowed: use the attribute schedule_enabled")
		}
	}
	templates := m.templates()
	if len(templates) == 0 {
		return nil, errors.New("it has no templates")
	}
	for _, template := range templates {
		references, err := checkFault(template)
		if err != nil {
			return nil, fmt.Errorf("template %q: %w", at[string](template, "name"), err)
		}
		probes = append(probes, references...)
	}
	slices.Sort(probes)
	return slices.Compact(probes), nil
}

// engineOf returns the ChaosEngine of a template, or nil if it has none. Litmus only looks
// at the first artifact.
func engineOf(template map[string]any) (map[string]any, error) {
	artifacts := at[[]any](template, "inputs", "artifacts")
	if len(artifacts) == 0 {
		return nil, nil
	}
	artifact, _ := artifacts[0].(map[string]any)
	data := at[string](artifact, "raw", "data")
	if data == "" {
		return nil, nil
	}
	// Litmus reads it without the braces to save it, and with them to run it.
	var engine map[string]any
	for _, text := range []string{strings.NewReplacer("{{", "", "}}", "").Replace(data), data} {
		engine = nil
		if err := yaml.Unmarshal([]byte(text), &engine); err != nil {
			return nil, fmt.Errorf("the data of its first artifact is not valid YAML, where values like '{{workflow.parameters.x}}' need quotes: %w", err)
		}
	}
	if !strings.EqualFold(at[string](engine, "kind"), "ChaosEngine") {
		return nil, nil
	}
	return engine, nil
}

func checkFault(template map[string]any) (probes []string, err error) {
	engine, err := engineOf(template)
	if engine == nil || err != nil {
		return nil, err
	}
	if at[string](engine, "metadata", "generateName") == "" {
		return nil, errors.New("the ChaosEngine has no metadata.generateName, which names the fault")
	}
	experiments := at[[]any](engine, "spec", "experiments")
	if len(experiments) == 0 {
		return nil, errors.New("the ChaosEngine has no spec.experiments")
	}
	for _, experiment := range experiments {
		object, _ := experiment.(map[string]any)
		probe := at[any](object, "spec", "probe")
		if list, ok := probe.([]any); probe != nil && (!ok || len(list) > 0) {
			return nil, errors.New("the ChaosEngine has a probe, which Litmus would create without Terraform: " +
				"use a litmus-chaos_probe, and refer to it in the annotation probeRef")
		}
	}
	annotations := at[map[string]any](engine, "metadata", "annotations")
	for name := range annotations {
		if name != "probeRef" {
			return nil, fmt.Errorf("the ChaosEngine has the annotation %q, and Litmus cannot run it with any other than probeRef", name)
		}
	}
	const example = `such as '[{"name":"my-probe","mode":"SOT"}]'`
	text, ok := annotations["probeRef"].(string)
	if !ok {
		return nil, errors.New("the ChaosEngine needs the annotation probeRef with its probes, " + example)
	}
	var references []probeReference
	if err := json.Unmarshal([]byte(text), &references); err != nil {
		return nil, errors.New("the annotation probeRef has to be a list in JSON, " + example)
	}
	for _, reference := range references {
		if reference.Name == "" || !slices.Contains(probeModes, reference.Mode) {
			return nil, errors.New("every probe in probeRef needs a name and a mode, which is one of: " + strings.Join(probeModes, ", "))
		}
		probes = append(probes, reference.Name)
	}

	labels := at[map[string]any](template, "metadata", "labels")
	for name, value := range labels {
		if _, ok := value.(string); !ok {
			return nil, fmt.Errorf("the label %q needs quotes around its value", name)
		}
	}
	if weight, ok := labels["weight"].(string); ok {
		if number, err := strconv.Atoi(weight); err != nil || number < 0 {
			return nil, errors.New("the label weight has to be a number in quotes, such as \"10\"")
		}
	} else if len(labels) > 0 {
		return nil, errors.New("it has labels without weight, which Litmus would replace: add the label weight, which is \"10\" by default")
	}
	return probes, nil
}

// request returns the JSON for Litmus. Schedules are always saved as paused, because Litmus
// sends changes to the agent without the probes. Starting them sends everything.
func (m experimentManifest) request() (string, error) {
	for _, template := range m.templates() {
		if err := fixProbeReferences(template); err != nil {
			return "", err
		}
	}
	if m.isScheduled() {
		at[map[string]any](m, "spec")["suspend"] = true
	}
	raw, err := json.Marshal(m)
	return string(raw), err
}

// fixProbeReferences writes the probes of a fault like Litmus needs them: it silently runs
// the fault without probes unless the text starts exactly like this. The function jsonencode
// of Terraform, for example, sorts the keys, so the mode comes first.
func fixProbeReferences(template map[string]any) error {
	engine, err := engineOf(template)
	if engine == nil || err != nil {
		return err
	}
	annotations := at[map[string]any](engine, "metadata", "annotations")
	text, _ := annotations["probeRef"].(string)
	var references []probeReference
	if err := json.Unmarshal([]byte(text), &references); err != nil {
		return err
	}
	if len(references) == 0 || strings.HasPrefix(text, `[{"name"`) {
		return nil
	}
	raw, err := json.Marshal(references)
	if err != nil {
		return err
	}
	annotations["probeRef"] = string(raw)
	data, err := yaml.Marshal(engine)
	if err != nil {
		return err
	}
	artifact, _ := at[[]any](template, "inputs", "artifacts")[0].(map[string]any)
	at[map[string]any](artifact, "raw")["data"] = string(data)
	return nil
}

// withoutAdditions removes what Litmus adds to a manifest.
func (m experimentManifest) withoutAdditions() {
	delete(m, "status")
	for _, labels := range []map[string]any{
		at[map[string]any](m, "metadata", "labels"), at[map[string]any](m, "spec", "workflowMetadata", "labels"),
	} {
		for _, label := range []string{"workflow_id", "infra_id", "revision_id", "workflows.argoproj.io/controller-instanceid"} {
			delete(labels, label)
		}
	}
	if m.isScheduled() {
		delete(at[map[string]any](m, "spec"), "suspend")
	}
	for _, template := range m.templates() {
		if engine, _ := engineOf(template); engine != nil {
			if labels := at[map[string]any](template, "metadata", "labels"); len(labels) == 1 && labels["weight"] == "10" {
				delete(labels, "weight")
			}
		}
	}
	removeUnset(map[string]any(m))
}

// removeUnset removes the fields that Litmus writes even if they are not set. Any other
// empty value can mean something, such as "suspend: {}" or a false setting.
func removeUnset(value any) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			removeUnset(item)
			object, isObject := item.(map[string]any)
			switch key {
			case "metadata", "labels", "workflowMetadata", "inputs", "outputs", "arguments", "resources", "status":
				if isObject && len(object) == 0 {
					delete(v, key)
				}
			case "name":
				if item == "" {
					delete(v, key)
				}
			}
			if item == nil {
				delete(v, key)
			}
		}
	case []any:
		for _, item := range v {
			removeUnset(item)
		}
	}
}

// readManifest returns the manifest of an experiment in Litmus without what Litmus added,
// and whether its schedule is enabled.
func readManifest(text string) (manifest string, enabled bool, err error) {
	parsed, err := parseManifest(text)
	if err != nil {
		return "", false, err
	}
	enabled = parsed.isScheduled() && !at[bool](parsed, "spec", "suspend")
	parsed.withoutAdditions()
	raw, err := json.MarshalIndent(parsed, "", "  ")
	return string(raw), enabled, err
}

// isSameManifest reports whether two manifests only differ in their format. When one comes
// from Litmus, it also ignores what Litmus adds.
func isSameManifest(a, b string, fromLitmus bool) bool {
	x, errX := parseManifest(a)
	y, errY := parseManifest(b)
	if err := cmp.Or(errX, errY); err != nil {
		return false
	}
	if fromLitmus {
		x.withoutAdditions()
		y.withoutAdditions()
	}
	x.parseFaults()
	y.parseFaults()
	return reflect.DeepEqual(x, y)
}

// parseFaults replaces the text of each fault with its content, to compare it. The format
// can change when saving: see fixProbeReferences.
func (m experimentManifest) parseFaults() {
	for _, template := range m.templates() {
		engine, err := engineOf(template)
		if engine == nil || err != nil {
			continue
		}
		annotations := at[map[string]any](engine, "metadata", "annotations")
		text, _ := annotations["probeRef"].(string)
		var probes any
		if json.Unmarshal([]byte(text), &probes) == nil {
			annotations["probeRef"] = probes
		}
		artifact, _ := at[[]any](template, "inputs", "artifacts")[0].(map[string]any)
		at[map[string]any](artifact, "raw")["data"] = engine
	}
}

// ignoredFields returns the fields of a manifest that are not in what Litmus saved.
func ignoredFields(manifest, saved string) []string {
	x, errX := parseManifest(manifest)
	y, errY := parseManifest(saved)
	if errX != nil || errY != nil {
		return nil
	}
	fields := missingFields(map[string]any(x), map[string]any(y), "")
	slices.Sort(fields)
	return fields
}

func missingFields(wanted, got any, at string) (missing []string) {
	switch w := wanted.(type) {
	case map[string]any:
		g, _ := got.(map[string]any)
		for key, item := range w {
			where := strings.TrimPrefix(at+"."+key, ".")
			if other, ok := g[key]; ok {
				missing = append(missing, missingFields(item, other, where)...)
			} else if withoutEmpty(copyOf(item)) != nil { // Litmus leaves out empty ones
				missing = append(missing, where)
			}
		}
	case []any:
		g, _ := got.([]any)
		for i := range min(len(w), len(g)) {
			missing = append(missing, missingFields(w[i], g[i], fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	return missing
}

// copyOf copies an object, because withoutEmpty changes it.
func copyOf(value any) any {
	switch v := value.(type) {
	case map[string]any:
		result := map[string]any{}
		for key, item := range v {
			result[key] = copyOf(item)
		}
		return result
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			result[i] = copyOf(item)
		}
		return result
	}
	return value
}

type manifestValidator struct{}

func (manifestValidator) Description(context.Context) string {
	return "must be an Argo Workflow or CronWorkflow that Litmus can run"
}

func (v manifestValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v manifestValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	manifest, err := parseManifest(req.ConfigValue.ValueString())
	if err == nil {
		_, err = manifest.check()
	}
	if err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid manifest", "Litmus could not use this manifest: "+err.Error()+".")
	}
}
