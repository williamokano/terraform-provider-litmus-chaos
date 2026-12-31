package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

const experimentAddress = "litmus-chaos_experiment.test"

// workflowYAML returns a manifest with one fault. With a schedule, it is a CronWorkflow.
func workflowYAML(name, namespace, schedule, probe string) string {
	spec := `
  entrypoint: fault
  templates:
    - name: fault
      inputs:
        artifacts:
          - name: fault
            path: /tmp/fault.yaml
            raw:
              data: |
                apiVersion: litmuschaos.io/v1alpha1
                kind: ChaosEngine
                metadata:
                  generateName: pod-delete
                  namespace: '{{workflow.parameters.namespace}}'
                  annotations:
                    probeRef: '[{"name":"` + probe + `","mode":"SOT"}]'
                spec:
                  experiments:
                    - name: pod-delete
                      spec: {}
      container:
        image: rancher/mirrored-pause:3.6
  arguments:
    parameters:
      - name: namespace
        value: ` + namespace
	kind := "Workflow"
	if schedule != "" {
		kind = "CronWorkflow"
		spec = "\n  schedule: \"" + schedule + "\"\n  workflowSpec:" + strings.ReplaceAll(spec, "\n", "\n  ")
	}
	return "apiVersion: argoproj.io/v1alpha1\nkind: " + kind + "\nmetadata:\n  name: " + name + "\n  namespace: " + namespace + "\nspec:" + spec + "\n"
}

func experimentConfig(manifest, attributes string) string {
	return `
resource "litmus-chaos_probe" "test" {
  project_id = litmus-chaos_project.test.id
  name       = "web"
  timeout    = "1s"
  interval   = "1s"
  http       = { url = "http://web", criteria = "==", response_code = "200" }
}
resource "litmus-chaos_experiment" "test" {
  project_id        = litmus-chaos_project.test.id
  infrastructure_id = litmus-chaos_infrastructure.test.id
  depends_on        = [litmus-chaos_probe.test]
  manifest          = <<EOT
` + manifest + `EOT
  ` + attributes + `
}
`
}

