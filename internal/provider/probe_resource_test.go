package provider

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

func TestAccProbeResource(t *testing.T) {
	client := testAccUserClient(t, testAccClient(t))
	const address = "litmus-chaos_probe.test"
	project := acctest.RandomWithPrefix("tf-acc")
	config := func(attributes string) string {
		return fmt.Sprintf(`
resource "litmus-chaos_project" "test" {
  name = %q
}
resource "litmus-chaos_probe" "test" {
  project_id = litmus-chaos_project.test.id
  name       = "test probe"
  interval   = "2s"
  %s
}
`, project, attributes)
	}
	const (
		settings = `
  timeout            = "5s"
  description        = "Described"
  tags               = ["b", "a"]
  attempts           = 2
  polling_interval   = "500ms"
  stop_on_failure    = true
`
		get = `
  timeout = "5s"
  http = {
    url           = "http://example.com"
    criteria      = "=="
    response_code = "200"
  }`
		oneOf = `
  http = {
    url           = "https://example.com"
    criteria      = "oneOf"
    response_code = "200,201"
  }`
		command = `
  initial_delay = "4s"
  command = {
    command    = "echo 1"
    comparator = { type = "int", criteria = ">=", value = "1" }
    source     = jsonencode({ image = "busybox", hostNetwork = false, env = [{ name = "A", value = "b" }] })
  }`
		prometheus = `
  prometheus = {
    endpoint   = "http://prometheus"
    query      = "up"
    criteria   = "=="
    value      = "1"
  }`
		kubernetes = `
  kubernetes = {
    group          = "apps"
    version        = "v1"
    resource       = "deployments"
    namespace      = "default"
    label_selector = "app=a"
    operation      = "present"
  }`
	)
	action := func(want plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, want)}}
	}
	var projectID string
	inLitmus := func(kind litmus.ProbeType, check func(*litmus.Probe) bool) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			projectID = s.RootModule().Resources[address].Primary.Attributes["project_id"]
			probe, err := client.GetProbe(t.Context(), projectID, "test probe")
			if err == nil && (probe.Type != kind || !check(probe)) {
				return fmt.Errorf("probe = %+v", probe)
			}
			return err
		}
	}
	invalid := func(attributes, want string) resource.TestStep {
		return resource.TestStep{Config: config(attributes), PlanOnly: true, ExpectError: regexp.MustCompile(want)}
	}
	imported := func(ignore ...string) resource.TestStep {
		return resource.TestStep{
			ResourceName: address, ImportState: true, ImportStateVerify: true, ImportStateVerifyIgnore: ignore,
			ImportStateVerifyIdentifierAttribute: "name",
			ImportStateIdFunc:                    func(*terraform.State) (string, error) { return projectID + "/test probe", nil },
		}
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			invalid(`timeout = "5"`+prometheus, "Invalid duration"),
			invalid(`timeout = "5s"`, `one\s+\(and\s+only\s+one\)`),
			invalid(`timeout = "5s"`+prometheus+kubernetes, `one\s+\(and\s+only\s+one\)`),
			invalid(`timeout = "5s"`+"\n"+`initial_delay = "1s"`+kubernetes, "Unexpected initial_delay"),
			invalid(`timeout = "5s"`+"\n"+`initial_delay = "1s"`+oneOf, "Unexpected initial_delay"),
			invalid(`
  timeout = "5s"
  http = { url = "http://x", method = "POST", criteria = "==", response_code = "200" }`, "GET"),
			invalid(`
  timeout = "5s"
  http = { url = "http://x", criteria = "oneOf", response_code = "[200,201]" }`, "commas"),
			invalid(`
  timeout = "5s"
  kubernetes = { version = "v1", resource = "pods", namespace = "prod", operation = "delete" }`, "Missing selector"),
			invalid(`
  timeout = "5s"
  prometheus = { endpoint = "x", query = "up{a=\"b\"}", criteria = "==", value = "1" }`, "single\\s+quotes"),
			invalid(`
  timeout = "5s"
  command = { command = "x", comparator = { type = "string", criteria = "==", value = "x" } }`, "Invalid criteria"),
			invalid(`
  timeout = "5s"
  command = { command = "x", source = "{}", comparator = { type = "int", criteria = "==", value = "1" } }`, "Invalid source"),
			invalid(`
  timeout = "5s"
  prometheus = { endpoint = "x", criteria = "==", value = "1" }`, `one\s+\(and\s+only\s+one\)`),
			invalid(`timeout = "0s"`+prometheus, "Invalid duration"),
			invalid(`
  timeout = "5s"
  http = { url = "http://x", criteria = "!=", response_code = "200,201" }`, "Invalid response_code"),
			invalid(`
  timeout = "5s"
  command = { command = "x", comparator = { type = "string", criteria = "contains", value = "a,b" } }`, "Invalid value"),
			invalid(`
  timeout = "5s"
  prometheus = { endpoint = "x", query = "up", criteria = "<", value = "10%" }`, "Invalid value"),
			invalid(`
  timeout = "5s"
  prometheus = { endpoint = "x", query = "label_replace(up, 'a', '$1', 'b', '(.*)')", criteria = "<", value = "1" }`, "Invalid query"),
			{
				Config: config(get),
				Check:  inLitmus(litmus.ProbeTypeHTTP, func(p *litmus.Probe) bool { return p.HTTP.Method.Get != nil && p.HTTP.Attempts == 0 }),
			},
			imported(),
			{
				Config:           config(settings + oneOf),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check: inLitmus(litmus.ProbeTypeHTTP, func(p *litmus.Probe) bool {
					return p.HTTP.Method.Get.ResponseCode == "200,201" && p.HTTP.Attempts == 2 && p.HTTP.StopOnFailure && len(p.Tags) == 2
				}),
			},
			imported(),
			{
				// Attributes left out are cleared.
				Config:           config(get),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check: inLitmus(litmus.ProbeTypeHTTP, func(p *litmus.Probe) bool {
					return p.HTTP.Method.Get != nil && p.HTTP.Attempts == 0 && p.HTTP.PollingInterval == "" && len(p.Tags) == 0
				}),
			},
			{
				Config:           config(settings + command),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus(litmus.ProbeTypeCommand, func(p *litmus.Probe) bool { return p.Command.Comparator.Criteria == ">=" }),
			},
			imported("command.source"), // Litmus writes it differently
			{
				Config:           config(settings + prometheus),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus(litmus.ProbeTypePrometheus, func(p *litmus.Probe) bool { return p.Prometheus.Query == "up" }),
			},
			imported(),
			{
				Config:           config(settings + kubernetes),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus(litmus.ProbeTypeKubernetes, func(p *litmus.Probe) bool { return p.Kubernetes.LabelSelector == "app=a" }),
			},
			imported(),
			{
				PreConfig: func() {
					if err := client.DeleteProbe(t.Context(), projectID, "test probe"); err != nil {
						t.Fatal(err)
					}
				},
				Config:           config(settings + kubernetes),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
			},
			{
				// As the documentation says to write it.
				Config: strings.Replace(config(settings+prometheus), `"up"`, `"label_replace(up, 'a', '\\$1', 'b', '(.*)')"`, 1),
				Check: inLitmus(litmus.ProbeTypePrometheus, func(p *litmus.Probe) bool {
					return p.Prometheus.Query == `label_replace(up, 'a', '\$1', 'b', '(.*)')`
				}),
			},
			{
				Config: config(settings+kubernetes) + `
resource "litmus-chaos_probe" "same" {
  project_id = litmus-chaos_project.test.id
  name       = "test probe"
  timeout    = "1s"
  interval   = "1s"
  kubernetes = { version = "v1", resource = "pods", operation = "absent" }
}
`,
				ExpectError: regexp.MustCompile("(?s)already exists.*import"),
			},
		},
	})
}

