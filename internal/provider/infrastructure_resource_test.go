package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

const infrastructureAddress = "litmus-chaos_infrastructure.test"

// infrastructureConfig returns a project, an environment and an infrastructure with these attributes.
func infrastructureConfig(project, attributes string) string {
	return projectConfig(project) + fmt.Sprintf(`
resource "litmus-chaos_environment" "test" {
  project_id = litmus-chaos_project.test.id
  name       = "test"
  type       = "NON_PROD"
}
resource "litmus-chaos_infrastructure" "test" {
  project_id     = litmus-chaos_project.test.id
  environment_id = litmus-chaos_environment.test.id
  %s
}
`, attributes)
}

func expectInfrastructure(want plancheck.ResourceActionType) resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(infrastructureAddress, want)}}
}

func TestAccInfrastructureResource(t *testing.T) {
	client := testAccUserClient(t, testAccClient(t))
	project := acctest.RandomWithPrefix("tf-acc")
	var projectID, id string

	const minimal = `
  name  = "test"
  scope = "cluster"`
	remember := func(s *terraform.State) error {
		attributes := s.RootModule().Resources[infrastructureAddress].Primary.Attributes
		projectID, id = attributes["project_id"], attributes["id"]
		if key := attributes["access_key"]; key == "" || !strings.Contains(attributes["manifest"], "ACCESS_KEY: "+key) {
			return errors.New("the access key is not the one in the manifest")
		}
		_, err := client.GetInfrastructure(t.Context(), projectID, id)
		return err
	}
	// replaced checks that the previous infrastructure is gone, and remembers the new one.
	replaced := func(s *terraform.State) error {
		if _, err := client.GetInfrastructure(t.Context(), projectID, id); !errors.Is(err, litmus.ErrNotFound) {
			return fmt.Errorf("infrastructure %s is still in Litmus: %w", id, err)
		}
		return remember(s)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      infrastructureConfig(project, "name = \"test\"\n  scope = \"galaxy\""),
				ExpectError: regexp.MustCompile("namespace"),
			},
			{
				Config:      infrastructureConfig(project, minimal+"\n  node_selector = { a = \"b,c=d\" }"),
				ExpectError: regexp.MustCompile("cannot have commas"),
			},
			{
				Config: infrastructureConfig(project, minimal),
				Check: resource.ComposeAggregateTestCheckFunc(
					remember,
					resource.TestCheckResourceAttr(infrastructureAddress, "description", ""),
					resource.TestCheckResourceAttr(infrastructureAddress, "tags.#", "0"),
					resource.TestCheckResourceAttr(infrastructureAddress, "platform_name", "Others"),
					resource.TestCheckResourceAttr(infrastructureAddress, "namespace", "litmus"),
					resource.TestCheckResourceAttr(infrastructureAddress, "service_account", "litmus"),
				),
			},
			{
				ResourceName:      infrastructureAddress,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(*terraform.State) (string, error) { return projectID + "/" + id, nil },
				// Litmus writes the same manifest a bit differently.
				ImportStateVerifyIgnore: []string{"manifest"},
			},
			{
				ResourceName:  infrastructureAddress,
				ImportState:   true,
				ImportStateId: "only-one-id",
				ExpectError:   regexp.MustCompile("project_id/infrastructure_id"),
			},
			{
				Config: infrastructureConfig(project, minimal+`
  description            = "Described"
  tags                   = ["b", "a"]
  platform_name          = "k3s"
  namespace              = "chaos"
  service_account        = "agent"
  namespace_exists       = true
  service_account_exists = true
  skip_tls_verify        = true`),
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionReplace),
				Check: resource.ComposeAggregateTestCheckFunc(replaced,
					resource.TestCheckResourceAttrWith(infrastructureAddress, "manifest", func(manifest string) error {
						if strings.Contains(manifest, "kind: Namespace\n") || !strings.Contains(manifest, "namespace: chaos") ||
							!strings.Contains(manifest, `SKIP_SSL_VERIFY: "true"`) || !strings.Contains(manifest, "serviceAccountName: agent") {
							return errors.New("the manifest does not follow the settings")
						}
						return nil
					}),
					func(*terraform.State) error {
						got, err := client.GetInfrastructure(t.Context(), projectID, id)
						if err == nil && (got.Description != "Described" || len(got.Tags) != 2 || got.PlatformName != "k3s") {
							return fmt.Errorf("infrastructure = %+v", got)
						}
						return err
					},
				),
			},
			{
				Config:           infrastructureConfig(project, minimal),
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionReplace),
				Check:            replaced,
			},
			{
				// Litmus does not tell this one when reading, but it still replaces.
				Config:           infrastructureConfig(project, minimal+"\n  skip_tls_verify = true"),
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionReplace),
				Check:            replaced,
			},
			{
				PreConfig: func() {
					if err := client.DeleteInfrastructure(t.Context(), projectID, id); err != nil {
						t.Fatal(err)
					}
				},
				Config:           infrastructureConfig(project, minimal),
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionCreate),
				Check:            remember,
			},
			{
				PreConfig: func() {
					if err := client.DeleteProject(t.Context(), projectID); err != nil {
						t.Fatal(err)
					}
				},
				Config:           infrastructureConfig(project, minimal),
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionCreate),
				Check:            remember,
			},
			{
				Config: projectConfig(project),
				Check: func(*terraform.State) error {
					if _, err := client.GetInfrastructure(t.Context(), projectID, id); !errors.Is(err, litmus.ErrNotFound) {
						return fmt.Errorf("infrastructure %s is still in Litmus: %w", id, err)
					}
					return nil
				},
			},
		},
	})
}