// It checks what the agent has in the cluster, because Litmus reports success either way.
func TestAccExperimentResource(t *testing.T) {
	admin := testAccClient(t)
	if os.Getenv("LITMUS_TEST_HOST") != "" {
		t.Skip("needs the cluster in dev/compose.yaml")
	}
	client := testAccUserClient(t, admin)
	project := acctest.RandomWithPrefix("tf-acc")
	infrastructure := infrastructureConfig(project, fmt.Sprintf("name = \"k3s\"\n  scope = \"cluster\"\n  namespace = %q", project))
	config := func(name, schedule, attributes string) string {
		return infrastructure + experimentConfig(workflowYAML(name, project, schedule, "web"), attributes)
	}
	var agentManifest, projectID, id string
	t.Cleanup(func() {
		if agentManifest != "" {
			kubectl(t, agentManifest, "delete", "--ignore-not-found", "--wait=false", "-f", "-")
		}
	})
	remember := func(s *terraform.State) error {
		attributes := s.RootModule().Resources[experimentAddress].Primary.Attributes
		projectID, id = attributes["project_id"], attributes["id"]
		return nil
	}
	// inCluster waits until the schedule in the cluster is like this. Empty means none.
	inCluster := func(name, want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			var got string
			for start := time.Now(); time.Since(start) < 30*time.Second; time.Sleep(500 * time.Millisecond) {
				got = kubectl(t, "", "-n", project, "get", "cronworkflows", "--field-selector", "metadata.name="+name, "-o",
					"jsonpath={range .items[*]}{.spec.schedule} suspend={.spec.suspend} {.spec.workflowSpec.templates[0].inputs.artifacts[0].raw.data}{end}")
				head, data, _ := strings.Cut(got, "\n")
				hasProbe := strings.Contains(data, "httpProbe/inputs")
				if want == "" && got == "" || want != "" && strings.HasPrefix(head, want) && (hasProbe || strings.Contains(want, "suspend=true")) {
					return nil
				}
			}
			return fmt.Errorf("%s in the cluster: got %q, want %q", name, got, want)
		}
	}
	action := func(want plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(experimentAddress, want)}}
	}
	attribute := func(name, value string) resource.TestCheckFunc {
		return resource.TestCheckResourceAttr(experimentAddress, name, value)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: infrastructure,
				Check: func(s *terraform.State) error {
					agentManifest = s.RootModule().Resources[infrastructureAddress].Primary.Attributes["manifest"]
					// It has resources of kinds that it defines itself.
					kubectl(t, agentManifest, "apply", "-f", "-")
					return nil
				},
			},
			{ // The agent may still be connecting.
				Config: config("first", "", "description = \"Described\"\n  tags = [\"a\"]"),
				Check: resource.ComposeAggregateTestCheckFunc(remember,
					attribute("name", "first"), attribute("description", "Described"), attribute("tags.#", "1"),
					attribute("schedule_enabled", "false"), resource.TestCheckNoResourceAttr(experimentAddress, "schedule")),
			},
			{
				ResourceName: experimentAddress, ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"manifest"},
				ImportStateIdFunc: func(*terraform.State) (string, error) { return projectID + "/" + id, nil },
			},
			{ // Only the format changes.
				Config:           infrastructure + experimentConfig("# Comment\n"+workflowYAML("first", project, "", "web"), "description = \"Described\"\n  tags = [\"a\"]"),
				ConfigPlanChecks: action(plancheck.ResourceActionNoop),
			},
			{
				Config:           config("renamed", "", ""),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check: resource.ComposeAggregateTestCheckFunc(attribute("name", "renamed"), attribute("tags.#", "0"), func(*terraform.State) error {
					got, err := client.GetExperiment(t.Context(), projectID, id)
					if err == nil && (got.Name != "renamed" || got.Description != "" || len(got.Tags) != 0) {
						return fmt.Errorf("experiment = %+v", got)
					}
					return err
				}),
			},
			{
				Config: config("renamed", "", "") + `
data "litmus-chaos_experiment" "test" {
  project_id = litmus-chaos_project.test.id
  name       = litmus-chaos_experiment.test.name
}
data "litmus-chaos_experiments" "test" {
  project_id        = litmus-chaos_project.test.id
  infrastructure_id = litmus-chaos_infrastructure.test.id
  scheduled         = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("data.litmus-chaos_experiment.test", "id", experimentAddress, "id"),
					resource.TestCheckResourceAttr("data.litmus-chaos_experiments.test", "experiments.#", "1"),
					resource.TestCheckResourceAttrPair("data.litmus-chaos_experiments.test", "experiments.0.id", experimentAddress, "id")),
			},
			{ // jsonencode sorts the keys, and Litmus ignores the probes if the name is not the first.
				Config: infrastructure + experimentConfig(strings.Replace(workflowYAML("sorted", project, "", "web"),
					`{"name":"web","mode":"SOT"}`, `{"mode":"SOT","name":"web"}`, 1), ""),
				Check: func(*terraform.State) error {
					if _, err := client.RunExperiment(t.Context(), projectID, id); err != nil {
						return err
					}
					var got string
					for start := time.Now(); time.Since(start) < 30*time.Second; time.Sleep(500 * time.Millisecond) {
						got = kubectl(t, "", "-n", project, "get", "workflows", "-o", "jsonpath={.items[*].spec.templates[0].inputs.artifacts[0].raw.data}")
						if strings.Contains(got, "httpProbe/inputs") {
							return nil
						}
					}
					return fmt.Errorf("the run has no probe: %s", got)
				},
			},
			{
				Config:      infrastructure + experimentConfig(workflowYAML("renamed", "default", "", "web"), ""),
				ExpectError: regexp.MustCompile(`only\s+runs\s+experiments\s+in\s+its\s+own`),
			},
			{Config: config("renamed", "", "schedule_enabled = true"), ExpectError: regexp.MustCompile("No schedule to enable")},
			{
				Config:      infrastructure + experimentConfig(workflowYAML("renamed", project, "", "missing"), ""),
				ExpectError: regexp.MustCompile(`no probe\s+"missing"`),
			},
			{
				Config:           config("nightly", "0 0 1 1 *", ""),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            resource.ComposeAggregateTestCheckFunc(remember, attribute("schedule", "0 0 1 1 *"), inCluster("nightly", "")),
			},
			{
				Config:           config("nightly", "0 0 1 1 *", "schedule_enabled = true"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inCluster("nightly", "0 0 1 1 * suspend= "),
			},
			{
				Config:           config("nightly", "0 0 2 1 *", "schedule_enabled = true"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inCluster("nightly", "0 0 2 1 * suspend= "),
			},
			{
				Config: infrastructure + strings.Split(experimentConfig("", ""), `resource "litmus-chaos_experiment"`)[0] + `
removed {
  from = litmus-chaos_experiment.test
  lifecycle {
    destroy = false
  }
}
`,
				Check: inCluster("nightly", "0 0 2 1 * suspend= "),
			},
			{
				Config: config("nightly", "0 0 2 1 *", "schedule_enabled = true") + `
data "litmus-chaos_experiment" "test" {
  project_id = litmus-chaos_project.test.id
  name       = "nightly"
}
import {
  to = litmus-chaos_experiment.test
  id = "${litmus-chaos_project.test.id}/${data.litmus-chaos_experiment.test.id}"
}
`,
				ConfigPlanChecks: action(plancheck.ResourceActionNoop),
				Check:            resource.ComposeAggregateTestCheckFunc(remember, attribute("schedule_enabled", "true")),
			},
			{ // Someone pauses it in Litmus.
				PreConfig: func() {
					if err := client.SetExperimentScheduleEnabled(t.Context(), projectID, id, false); err != nil {
						t.Fatal(err)
					}
				},
				Config:           config("nightly", "0 0 2 1 *", "schedule_enabled = true"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inCluster("nightly", "0 0 2 1 * suspend= "),
			},
			{ // Someone changes it in Litmus.
				PreConfig: func() {
					experiment, err := client.GetExperiment(t.Context(), projectID, id)
					if err != nil {
						t.Fatal(err)
					}
					if err := client.UpdateExperiment(t.Context(), projectID, id, litmus.ExperimentSpec{
						InfrastructureID: experiment.Infrastructure.ID, Manifest: strings.Replace(experiment.Manifest, "0 0 2 1 *", "0 0 3 1 *", 1),
					}); err != nil {
						t.Fatal(err)
					}
				},
				Config:           config("nightly", "0 0 2 1 *", "schedule_enabled = true"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inCluster("nightly", "0 0 2 1 * suspend= "),
			},
			{
				Config:           config("nightly", "0 0 2 1 *", ""),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inCluster("nightly", "0 0 2 1 * suspend=true"),
			},
			{
				Config: config("nightly", "0 0 2 1 *", "schedule_enabled = true"),
				Check:  inCluster("nightly", "0 0 2 1 * suspend= "),
			},
			{ // Someone renames it in Litmus, which forgets the schedule in the cluster.
				PreConfig: func() {
					experiment, err := client.GetExperiment(t.Context(), projectID, id)
					if err != nil {
						t.Fatal(err)
					}
					if err := client.UpdateExperiment(t.Context(), projectID, id, litmus.ExperimentSpec{
						InfrastructureID: experiment.Infrastructure.ID, Manifest: strings.Replace(experiment.Manifest, `"nightly"`, `"other"`, 1),
					}); err != nil {
						t.Fatal(err)
					}
				},
				Config:           config("nightly", "0 0 2 1 *", ""),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            resource.ComposeAggregateTestCheckFunc(remember, inCluster("nightly", "0 0 2 1 * suspend=true")),
			},
			{
				Config: config("nightly", "0 0 2 1 *", "schedule_enabled = true"),
				Check:  inCluster("nightly", "0 0 2 1 * suspend= "),
			},
			{ // The previous schedule may not keep running. Litmus leaves it paused.
				Config:           config("weekly", "0 0 2 1 *", "schedule_enabled = true"),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            resource.ComposeAggregateTestCheckFunc(remember, inCluster("nightly", "0 0 2 1 * suspend=true"), inCluster("weekly", "0 0 2 1 * suspend= ")),
			},
			{ // Someone deletes it in Litmus.
				PreConfig: func() {
					if err := client.DeleteExperiment(t.Context(), projectID, id); err != nil {
						t.Fatal(err)
					}
				},
				Config:           config("weekly", "0 0 2 1 *", "schedule_enabled = true"),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            resource.ComposeAggregateTestCheckFunc(remember, inCluster("weekly", "0 0 2 1 * suspend= ")),
			},
			{ // Pausing has to work without the probe too.
				PreConfig: func() {
					if err := client.DeleteProbe(t.Context(), projectID, "web"); err != nil {
						t.Fatal(err)
					}
				},
				Config: infrastructure,
				Check: resource.ComposeAggregateTestCheckFunc(inCluster("weekly", "0 0 2 1 * suspend=true"), func(*terraform.State) error {
					if _, err := client.GetExperiment(t.Context(), projectID, id); !errors.Is(err, litmus.ErrNotFound) {
						return fmt.Errorf("the experiment is still in Litmus: %w", err)
					}
					return nil
				}),
			},
		},
	})
}

// fakePrivate is the private state of a resource.
type fakePrivate map[string]string

func (p fakePrivate) SetKey(_ context.Context, key string, value []byte) diag.Diagnostics {
	p[key] = string(value)
	return nil
}

func experimentAnswer(t *testing.T, manifest string) answer {
	t.Helper()
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return answer{body: `{"data":{"getExperiment":{"experimentDetails":{"experimentID":"id","name":"a","cronSyntax":"0 0 * * *",
		"infra":{"infraID":"infra"},"experimentManifest":` + string(raw) + `}}}}`}
}

func scheduledExperiment(enabled bool) experimentResourceModel {
	text := types.StringValue
	return experimentResourceModel{
		ID: text("id"), ProjectID: text("project"), InfrastructureID: text("infra"), Name: text("a"), Description: text(""),
		Tags: types.SetNull(types.StringType), Manifest: text(workflowYAML("a", "b", "0 0 * * *", "web")), Schedule: text("0 0 * * *"),
		ScheduleEnabled: types.BoolValue(enabled),
	}
}

var (
	agentAnswers = answer{body: `{"getKubeNamespace":{"kubeNamespace":[{"name":"litmus"},{"name":"default"},{"name":"kube-system"}]}}`}
	agentSilent  = answer{body: `{"getKubeNamespace":{"kubeNamespace":[]},"other":"` + strings.Repeat(" ", 100) + `"}`}
)

func shortAgentTimeout(t *testing.T) {
	timeout, interval := agentTimeout, agentInterval
	t.Cleanup(func() { agentTimeout, agentInterval = timeout, interval })
	agentTimeout, agentInterval = 5*time.Millisecond, time.Millisecond
}

// If the agent may not know the schedule, the next plan has to send it again.
func TestExperimentScheduleFailures(t *testing.T) {
	updated, failed := answer{body: `{"data":{"updateCronExperimentState":true}}`}, answer{status: http.StatusBadGateway}
	run := answer{body: `{"data":{"runChaosExperiment":{"notifyID":""}}}`}
	details := experimentAnswer(t, saved(t, workflowYAML("a", "b", "0 0 * * *", "web"), false))
	for name, test := range map[string]struct {
		enabled                 bool
		get, update, run, agent answer
		want                    bool
	}{
		"started":         {true, details, updated, run, agentAnswers, true},
		"paused":          {false, details, updated, answer{}, agentAnswers, true},
		"not read":        {true, failed, updated, run, agentAnswers, false},
		"not created":     {true, details, updated, failed, agentAnswers, false},
		"not enabled":     {true, details, failed, run, agentAnswers, false},
		"not paused":      {false, details, failed, answer{}, agentAnswers, false},
		"agent away":      {true, details, updated, run, agentSilent, false},
		"not paused away": {false, details, updated, answer{}, agentSilent, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := &experimentResource{client: fakeLitmus(t, map[string]answer{
				"getExperiment": test.get, "updateCronExperimentState": test.update, "runChaosExperiment": test.run, "agent": test.agent,
			})}
			var state experimentResourceModel
			var diags diag.Diagnostics
			private := fakePrivate{}
			r.finish(t.Context(), scheduledExperiment(test.enabled), false, private, func(m experimentResourceModel) diag.Diagnostics {
				state = m
				return nil
			}, &diags)
			want, unconfirmed := types.BoolValue(test.enabled), "false"
			if !test.want {
				want, unconfirmed = types.BoolNull(), "true"
			}
			if state.ID.ValueString() != "id" || !state.ScheduleEnabled.Equal(want) || private[scheduleUnconfirmed] != unconfirmed || diags.HasError() == test.want {
				t.Errorf("state = %+v, private = %v, diagnostics = %v", state, private, diags)
			}
		})
	}
}

func TestWaitForAgent(t *testing.T) {
	shortAgentTimeout(t)
	infrastructures := func(items string) answer {
		return answer{body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[` + items + `]}}}`}
	}
	active := infrastructures(`{"infraID":"infra","name":"k3s","isActive":true}`)
	for name, test := range map[string]struct {
		list, agent answer
		confirm     bool
		wantErr     string
	}{
		"connected":        {active, agentAnswers, true, ""},
		"not asked":        {active, agentSilent, false, ""},
		"only in Litmus":   {active, agentSilent, true, `"k3s" did not connect`},
		"not connected":    {infrastructures(`{"infraID":"infra","name":"k3s"}`), agentAnswers, true, `"k3s" did not connect`},
		"missing":          {infrastructures(``), agentAnswers, true, "not found"},
		"Litmus is broken": {answer{status: http.StatusBadGateway}, agentAnswers, true, "502"},
	} {
		r := &experimentResource{client: fakeLitmus(t, map[string]answer{"listInfras": test.list, "agent": test.agent})}
		_, err := r.waitForAgent(t.Context(), "project", "infra", test.confirm)
		if test.wantErr == "" && err != nil || test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
			t.Errorf("%s: got %v", name, err)
		}
	}

	r := &experimentResource{client: fakeLitmus(t, map[string]answer{"listInfras": active}, litmus.WithHTTPClient(&http.Client{Timeout: 300 * time.Millisecond}))}
	if _, err := r.waitForAgent(t.Context(), "project", "infra", true); err == nil || !strings.Contains(err.Error(), "did not connect") {
		t.Errorf("no answer: got %v", err)
	}

	agentTimeout, agentInterval = time.Hour, time.Hour
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	r = &experimentResource{client: fakeLitmus(t, map[string]answer{"listInfras": infrastructures(`{"infraID":"infra"}`)})}
	if _, err := r.waitForAgent(ctx, "project", "infra", true); err != context.DeadlineExceeded { //nolint:errorlint // not from the request
		t.Errorf("canceled: got %v", err)
	}
}