func TestProbeFailures(t *testing.T) {
	denied := answer{body: `{"errors":[{"message":"permission_denied"}]}`}
	broken := answer{status: http.StatusBadGateway}
	tests := map[string]struct {
		list, remove, role answer
		wantGone           bool
	}{
		"gone":         {list: answer{body: `{"data":{"listProbes":[]}}`}, remove: denied, wantGone: true},
		"project gone": {list: denied, remove: denied, role: answer{http.StatusBadRequest, `{"error":"project does not exist"}`}, wantGone: true},
		"not a member": {list: denied, remove: denied, role: answer{body: `{"role":"N/A"}`}},
		"outage":       {list: broken, remove: broken, role: broken},
		"unknown type": {list: answer{body: `{"data":{"listProbes":[{"name":"name","type":"newProbe"}]}}`}, remove: denied},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &probeResource{client: fakeLitmus(t, map[string]answer{
				"listProbes": test.list, "deleteProbe": test.remove, "/auth/get_project_role/project": test.role,
			})}
			state := stateOf(t, r, probeResourceModel{
				ProjectID: types.StringValue("project"), Name: types.StringValue("name"), Tags: types.SetValueMust(types.StringType, nil),
			})
			read := fwresource.ReadResponse{State: state}
			r.Read(t.Context(), fwresource.ReadRequest{State: state}, &read)
			if read.Diagnostics.HasError() == test.wantGone || read.State.Raw.IsNull() != test.wantGone {
				t.Errorf("read: state = %v, %v", read.State.Raw, read.Diagnostics)
			}
			deleted := fwresource.DeleteResponse{State: state}
			r.Delete(t.Context(), fwresource.DeleteRequest{State: state}, &deleted)
			if deleted.Diagnostics.HasError() == test.wantGone {
				t.Errorf("delete: %v", deleted.Diagnostics)
			}
		})
	}
}

