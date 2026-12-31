package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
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
  retries            = 3
  polling_interval   = "500ms"
  evaluation_timeout = "1m"
  stop_on_failure    = true
`
		get = `
  timeout = "5s"
  http = {
    url           = "http://example.com"
    method        = "GET"
    criteria      = "=="
    response_code = "200"
  }`
		post = `
  initial_delay = "4s"
  http = {
    url                  = "https://example.com"
    insecure_skip_verify = true
    method               = "POST"
    criteria             = "oneOf"
    response_code        = "[200,201]"
    content_type         = "text/plain"
    body                 = "hello"
  }`
		command = `
  command = {
    command    = "echo 1"
    comparator = { type = "int", criteria = ">=", value = "1" }
    source     = jsonencode({ image = "busybox", hostNetwork = false, env = [{ name = "A", value = "b" }] })
  }`
		prometheus = `
  prometheus = {
    endpoint   = "http://prometheus"
    query      = "up"
    comparator = { type = "float", criteria = "==", value = "1" }
  }`
		kubernetes = `
  kubernetes = {
    group          = "apps"
    version        = "v1"
    resource       = "deployments"
    namespace      = "default"
    resource_names = "a,b"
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
			invalid(`
  timeout = "5s"
  http = { url = "http://x", method = "GET", criteria = "==", response_code = "200", body = "x" }`, "Unexpected body"),
			invalid(`
  timeout = "5s"
  command = { command = "x", comparator = { type = "string", criteria = "==", value = "x" } }`, "Invalid criteria"),
			invalid(`
  timeout = "5s"
  command = { command = "x", source = "[]", comparator = { type = "int", criteria = "==", value = "1" } }`, "Invalid JSON"),
			invalid(`
  timeout = "5s"
  prometheus = { endpoint = "x", comparator = { type = "int", criteria = "==", value = "1" } }`, `one\s+\(and\s+only\s+one\)`),
			{
				Config: config(get),
				Check:  inLitmus(litmus.ProbeTypeHTTP, func(p *litmus.Probe) bool { return p.HTTP.Method.Get != nil && p.HTTP.Attempts == 0 }),
			},
			imported(),
			{
				Config:           config(settings + post),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check: inLitmus(litmus.ProbeTypeHTTP, func(p *litmus.Probe) bool {
					return p.HTTP.Method.Post != nil && p.HTTP.Attempts == 2 && p.HTTP.StopOnFailure && len(p.Tags) == 2
				}),
			},
			imported("http.content_type", "http.body"),
			{
				// Attributes left out are cleared.
				Config:           config(get),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check: inLitmus(litmus.ProbeTypeHTTP, func(p *litmus.Probe) bool {
					return p.HTTP.Method.Get != nil && p.HTTP.Attempts == 0 && p.HTTP.InitialDelay == "" && len(p.Tags) == 0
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