// Replacing an infrastructure disconnects its agent, so an import has to find out all of its
// settings.
func TestAccInfrastructureImport(t *testing.T) {
	client := testAccUserClient(t, testAccClient(t))
	name := acctest.RandomWithPrefix("tf-acc")
	project, err := client.CreateProject(t.Context(), litmus.CreateProjectRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.DeleteProject(context.WithoutCancel(t.Context()), project.ID); err != nil {
			t.Error(err)
		}
	})
	environment, err := client.CreateEnvironment(t.Context(), project.ID, litmus.CreateEnvironmentRequest{
		ID: name, Name: name, Type: litmus.EnvironmentTypeNonProd,
	})
	if err != nil {
		t.Fatal(err)
	}
	registration, err := client.RegisterInfrastructure(t.Context(), project.ID, litmus.RegisterInfrastructureRequest{
		Name: "test", EnvironmentID: environment.ID, Scope: litmus.InfrastructureScopeCluster, PlatformName: "Kubernetes", ServiceAccount: "litmus-admin",
		SkipTLSVerify: true, NamespaceExists: true, ServiceAccountExists: true, NodeSelector: "a=true,b=",
		Tolerations: []litmus.Toleration{{Key: "chaos", Operator: "Exists", Effect: "NoExecute", Seconds: new(60)}, {Operator: "Exists"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`
resource "litmus-chaos_infrastructure" "test" {
  project_id      = %q
  environment_id  = %q
  name            = "test"
  scope           = "cluster"
  platform_name   = "Kubernetes"
  skip_tls_verify = true

  namespace_exists       = true
  service_account        = "litmus-admin"
  service_account_exists = true

  node_selector = { a = "true", b = "" }
  tolerations = [
    { key = "chaos", operator = "Exists", effect = "NoExecute", toleration_seconds = 60 },
    { operator = "Exists" },
  ]
}
`, project.ID, environment.ID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             config,
				ResourceName:       infrastructureAddress,
				ImportState:        true,
				ImportStateId:      project.ID + "/" + registration.ID,
				ImportStatePersist: true,
			},
			{
				Config:           config,
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionNoop),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(infrastructureAddress, "id", registration.ID),
					resource.TestCheckResourceAttrSet(infrastructureAddress, "access_key"),
				),
			},
			{
				Config:           strings.Replace(config, "toleration_seconds = 60", "toleration_seconds = 61", 1),
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionReplace),
			},
		},
	})
}

