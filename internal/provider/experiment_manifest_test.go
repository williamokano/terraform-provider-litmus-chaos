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
		"weight not quoted":   {good, "- name: fault\n      inputs", "- name: fault\n      metadata: {labels: {weight: 10}}\n      inputs", "needs quotes"},
		"empty probe list":    {good, "spec: {}", "spec: {probe: []}", ""},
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
	manifest["status"] = map[string]any{"active": nil, "succeeded": 0, "failed": 0, "phase": ""}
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
			"format":               {original, commented, false, true},
			"probe":                {original, other, false, false},
			"additions":            {saved(t, original, true), original, true, true},
			"additions, from user": {saved(t, original, true), original, false, false},
			"probe, from Litmus":   {saved(t, original, true), other, true, false},
			"not valid":            {original, "a: b: c", false, false},
			"a false value, from Litmus": {
				saved(t, original, true), strings.Replace(original, "  templates:", "  automountServiceAccountToken: false\n  templates:", 1), true, false,
			},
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

// What the user wrote has to survive, because updates after an import send it back.
func TestReadManifestKeepsEmptyValues(t *testing.T) {
	manifest := workflowYAML("a", "b", "", "web") + "  hostNetwork: false\n  priority: 0\n"
	manifest = strings.Replace(manifest, "  templates:", "  templates:\n    - name: pause\n      suspend: {}", 1)
	got, _, err := readManifest(saved(t, manifest, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"suspend": {}`, `"hostNetwork": false`, `"priority": 0`} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not in %s", want, got)
		}
	}
	if strings.Contains(got, "status") || strings.Contains(got, "outputs") || strings.Contains(got, "null") {
		t.Errorf("manifest = %s", got)
	}
}

// Litmus ignores probes that are not written exactly like this.
func TestProbeReferences(t *testing.T) {
	const good = `[{"name":"web","mode":"SOT"}]`
	for _, text := range []string{good, `[{"mode":"SOT","name":"web"}]`, `[ { "name": "web", "mode": "SOT" } ]`} {
		for _, schedule := range []string{"", "0 0 * * *"} {
			manifest, err := parseManifest(strings.Replace(workflowYAML("a", "b", schedule, "web"), good, text, 1))
			if err != nil {
				t.Fatal(err)
			}
			request, err := manifest.request()
			if err != nil {
				t.Fatal(err)
			}
			sent, err := parseManifest(request)
			if err != nil {
				t.Fatal(err)
			}
			engine, err := engineOf(sent.templates()[0])
			if err != nil {
				t.Fatal(err)
			}
			if got := at[string](engine, "metadata", "annotations", "probeRef"); got != good {
				t.Errorf("%s: probeRef = %s", text, got)
			}
			if got := at[string](engine, "metadata", "namespace"); got != "{{workflow.parameters.namespace}}" {
				t.Errorf("%s: namespace = %s", text, got)
			}
		}
	}
}

func TestIgnoredFields(t *testing.T) {
	original := workflowYAML("a", "b", "0 0 * * *", "web")
	typos := strings.Replace(original, "  schedule:", "  concurrencyPolcy: Forbid\n  startingDeadlineSeconds: 0\n  schedule:", 1)
	typos = strings.Replace(typos, "- name: fault\n", "- name: fault\n        imagePullPolicy: Always\n", 1)
	if got := ignoredFields(original, saved(t, original, true)); len(got) > 0 {
		t.Errorf("got %v", got)
	}
	want := []string{"spec.concurrencyPolcy", "spec.workflowSpec.templates[0].imagePullPolicy"}
	if got := ignoredFields(typos, saved(t, original, true)); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Litmus adds the weight only to templates without labels.
func TestReadManifestKeepsWeightWithLabels(t *testing.T) {
	manifest := strings.Replace(workflowYAML("a", "b", "", "web"), "- name: fault\n      inputs",
		"- name: fault\n      metadata: {labels: {weight: \"10\", team: a}}\n      inputs", 1)
	got, _, err := readManifest(manifest)
	if err != nil || !strings.Contains(got, `"weight": "10"`) {
		t.Errorf("got %s, %v", got, err)
	}
}

// The provider changes the format of the probes when saving, which is not a difference.
func TestIsSameManifestAfterFixingProbes(t *testing.T) {
	const good = `{"name":"web","mode":"SOT"}`
	for _, schedule := range []string{"", "0 0 * * *"} {
		original := strings.Replace(workflowYAML("a", "b", schedule, "web"), good, `{"mode":"SOT","name":"web"}`, 1)
		manifest, err := parseManifest(original)
		if err != nil {
			t.Fatal(err)
		}
		sent, err := manifest.request()
		if err != nil {
			t.Fatal(err)
		}
		imported := saved(t, sent, true)
		if !isSameManifest(imported, original, true) {
			t.Error("only the format changed")
		}
		for _, other := range []string{`{"mode":"EOT","name":"web"}`, `{"mode":"SOT","name":"api"}`} {
			if isSameManifest(imported, strings.Replace(original, `{"mode":"SOT","name":"web"}`, other, 1), true) {
				t.Errorf("%s is another probe", other)
			}
		}
	}
}

// Litmus treats these differently, so they have to be in the plan.
func TestIsSameManifestFindsRealDifferences(t *testing.T) {
	const good = `[{"name":"web","mode":"SOT"}]`
	original := workflowYAML("a", "b", "0 0 * * *", "web")
	replace := func(before, after string) string {
		if !strings.Contains(original, before) {
			t.Fatalf("no %q in the manifest", before)
		}
		return strings.Replace(original, before, after, 1)
	}
	for name, test := range map[string]struct {
		state, config string
		fromLitmus    bool
	}{
		"order of the probe in Litmus":  {saved(t, replace(good, `[{"mode":"SOT","name":"web"}]`), true), original, true},
		"spaces of the probe in Litmus": {saved(t, replace(good, `[ {"name":"web","mode":"SOT"}]`), true), original, true},
		"wrong order in both, which saving repairs": {
			saved(t, replace(good, `[{"mode":"SOT","name":"web"}]`), true), replace(good, `[{"mode":"SOT","name":"web"}]`), true,
		},
		"quotes":              {replace("spec: {}", "spec: {x: yes}"), replace("spec: {}", `spec: {x: "yes"}`), false},
		"quotes, from Litmus": {saved(t, replace("spec: {}", "spec: {x: yes}"), true), replace("spec: {}", `spec: {x: "yes"}`), true},
	} {
		if isSameManifest(test.state, test.config, test.fromLitmus) {
			t.Errorf("%s: not found", name)
		}
	}
}