func TestExperimentNeedsNew(t *testing.T) {
	model := func(name, schedule, infrastructure string) experimentResourceModel {
		return experimentResourceModel{
			Manifest: types.StringValue(workflowYAML(name, "b", schedule, "web")), InfrastructureID: types.StringValue(infrastructure),
		}
	}
	for name, test := range map[string]struct {
		state, plan experimentResourceModel
		want        int
	}{
		"rename without schedule": {model("a", "", "1"), model("c", "", "2"), 0},
		"other schedule":          {model("a", "0 0 * * *", "1"), model("a", "1 0 * * *", "1"), 0},
		"rename":                  {model("a", "0 0 * * *", "1"), model("c", "0 0 * * *", "1"), 1},
		"no schedule anymore":     {model("a", "0 0 * * *", "1"), model("a", "", "1"), 1},
		"other infrastructure":    {model("a", "0 0 * * *", "1"), model("a", "0 0 * * *", "2"), 1},
	} {
		if got := needsNew(test.state, test.plan); len(got) != test.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestExperimentDelete(t *testing.T) {
	shortAgentTimeout(t)
	fails := func(message string) answer { return answer{body: `{"errors":[{"message":"` + message + `"}]}`} }
	infrastructures := func(items string) answer {
		return answer{body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[` + items + `]}}}`}
	}
	cron := workflowYAML("a", "b", "0 0 * * *", "web")
	running, paused := experimentAnswer(t, saved(t, cron, false)), experimentAnswer(t, saved(t, cron, true))
	exists := answer{body: `{"role":"Owner"}`}
	gone := answer{http.StatusBadRequest, `{"error":"project does not exist"}`}
	active, away := infrastructures(`{"infraID":"infra","isActive":true}`), infrastructures(`{"infraID":"infra"}`)
	deleted, updated := answer{body: `{"data":{"deleteChaosExperiment":true}}`}, answer{body: `{"data":{"updateCronExperimentState":true}}`}
	saves := answer{body: `{"data":{"updateChaosExperiment":{"experimentID":"id"}}}`}
	broken := answer{status: http.StatusBadGateway}
	enabled, disabled := types.BoolValue(true), types.BoolValue(false)
	const mustNotDelete = "must not be deleted"
	for name, test := range map[string]struct {
		state                                 types.Bool
		get, role, list, agent, pause, remove answer
		wantErr, wantWarning                  string
		save                                  answer
	}{
		"running":           {enabled, running, exists, active, agentAnswers, updated, deleted, "", "", answer{}},
		"agent away":        {enabled, running, exists, away, agentSilent, updated, fails(mustNotDelete), "did not connect", "", answer{}},
		"only in Litmus":    {enabled, running, exists, active, agentSilent, updated, fails(mustNotDelete), "did not connect", "", answer{}},
		"not paused":        {enabled, running, exists, active, agentAnswers, broken, fails(mustNotDelete), "502", "", broken},
		"probe deleted":     {enabled, running, exists, active, agentAnswers, fails("probe not found"), deleted, "", "", saves},
		"started by others": {disabled, running, exists, away, agentSilent, updated, fails(mustNotDelete), "did not connect", "", answer{}},
		"unconfirmed":       {types.BoolNull(), paused, exists, away, agentSilent, updated, fails(mustNotDelete), "did not connect", "", answer{}},
		"not refreshed":     {enabled, paused, exists, away, agentSilent, updated, fails(mustNotDelete), "did not connect", "", answer{}},
		"paused":            {disabled, paused, exists, broken, agentSilent, broken, deleted, "", "", answer{}},
		"no infrastructure": {enabled, running, exists, infrastructures(""), agentSilent, updated, deleted, "", "may still be running", answer{}},
		"already gone":      {enabled, fails("no matching experiments"), exists, active, agentAnswers, updated, fails("already deleted"), "", "", answer{}},
		"project gone":      {enabled, fails("permission_denied"), gone, active, agentAnswers, updated, fails("permission_denied"), "", "", answer{}},
		"something else":    {enabled, fails("mongo: no documents in result"), exists, active, agentAnswers, updated, fails(mustNotDelete), "no documents", "", answer{}},
		"no answer":         {enabled, broken, exists, active, agentAnswers, updated, fails(mustNotDelete), "502", "", answer{}},
		"not deleted":       {disabled, paused, exists, active, agentAnswers, updated, fails("some problem"), "some problem", "", answer{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := &experimentResource{client: fakeLitmus(t, map[string]answer{
				"getExperiment": test.get, "/auth/get_project_role/project": test.role, "listInfras": test.list, "agent": test.agent,
				"updateCronExperimentState": test.pause, "updateChaosExperiment": test.save, "deleteChaosExperiment": test.remove,
			})}
			state := scheduledExperiment(true)
			state.ScheduleEnabled = test.state
			var resp fwresource.DeleteResponse
			newPrivate(&resp.Private)
			r.Delete(t.Context(), fwresource.DeleteRequest{State: stateOf(t, r, state)}, &resp)
			got := fmt.Sprint(resp.Diagnostics)
			if resp.Diagnostics.HasError() != (test.wantErr != "") || (resp.Diagnostics.WarningsCount() > 0) != (test.wantWarning != "") ||
				!strings.Contains(got, test.wantErr) || !strings.Contains(got, test.wantWarning) || strings.Contains(got, mustNotDelete) {
				t.Errorf("diagnostics = %v", got)
			}
		})
	}
}

// newPrivate creates a private state, whose type cannot be imported.
func newPrivate[T any](private **T) { *private = new(T) }

// If pausing fails after Litmus has saved it, trying to delete again has to repeat it.
func TestExperimentDeleteAgain(t *testing.T) {
	shortAgentTimeout(t)
	cron := workflowYAML("a", "b", "0 0 * * *", "web")
	answers := map[string]answer{
		"getExperiment":         experimentAnswer(t, saved(t, cron, false)),
		"listInfras":            {body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[{"infraID":"infra","isActive":true}]}}}`},
		"agent":                 agentAnswers,
		"updateChaosExperiment": {status: http.StatusBadGateway}, "updateCronExperimentState": {status: http.StatusBadGateway},
	}
	r := &experimentResource{client: fakeLitmus(t, answers)}
	state := stateOf(t, r, scheduledExperiment(true))
	var first fwresource.DeleteResponse
	newPrivate(&first.Private)
	if r.Delete(t.Context(), fwresource.DeleteRequest{State: state}, &first); !first.Diagnostics.HasError() {
		t.Fatal("the first delete worked")
	}

	paused := map[string]answer{
		"getExperiment": experimentAnswer(t, saved(t, cron, true)), "listInfras": answers["listInfras"], "agent": agentSilent,
		"deleteChaosExperiment": {body: `{"data":{"deleteChaosExperiment":true}}`},
	}
	r = &experimentResource{client: fakeLitmus(t, paused)}
	read := fwresource.ReadResponse{State: state, Private: first.Private}
	r.Read(t.Context(), fwresource.ReadRequest{State: state, Private: first.Private}, &read)
	var enabled types.Bool
	read.Diagnostics.Append(read.State.GetAttribute(t.Context(), path.Root("schedule_enabled"), &enabled)...)
	if read.Diagnostics.HasError() || !enabled.IsNull() {
		t.Fatalf("schedule_enabled = %v, diagnostics = %v", enabled, read.Diagnostics)
	}
	second := fwresource.DeleteResponse{Private: read.Private}
	r.Delete(t.Context(), fwresource.DeleteRequest{State: read.State, Private: read.Private}, &second)
	if got := fmt.Sprint(second.Diagnostics); !second.Diagnostics.HasError() || !strings.Contains(got, "did not connect") {
		t.Errorf("diagnostics = %v", got)
	}
}