// A real agent connects with the manifest in the state.
func TestAccInfrastructureAgent(t *testing.T) {
	admin := testAccClient(t)
	if os.Getenv("LITMUS_TEST_HOST") != "" {
		t.Skip("needs the cluster in dev/compose.yaml")
	}
	client := testAccUserClient(t, admin)
	project := acctest.RandomWithPrefix("tf-acc")
	config := infrastructureConfig(project, fmt.Sprintf(`
  name          = "k3s"
  scope         = "namespace"
  namespace     = %q
  node_selector = { "kubernetes.io/os" = "linux" }
  tolerations = [{
    key                = "chaos"
    operator           = "Equal"
    value              = "allowed"
    effect             = "NoExecute"
    toleration_seconds = 60
  }]`, project))
	kubectl(t, "", "create", "namespace", project)
	t.Cleanup(func() { kubectl(t, "", "delete", "namespace", project, "--wait=false") })

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: func(s *terraform.State) error {
					attributes := s.RootModule().Resources[infrastructureAddress].Primary.Attributes
					kubectl(t, attributes["manifest"], "apply", "-f", "-")
					spec := kubectl(t, "", "-n", project, "get", "deployment", "subscriber", "-o", "jsonpath={.spec.template.spec}")
					if !strings.Contains(spec, `"kubernetes.io/os":"linux"`) || !strings.Contains(spec, `"tolerationSeconds":60`) {
						return fmt.Errorf("the agent does not have the node selector and tolerations: %s", spec)
					}
					var err error
					for start := time.Now(); time.Since(start) < 5*time.Minute; time.Sleep(time.Second) { // it downloads an image
						var infrastructure *litmus.Infrastructure
						infrastructure, err = client.GetInfrastructure(t.Context(), attributes["project_id"], attributes["id"])
						if err == nil && infrastructure.IsActive {
							return nil
						}
					}
					return fmt.Errorf("the agent did not connect: %w\n%s", err,
						kubectl(t, "", "-n", project, "describe", "pods", "-l", "app=subscriber"))
				},
			},
			{
				// Litmus gave the agent another key, which changes nothing for Terraform.
				Config:           config,
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionNoop),
			},
			{
				// It changes nothing with this scope, so the agent stays connected.
				Config:           strings.Replace(config, "node_selector", "namespace_exists = true\n  node_selector", 1),
				ConfigPlanChecks: expectInfrastructure(plancheck.ResourceActionUpdate),
			},
		},
	})
}

// kubectl runs in the cluster of dev/compose.yaml.
func kubectl(t *testing.T, stdin string, arguments ...string) string {
	t.Helper()
	arguments = append([]string{"compose", "-f", "../../dev/compose.yaml", "exec", "-T", "k3s", "kubectl"}, arguments...)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", arguments...)
	command.Stdin = strings.NewReader(stdin)
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", arguments[7:], err, out)
	}
	return string(out)
}