// Every setting has to reach the agent, because Litmus drops some without an error.
func TestAccProbeManifest(t *testing.T) {
	client := testAccUserClient(t, testAccClient(t))
	project, err := client.CreateProject(t.Context(), litmus.CreateProjectRequest{Name: acctest.RandomWithPrefix("tf-acc")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.DeleteProject(context.WithoutCancel(t.Context()), project.ID); err != nil {
			t.Error(err)
		}
	})
	text := types.StringValue
	comparator := &comparatorModel{Type: text("string"), Criteria: text("contains"), Value: text("the value")}
	tests := map[string]struct {
		set  func(m *probeResourceModel)
		want []string
	}{
		"http": {
			func(m *probeResourceModel) {
				m.HTTP = &httpProbeModel{URL: text("the url"), Method: text("GET"), Criteria: text("oneOf"), ResponseCode: text("200,201")}
			}, []string{"the url", "get", "oneOf", "200,201"},
		},
		"command": {
			func(m *probeResourceModel) {
				m.InitialDelay = text("13s")
				m.Command = &commandProbeModel{Command: text("the command"), Comparator: comparator, Source: text(`{"image":"the image"}`)}
			}, []string{"13s", "the command", "string", "contains", "the value", "the image"},
		},
		"prometheus": {
			func(m *probeResourceModel) {
				m.InitialDelay = text("13s")
				m.Prometheus = &prometheusProbeModel{Endpoint: text("the endpoint"), Query: text("the query"), Criteria: text("!="), Value: text("0.5")}
			}, []string{"13s", "the endpoint", "the query", "!=", "0.5"},
		},
		"prometheus with a file": {
			func(m *probeResourceModel) {
				m.Prometheus = &prometheusProbeModel{Endpoint: text("the endpoint"), QueryPath: text("the path"), Criteria: text("=="), Value: text("1")}
			}, []string{"the path"},
		},
		"kubernetes": {
			func(m *probeResourceModel) {
				m.Kubernetes = &kubernetesProbeModel{
					Group: text("the group"), Version: text("v7"), Resource: text("the resource"), Namespace: text("the namespace"),
					FieldSelector: text("field=1"), LabelSelector: text("label=1"), Operation: text("delete"),
				}
			}, []string{"the group", "v7", "the resource", "the namespace", "field=1", "label=1", "delete"},
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			model := probeResourceModel{
				Name: text(name), Tags: types.SetValueMust(types.StringType, nil), Timeout: text("11s"), Interval: text("12s"),
				Attempts: types.Int64Value(17), PollingInterval: text("14s"), StopOnFailure: types.BoolValue(true),
			}
			test.set(&model)
			var diags diag.Diagnostics
			spec := model.spec(t.Context(), &diags)
			if _, err := client.CreateProbe(t.Context(), project.ID, spec); err != nil || diags.HasError() {
				t.Fatal(err, diags)
			}
			manifest, err := client.GetProbeManifest(t.Context(), project.ID, name, litmus.ProbeModeContinuous)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range append(test.want, "11s", "12s", "14s", "17", `"stopOnFailure":true`) {
				if !strings.Contains(manifest, want) {
					t.Errorf("the agent does not get %s: %s", want, manifest)
				}
			}
		})
	}
}

