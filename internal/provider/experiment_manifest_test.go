package provider

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCheckManifest(t *testing.T) {
	good := workflowYAML("a", "b", "", "web")
	cron := workflowYAML("a", "b", "0 0 * * *", "web")
	for name, test := range map[string]struct{ manifest, old, new, wantErr string }{
		"workflow":            {good, "", "", ""},
		"cron workflow":       {cron, "", "", ""},
		"JSON":                {`{"apiVersion":"argoproj.io/v1alpha1","kind":"Workflow","metadata":{"name":"a","namespace":"b"},"spec":{"templates":[{"name":"x"}]}}`, "", "", ""},
		"end of document":     {good, "spec:", "spec:", ""},
		"weight":              {good, "- name: fault\n      inputs", "- name: fault\n      metadata: {labels: {weight: \"5\", a: b}}\n      inputs", ""},
		"no probes":           {good, `[{"name":"web","mode":"SOT"}]`, `[]`, ""},
		"not an engine":       {good, "kind: ChaosEngine", "kind: ChaosExperiment", ""},
		"empty":               {"", "", "", "empty"},
		"not an object":       {"a", "", "", "not an object"},
		"not YAML":            {"a: b: c", "", "", "mapping values"},
		"two documents":       {good + "---\na: b\n", "", "", "several documents"},
		"other kind":          {good, "kind: Workflow", "kind: ChaosEngine", "Workflow or CronWorkflow"},
		"other API":           {good, "argoproj.io/v1alpha1", "v1", "apiVersion"},
		"no name":             {good, "  name: a\n", "", "metadata.name"},
		"no namespace":        {good, "  namespace: b\n", "", "metadata.namespace"},
		"no schedule":         {cron, "  schedule: \"0 0 * * *\"\n", "", "spec.schedule"},
		"suspend":             {cron, "  schedule:", "  suspend: false\n  schedule:", "schedule_enabled"},
		"no templates":        {good, "templates:", "others:", "no templates"},
		"braces":              {good, "'{{workflow.parameters.namespace}}'", "{{workflow.parameters.namespace}}", "need quotes"},
		"no generateName":     {good, "generateName:", "name:", "generateName"},
		"no experiments":      {good, "experiments:", "others:", "spec.experiments"},
		"probe inside":        {good, "spec: {}", "spec: {probe: [{name: x}]}", "litmus-chaos_probe"},
		"other annotation":    {good, "annotations:", "annotations:\n                    team: a", "any other than probeRef"},
		"no probeRef":         {good, "annotations:\n                    probeRef", "labels:\n                    probeRef", "needs the annotation probeRef"},
		"probeRef not JSON":   {good, `[{"name":"web","mode":"SOT"}]`, "web", "list in JSON"},
		"unknown mode":        {good, `"SOT"`, `"Start"`, "OnChaos"},
		"unnamed probe":       {good, `"name":"web"`, `"name":""`, "needs a name"},
		"weight not a number": {good, "- name: fault\n      inputs", "- name: fault\n      metadata: {labels: {weight: high}}\n      inputs", "has to be a number"},
		"labels only":         {good, "- name: fault\n      inputs", "- name: fault\n      metadata: {labels: {a: b}}\n      inputs", "labels without weight"},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(test.manifest, test.old) {
				t.Fatalf("%q is not in the manifest", test.old)
			}
			manifest, err := parseManifest(strings.Replace(test.manifest, test.old, test.new, 1))
			if err == nil {
				_, err = manifest.check()
			}
			if test.wantErr == "" && err != nil || test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Errorf("error = %v, want %q", err, test.wantErr)
			}
		})
	}

	manifest, err := parseManifest(good)
	if err != nil {
		t.Fatal(err)
	}
	if probes, _ := manifest.check(); !reflect.DeepEqual(probes, []string{"web"}) {
		t.Errorf("probes = %v", probes)
	}
}

// saved returns a manifest like Litmus does after saving it.
func saved(t *testing.T, text string, suspend bool) string {
	t.Helper()
	manifest, err := parseManifest(text)
	if err != nil {
		t.Fatal(err)
	}
	labels := func() map[string]any {
		return map[string]any{"workflow_id": "1", "infra_id": "2", "revision_id": "3", "workflows.argoproj.io/controller-instanceid": "2"}
	}
	at[map[string]any](manifest, "metadata")["labels"] = labels()
	at[map[string]any](manifest, "metadata")["creationTimestamp"] = nil
	manifest["status"] = map[string]any{}
	if manifest.isScheduled() {
		at[map[string]any](manifest, "spec")["workflowMetadata"] = map[string]any{"labels": labels()}
		if suspend {
			at[map[string]any](manifest, "spec")["suspend"] = true
		}
	}
	for _, template := range manifest.templates() {
		template["metadata"] = map[string]any{"labels": map[string]any{"weight": "10"}}
		template["outputs"] = map[string]any{}
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestIsSameManifest(t *testing.T) {
	for _, schedule := range []string{"", "0 0 * * *"} {
		original := workflowYAML("a", "b", schedule, "web")
		commented := "# Comment\n" + original
		other := workflowYAML("a", "b", schedule, "api")
		for name, test := range map[string]struct {
			a, b             string
			fromLitmus, want bool
		}{
			"format":                 {original, commented, false, true},
			"probe":                  {original, other, false, false},
			"additions":              {saved(t, original, true), original, true, true},
			"additions, from user":   {saved(t, original, true), original, false, false},
			"probe, from Litmus":     {saved(t, original, true), other, true, false},
			"not valid":              {original, "a: b: c", false, false},
			"a false value, by user": {original, strings.Replace(original, "spec: {}", "spec: {a: false}", 1), false, false},
		} {
			if got := isSameManifest(test.a, test.b, test.fromLitmus); got != test.want {
				t.Errorf("%s, schedule %q: got %v", name, schedule, got)
			}
		}
	}
}

func TestReadManifest(t *testing.T) {
	cron := workflowYAML("a", "b", "0 0 * * *", "web")
	paused, enabled, err := readManifest(saved(t, cron, true))
	if err != nil || enabled {
		t.Errorf("paused: enabled = %v, %v", enabled, err)
	}
	running, enabled, err := readManifest(saved(t, cron, false))
	if err != nil || !enabled || running != paused {
		t.Errorf("running: enabled = %v, %v, %s", enabled, err, running)
	}
	if strings.Contains(running, "_id") || strings.Contains(running, "suspend") || strings.Contains(running, "weight") {
		t.Errorf("manifest = %s", running)
	}
	if _, enabled, err := readManifest(saved(t, workflowYAML("a", "b", "", "web"), false)); enabled || err != nil {
		t.Errorf("no schedule: enabled = %v, %v", enabled, err)
	}
	if _, _, err := readManifest("a: b: c"); err == nil {
		t.Error("no error")
	}
}

// Changes reach the agent without probes, so they have to be paused.
func TestManifestRequest(t *testing.T) {
	for schedule, want := range map[string]bool{"": false, "0 0 * * *": true} {
		manifest, err := parseManifest(workflowYAML("a", "b", schedule, "web"))
		if err != nil {
			t.Fatal(err)
		}
		request, err := manifest.request()
		if err != nil || strings.Contains(request, `"suspend":true`) != want {
			t.Errorf("schedule %q: %s, %v", schedule, request, err)
		}
	}
}