// A failed update may have paused the schedule only in Litmus.
func TestExperimentUpdateFails(t *testing.T) {
	r := &experimentResource{client: fakeLitmus(t, map[string]answer{
		"listInfras":            {body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[{"infraID":"infra","infraNamespace":"b","isActive":true}]}}}`},
		"listProbes":            {body: `{"data":{"listProbes":[{"name":"web"}]}}`},
		"agent":                 agentAnswers,
		"updateChaosExperiment": {status: http.StatusBadGateway},
	})}
	before, after := stateOf(t, r, scheduledExperiment(true)), stateOf(t, r, scheduledExperiment(false))
	resp := fwresource.UpdateResponse{State: before}
	newPrivate(&resp.Private)
	r.Update(t.Context(), fwresource.UpdateRequest{State: before, Plan: tfsdk.Plan(after)}, &resp)
	flag, _ := resp.Private.GetKey(t.Context(), scheduleUnconfirmed)
	if got := fmt.Sprint(resp.Diagnostics); !strings.Contains(got, "502") || string(flag) != "true" {
		t.Errorf("flag = %s, diagnostics = %v", flag, got)
	}
}

func TestExperimentPlanWithUnknownManifest(t *testing.T) {
	r := &experimentResource{}
	for infrastructure, want := range map[string]int{"infra": 0, "other": 1} {
		state, plan := scheduledExperiment(true), scheduledExperiment(true)
		plan.Manifest, plan.InfrastructureID = types.StringUnknown(), types.StringValue(infrastructure)
		planned := tfsdk.Plan(stateOf(t, r, plan))
		resp := fwresource.ModifyPlanResponse{Plan: planned}
		r.ModifyPlan(t.Context(), fwresource.ModifyPlanRequest{State: stateOf(t, r, state), Plan: planned}, &resp)
		if resp.Diagnostics.HasError() || len(resp.RequiresReplace) != want {
			t.Errorf("%s: replace = %v, diagnostics = %v", infrastructure, resp.RequiresReplace, resp.Diagnostics)
		}
	}
}

func TestExperimentIgnoredFieldsWarning(t *testing.T) {
	plan := scheduledExperiment(false)
	sent := plan.Manifest.ValueString()
	plan.Manifest = types.StringValue(strings.Replace(sent, "  schedule:", "  concurrencyPolcy: Forbid\n  schedule:", 1))
	r := &experimentResource{client: fakeLitmus(t, map[string]answer{
		"getExperiment": experimentAnswer(t, saved(t, sent, true)), "agent": agentAnswers,
		"updateCronExperimentState": {body: `{"data":{"updateCronExperimentState":true}}`},
	})}
	var diags diag.Diagnostics
	r.finish(t.Context(), plan, false, fakePrivate{}, func(experimentResourceModel) diag.Diagnostics { return nil }, &diags)
	if diags.HasError() || diags.WarningsCount() != 1 || !strings.Contains(fmt.Sprint(diags), "spec.concurrencyPolcy") {
		t.Errorf("diagnostics = %v", diags)
	}
}