// Litmus drops the fields it does not know. The warning has their names, not their values.
func TestIgnoredSource(t *testing.T) {
	const kept = `{"name":"name","type":"cmdProbe","kubernetesCMDProperties":{"command":"x","source":"{\"image\":\"x\"}"}}`
	text := types.StringValue
	r := &probeResource{client: fakeLitmus(t, map[string]answer{
		"addProbe":    {body: `{"data":{"addProbe":` + kept + `}}`},
		"updateProbe": {body: `{"data":{"updateProbe":"ok"}}`},
		"listProbes":  {body: `{"data":{"listProbes":[` + kept + `]}}`},
	})}
	state := stateOf(t, r, probeResourceModel{
		ProjectID: text("project"), Name: text("name"), Tags: types.SetValueMust(types.StringType, nil),
		Timeout: text("1s"), Interval: text("1s"),
		Command: &commandProbeModel{
			Command: text("x"), Comparator: &comparatorModel{Type: text("int"), Criteria: text("=="), Value: text("1")},
			Source: text(`{"image":"x","envv":[{"name":"TOKEN","value":"secret"}]}`),
		},
	})
	created := fwresource.CreateResponse{State: state}
	r.Create(t.Context(), fwresource.CreateRequest{Plan: tfsdk.Plan(state)}, &created)
	updated := fwresource.UpdateResponse{State: state}
	r.Update(t.Context(), fwresource.UpdateRequest{Plan: tfsdk.Plan(state), State: state}, &updated)
	for _, diags := range []diag.Diagnostics{created.Diagnostics, updated.Diagnostics} {
		got := fmt.Sprint(diags)
		if diags.HasError() || !strings.Contains(got, "all of: envv.") || strings.Contains(got, "secret") {
			t.Errorf("diagnostics = %v", got)
		}
	}
}

func TestExpectedValues(t *testing.T) {
	tests := []struct {
		kind, criteria, value string
		want                  bool
	}{
		{"string", "contains", "a b", true},
		{"string", "contains", "a,b", false},
		{"string", "matches", "^a{1,3}$", false},
		{"string", "equal", "", true},
		{"string", "contains", "", false},
		{"string", "contains", "(", true},
		{"string", "matches", "", false},
		{"string", "notMatches", "", false},
		{"string", "matches", "(", false},
		{"string", "notMatches", "^a+$", true},
		{"string", "oneOf", "a,b", true},
		{"string", "oneOf", "a", false},
		{"int", "==", "200", true},
		{"int", "==", "", false},
		{"int", ">=", "0.5", false},
		{"int", ">=", "200,299", false},
		{"int", "oneOf", "0, 1", false},
		{"int", "between", "200,299", true},
		{"int", "between", "1,2,3", false},
		{"float", "<=", "0.5", true},
		{"float", ">=", "10%", false},
	}
	for _, test := range tests {
		if err := checkExpected(test.kind, test.criteria, test.value); (err == nil) != test.want {
			t.Errorf("%s %s %q: %v", test.kind, test.criteria, test.value, err)
		}
	}
}

func TestShellVariables(t *testing.T) {
	for query, want := range map[string]bool{
		`up{job=~'foo$'}`: true, `label_replace(up, 'a', '\$1', 'b', '(.*)')`: true, `up{job=~'(a|b)$'}`: true,
		`label_replace(up, 'a', '$1', 'b', '(.*)')`: false, `$HOME`: false, `up{a='${b}'}`: false, `$(id)`: false,
		`$[1+1]`: false, `\\$HOME`: false, `\\\$HOME`: true,
	} {
		if got := !shellVariable.MatchString(query); got != want {
			t.Errorf("%s: valid = %v", query, got)
		}
	}
}

// People who import a probe have to know what it does not do.
func TestReadIgnoredSettings(t *testing.T) {
	const probe = `{"name":"name","type":"k8sProbe","k8sProperties":{"probeTimeout":"1s","interval":"1s","attempt":1,"retry":2,` +
		`"evaluationTimeout":"1s","version":"v1","resource":"pods","resourceNames":"db-0","operation":"present"}}`
	r := &probeResource{client: fakeLitmus(t, map[string]answer{"listProbes": {body: `{"data":{"listProbes":[` + probe + `]}}`}})}
	state := stateOf(t, r, probeResourceModel{
		ProjectID: types.StringValue("project"), Name: types.StringValue("name"), Tags: types.SetValueMust(types.StringType, nil),
	})
	resp := fwresource.ReadResponse{State: state}
	r.Read(t.Context(), fwresource.ReadRequest{State: state}, &resp)
	if got := fmt.Sprint(resp.Diagnostics); resp.Diagnostics.HasError() ||
		!strings.Contains(got, "sets the names of the resources, the evaluation timeout, the retries, which") {
		t.Errorf("diagnostics = %v", got)
	}
}

func TestSameJSON(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"", "", true},
		{`{"image":"x","hostNetwork":false,"env":[]}`, `{"image":"x"}`, true},
		{`{"a":{"b":""},"c":1}`, `{ "c": 1 }`, true},
		{`{"image":"x","imagee":"y"}`, `{"image":"x"}`, false},
		{`{"args":["","a"]}`, `{"args":["a"]}`, false},
		{`{"image":"x"}`, "", false},
	}
	for _, test := range tests {
		if got := isSameJSON(test.a, test.b); got != test.want {
			t.Errorf("isSameJSON(%s, %s) = %v", test.a, test.b, got)
		}
	}
}
