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
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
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
				Config:           config("weekly", "0 0 2 1 *", ""),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            remember,
			},
			{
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

// If the schedule cannot be started, the state has to say so, and know the experiment.
func TestExperimentScheduleFailures(t *testing.T) {
	started, failed := answer{body: `{"data":{"updateCronExperimentState":true}}`}, answer{status: http.StatusBadGateway}
	run := answer{body: `{"data":{"runChaosExperiment":{"notifyID":""}}}`}
	details := experimentAnswer(t, saved(t, workflowYAML("a", "b", "0 0 * * *", "web"), true))
	for name, test := range map[string]struct {
		get, enable, run answer
		want             bool
	}{
		"started":     {details, started, run, true},
		"not read":    {failed, started, run, false},
		"not enabled": {details, failed, run, false},
		"not run":     {details, started, failed, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := &experimentResource{client: fakeLitmus(t, map[string]answer{
				"getExperiment": test.get, "updateCronExperimentState": test.enable, "runChaosExperiment": test.run,
			})}
			var state experimentResourceModel
			var diags diag.Diagnostics
			r.finish(t.Context(), scheduledExperiment(true), fakePrivate{}, func(m experimentResourceModel) diag.Diagnostics {
				state = m
				return nil
			}, &diags)
			if state.ID.ValueString() != "id" || state.ScheduleEnabled.ValueBool() != test.want || diags.HasError() == test.want {
				t.Errorf("state = %+v, diagnostics = %v", state, diags)
			}
		})
	}
}

func TestWaitForAgent(t *testing.T) {
	timeout, interval := agentTimeout, agentInterval
	t.Cleanup(func() { agentTimeout, agentInterval = timeout, interval })
	agentTimeout, agentInterval = 5*time.Millisecond, time.Millisecond
	infrastructures := func(items string) answer {
		return answer{body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[` + items + `]}}}`}
	}
	for name, test := range map[string]struct {
		list    answer
		wantErr string
	}{
		"connected":     {infrastructures(`{"infraID":"infra","isActive":true}`), ""},
		"not connected": {infrastructures(`{"infraID":"infra","name":"k3s"}`), `"k3s" did not connect`},
		"missing":       {infrastructures(``), "not found"},
		"not read":      {answer{status: http.StatusBadGateway}, "502"},
	} {
		r := &experimentResource{client: fakeLitmus(t, map[string]answer{"listInfras": test.list})}
		err := r.waitForAgent(t.Context(), "project", "infra")
		if test.wantErr == "" && err != nil || test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := &experimentResource{client: fakeLitmus(t, map[string]answer{"listInfras": infrastructures(`{"infraID":"infra"}`)})}
	if err := r.waitForAgent(ctx, "project", "infra"); !errors.Is(err, context.Canceled) {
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

func TestExperimentFindAndDelete(t *testing.T) {
	fails := func(message string) answer { return answer{body: `{"errors":[{"message":"` + message + `"}]}`} }
	exists := answer{body: `{"role":"Owner"}`}
	gone := answer{http.StatusBadRequest, `{"error":"project does not exist"}`}
	active := answer{body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[{"infraID":"infra","isActive":true}]}}}`}
	inactive := answer{body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[{"infraID":"infra"}]}}}`}
	deleted := answer{body: `{"data":{"deleteChaosExperiment":true}}`}
	for name, test := range map[string]struct {
		get, role, remove, list answer
		enabled                 bool
		wantErr, wantWarning    bool
	}{
		"deleted":         {remove: deleted, list: active, enabled: true},
		"agent away":      {remove: deleted, list: inactive, enabled: true, wantWarning: true},
		"paused":          {remove: deleted},
		"already gone":    {get: fails("no matching experiments"), role: exists, remove: fails("chaos experiment already deleted")},
		"project gone":    {get: fails("permission_denied"), role: gone, remove: fails("permission_denied")},
		"something else":  {get: fails("mongo: no documents in result"), role: exists, remove: fails("mongo: no documents in result"), wantErr: true},
		"no answer":       {get: answer{status: http.StatusBadGateway}, role: exists, remove: answer{status: http.StatusBadGateway}, wantErr: true},
		"still in Litmus": {get: experimentAnswer(t, "{}"), role: exists, remove: fails("failed"), wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := &experimentResource{client: fakeLitmus(t, map[string]answer{
				"getExperiment": test.get, "/auth/get_project_role/project": test.role, "deleteChaosExperiment": test.remove, "listInfras": test.list,
			})}
			var resp fwresource.DeleteResponse
			r.Delete(t.Context(), fwresource.DeleteRequest{State: stateOf(t, r, scheduledExperiment(test.enabled))}, &resp)
			if resp.Diagnostics.HasError() != test.wantErr || (resp.Diagnostics.WarningsCount() > 0) != test.wantWarning {
				t.Errorf("diagnostics = %v", resp.Diagnostics)
			}
		})
	}
}