func TestInfrastructureFailures(t *testing.T) {
	fails := func(message string) answer { return answer{body: `{"errors":[{"message":"` + message + `"}]}`} }
	list := func(infrastructures string) answer {
		return answer{body: `{"data":{"listInfras":{"totalNoOfInfras":1,"infras":[` + infrastructures + `]}}}`}
	}
	denied := fails("permission_denied: rpc error: code = Unknown desc = auth gRPC - Unauthorized")
	noUser := fails("permission_denied: rpc error: code = Unknown desc = mongo: no documents in result")
	broken := answer{http.StatusInternalServerError, `{"error":"server_error"}`}
	noRole := answer{body: `{"role":"N/A"}`}
	tests := map[string]struct {
		list, remove, role answer
		wantGone           bool
	}{
		"gone":            {list(""), fails("mongo: no documents in result"), noRole, true},
		"project gone":    {denied, denied, answer{http.StatusBadRequest, `{"error":"project does not exist"}`}, true},
		"not a member":    {denied, denied, noRole, false},
		"user is missing": {noUser, noUser, noRole, false},
		"outage":          {broken, broken, broken, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &infrastructureResource{client: fakeLitmus(t, map[string]answer{
				"listInfras":                     test.list,
				"deleteInfra":                    test.remove,
				"/auth/get_project_role/project": test.role,
			})}
			state := infrastructureState(t, r)

			read := fwresource.ReadResponse{State: state}
			r.Read(t.Context(), fwresource.ReadRequest{State: state}, &read)
			if warned := read.Diagnostics.WarningsCount() > 0; warned != (name == "project gone") {
				t.Errorf("read: %v", read.Diagnostics)
			}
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

func TestRegisterInfrastructureFailures(t *testing.T) {
	for name, test := range map[string]struct {
		answer      answer
		wantUnclear bool
	}{
		"refused":             {answer{body: `{"errors":[{"message":"Invalid EnvironmentID"}]}`}, false},
		"denied":              {answer{body: `{"errors":[{"message":"permission_denied"}]}`}, false},
		"failed after saving": {answer{body: `{"errors":[{"message":"failed to open the file"}]}`}, true},
		"lost":                {answer{status: http.StatusGatewayTimeout}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := &infrastructureResource{client: fakeLitmus(t, map[string]answer{"registerInfra": test.answer})}
			state := infrastructureState(t, r)
			plan := tfsdk.Plan(state)
			state.RemoveResource(t.Context())
			resp := fwresource.CreateResponse{State: state}
			r.Create(t.Context(), fwresource.CreateRequest{Plan: plan}, &resp)
			if !resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
				t.Errorf("state = %v, %v", resp.State.Raw, resp.Diagnostics)
			}
			if got := strings.Contains(fmt.Sprint(resp.Diagnostics), "may have registered it"); got != test.wantUnclear {
				t.Errorf("diagnostics = %v", resp.Diagnostics)
			}
		})
	}
}

func TestRegisterInfrastructureRequest(t *testing.T) {
	var got litmus.RegisterInfrastructureRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body := struct {
			Variables struct {
				Request *litmus.RegisterInfrastructureRequest
			}
		}{}
		body.Variables.Request = &got
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"data":{"registerInfra":{"infraID":"id","manifest":"  ACCESS_KEY: secret\n"}}}`))
	}))
	defer server.Close()
	client, err := litmus.New(t.Context(), server.URL, litmus.Credentials{Token: "token"})
	if err != nil {
		t.Fatal(err)
	}
	r := &infrastructureResource{client: client}
	state := infrastructureState(t, r)
	plan := tfsdk.Plan(state)
	var model infrastructureResourceModel
	diags := plan.Get(t.Context(), &model)
	text := types.StringValue
	model.Description, model.PlatformName, model.Namespace, model.ServiceAccount = text("described"), text("AWS"), text("chaos"), text("agent")
	model.Tags = types.SetValueMust(types.StringType, []attr.Value{text("tag")})
	model.ServiceAccountExists = types.BoolValue(true)
	model.NodeSelector = types.MapValueMust(types.StringType, map[string]attr.Value{"b": text("2"), "a": text("1")})
	tolerations, d := types.ListValueFrom(t.Context(), model.Tolerations.ElementType(t.Context()), []tolerationModel{
		{Key: text("key"), Operator: text("Equal"), Value: text("value"), Effect: text("NoExecute"), Seconds: types.Int32Value(0)},
	})
	diags.Append(d...)
	model.Tolerations = tolerations
	diags.Append(plan.Set(t.Context(), model)...)
	state.RemoveResource(t.Context())
	resp := fwresource.CreateResponse{State: state}
	r.Create(t.Context(), fwresource.CreateRequest{Plan: plan}, &resp)
	diags.Append(resp.Diagnostics...)
	if diags.HasError() {
		t.Fatal(diags)
	}
	want := litmus.RegisterInfrastructureRequest{
		Name: "name", EnvironmentID: "environment", Scope: "cluster", Description: "described", Tags: []string{"tag"},
		PlatformName: "AWS", Namespace: "chaos", ServiceAccount: "agent", ServiceAccountExists: true, NodeSelector: "a=1,b=2",
		Tolerations: []litmus.Toleration{{Key: "key", Operator: "Equal", Value: "value", Effect: "NoExecute", Seconds: new(0)}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
	}
}

// Litmus cannot change infrastructures, so a setting that does not replace them is a setting
// whose changes are ignored.
func TestInfrastructureChangesReplace(t *testing.T) {
	r := &infrastructureResource{}
	var schema fwresource.SchemaResponse
	r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
	for name, attribute := range schema.Schema.Attributes {
		if !attribute.IsRequired() && !attribute.IsOptional() {
			continue
		}
		// The modifiers have no exported types, but they describe what they do.
		var descriptions []string
		add := func(modifier planmodifier.Describer) {
			descriptions = append(descriptions, modifier.Description(t.Context()))
		}
		switch a := attribute.(type) {
		case rschema.StringAttribute:
			for _, modifier := range a.PlanModifiers {
				add(modifier)
			}
		case rschema.BoolAttribute:
			for _, modifier := range a.PlanModifiers {
				add(modifier)
			}
		case rschema.SetAttribute:
			for _, modifier := range a.PlanModifiers {
				add(modifier)
			}
		case rschema.MapAttribute:
			for _, modifier := range a.PlanModifiers {
				add(modifier)
			}
		case rschema.ListNestedAttribute:
			for _, modifier := range a.PlanModifiers {
				add(modifier)
			}
		}
		if got := strings.Join(descriptions, " "); !strings.Contains(got, "destroy and recreate") && !strings.HasPrefix(got, "Replaces it") {
			t.Errorf("%s does not replace the infrastructure: %q", name, got)
		}
	}
}

// Manifests have accounts of their own, which may have the same name as the one of the agent.
func TestImportServiceAccount(t *testing.T) {
	const rest = `
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: litmus-admin
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: argo-chaos
---
kind: ConfigMap
metadata:
  name: subscriber-config
data:
  SKIP_SSL_VERIFY: "false"
---
kind: Deployment
metadata:
  name: subscriber
`
	for _, name := range []string{"litmus", "litmus-admin", "argo-chaos"} {
		for _, exists := range []bool{true, false} {
			manifest := rest
			if !exists {
				manifest = "---\nkind: ServiceAccount\nmetadata:\n  name: " + name + rest
			}
			model := infrastructureResourceModel{ServiceAccount: types.StringValue(name), Scope: types.StringValue("cluster")}
			if diags := model.setSettings(t.Context(), manifest); diags.HasError() {
				t.Fatal(diags)
			}
			if got := model.ServiceAccountExists.ValueBool(); got != exists {
				t.Errorf("%s: exists = %v, want %v", name, got, exists)
			}
		}
	}
}

func infrastructureState(t *testing.T, r *infrastructureResource) tfsdk.State {
	t.Helper()
	var schema fwresource.SchemaResponse
	r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
	objectType := schema.Schema.Type().TerraformType(t.Context())
	state := tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(objectType, nil)}
	tolerations, ok := schema.Schema.Attributes["tolerations"].GetType().(types.ListType)
	if !ok {
		t.Fatal("tolerations is not a list")
	}
	text := types.StringValue
	diags := state.Set(t.Context(), infrastructureResourceModel{
		ID: text("id"), ProjectID: text("project"), EnvironmentID: text("environment"), Name: text("name"), Scope: text("cluster"),
		Tags:         types.SetValueMust(types.StringType, nil),
		NodeSelector: types.MapNull(types.StringType),
		Tolerations:  types.ListNull(tolerations.ElemType),
		Manifest:     text("manifest"),
	})
	if diags.HasError() {
		t.Fatal(diags)
	}
	return state
}
