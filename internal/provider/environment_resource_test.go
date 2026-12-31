package provider

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

func TestAccEnvironmentResource(t *testing.T) {
	admin := testAccClient(t)
	client := testAccUserClient(t, admin)
	project := acctest.RandomWithPrefix("tf-acc")
	const address = "litmus-chaos_environment.test"
	var projectID, id string

	config := func(attributes string) string {
		return fmt.Sprintf(`
resource "litmus-chaos_project" "test" {
  name = %q
}
resource "litmus-chaos_environment" "test" {
  project_id = litmus-chaos_project.test.id
  %s
}
`, project, attributes)
	}
	minimal := config(`
  name = "my staging-1"
  type = "NON_PROD"`)
	action := func(want plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, want)}}
	}
	remember := func(s *terraform.State) error {
		attributes := s.RootModule().Resources[address].Primary.Attributes
		projectID, id = attributes["project_id"], attributes["id"]
		_, err := client.GetEnvironment(t.Context(), projectID, id)
		return err
	}

	isGone := func(projectID, id string) error {
		if _, err := client.GetEnvironment(t.Context(), projectID, id); !errors.Is(err, litmus.ErrNotFound) {
			return fmt.Errorf("environment %s is still in Litmus: %w", id, err)
		}
		return nil
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			if _, err := client.GetProjectRole(t.Context(), projectID); !errors.Is(err, litmus.ErrNotFound) {
				return fmt.Errorf("project %s is still in Litmus: %w", projectID, err)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config:      config(`name = "x"` + "\n" + `type = "STAGING"`),
				ExpectError: regexp.MustCompile("NON_PROD"),
			},
			{
				Config:      config(`name = "x"` + "\n" + `type = "PROD"` + "\n" + `tags = [null]`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("(?i)null"),
			},
			{
				Config: minimal,
				Check: resource.ComposeAggregateTestCheckFunc(
					remember,
					resource.TestMatchResourceAttr(address, "id", regexp.MustCompile(`^my_staging1_[a-z0-9]{8}$`)),
					resource.TestCheckResourceAttr(address, "description", ""),
					resource.TestCheckResourceAttr(address, "tags.#", "0"),
				),
			},
			{
				// Another project can use the same name.
				Config: minimal + fmt.Sprintf(`
resource "litmus-chaos_project" "other" {
  name = "%s-other"
}
resource "litmus-chaos_environment" "other" {
  project_id = litmus-chaos_project.other.id
  name       = "my staging-1"
  type       = "NON_PROD"
}
`, project),
			},
			{
				ResourceName:      address,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(*terraform.State) (string, error) { return projectID + "/" + id, nil },
			},
			{
				ResourceName:  address,
				ImportState:   true,
				ImportStateId: "only-one-id",
				ExpectError:   regexp.MustCompile("project_id/environment_id"),
			},
			{
				Config: config(`
  name        = "renamed"
  type        = "PROD"
  description = "Described"
  tags        = ["b", "a"]`),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check: func(*terraform.State) error {
					got, err := client.GetEnvironment(t.Context(), projectID, id)
					if err != nil {
						return err
					}
					if got.Name != "renamed" || got.Type != litmus.EnvironmentTypeProd || got.Description != "Described" || len(got.Tags) != 2 {
						return fmt.Errorf("environment = %+v", got)
					}
					return nil
				},
			},
			{
				// Attributes left out are cleared.
				Config:           minimal,
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check: func(*terraform.State) error {
					got, err := client.GetEnvironment(t.Context(), projectID, id)
					if err == nil && (got.Description != "" || len(got.Tags) != 0) {
						return fmt.Errorf("environment = %+v", got)
					}
					return err
				},
			},
			{
				PreConfig: func() {
					if err := client.DeleteEnvironment(t.Context(), projectID, id); err != nil {
						t.Fatal(err)
					}
				},
				Config:           minimal,
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            remember,
			},
			{
				PreConfig: func() {
					if err := client.DeleteProject(t.Context(), projectID); err != nil {
						t.Fatal(err)
					}
				},
				Config:           minimal,
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            remember,
			},
			{
				Config: config(fmt.Sprintf(`
  id   = %q
  name = "my staging-1"
  type = "NON_PROD"`, project)),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check: resource.ComposeAggregateTestCheckFunc(
					func(*terraform.State) error { return isGone(projectID, id) },
					remember, resource.TestCheckResourceAttr(address, "id", project),
				),
			},
			{
				Config: config(fmt.Sprintf(`
  id   = %q
  name = "my staging-1"
  type = "NON_PROD"`, project)) + fmt.Sprintf(`
resource "litmus-chaos_environment" "clash" {
  project_id = litmus-chaos_project.test.id
  id         = %q
  name       = "clash"
  type       = "PROD"
}
`, project),
				ExpectError: regexp.MustCompile("Another environment has that ID"),
			},
			{
				// Destroys the environment and keeps its project.
				Config: fmt.Sprintf("resource \"litmus-chaos_project\" \"test\" {\n  name = %q\n}\n", project),
				Check:  func(*terraform.State) error { return isGone(projectID, id) },
			},
		},
	})
}

func TestEnvironmentFailures(t *testing.T) {
	const noDocuments = "mongo: no documents in result"
	fails := func(message string) answer { return answer{body: `{"errors":[{"message":"` + message + `"}]}`} }
	denied := fails("permission_denied: rpc error: code = Unknown desc = auth gRPC - Unauthorized")
	noUser := fails("permission_denied: rpc error: code = Unknown desc = " + noDocuments)
	broken := answer{http.StatusInternalServerError, `{"error":"server_error"}`}
	projectGone := answer{http.StatusBadRequest, `{"error":"project does not exist"}`}
	noRole := answer{body: `{"role":"N/A"}`}
	tests := map[string]struct {
		list, remove, role answer
		wantGone, wantWarn bool
	}{
		"gone":            {list: environmentList(), remove: fails(noDocuments), role: noRole, wantGone: true},
		"project gone":    {list: denied, remove: denied, role: projectGone, wantGone: true, wantWarn: true},
		"not a member":    {list: denied, remove: denied, role: noRole},
		"user is missing": {list: noUser, remove: noUser, role: noRole},
		"outage":          {list: broken, remove: broken, role: broken},
		"token expired":   {list: denied, remove: denied, role: answer{http.StatusUnauthorized, `{"error":"unauthorized"}`}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &environmentResource{client: fakeLitmus(t, map[string]answer{
				"listEnvironments":               test.list,
				"deleteEnvironment":              test.remove,
				"/auth/get_project_role/project": test.role,
			})}
			state := environmentState(t, r)

			read := fwresource.ReadResponse{State: state}
			r.Read(t.Context(), fwresource.ReadRequest{State: state}, &read)
			if read.Diagnostics.HasError() == test.wantGone || read.State.Raw.IsNull() != test.wantGone ||
				(read.Diagnostics.WarningsCount() > 0) != test.wantWarn {
				t.Errorf("read: state = %v, %v", read.State.Raw, read.Diagnostics)
			}

			deleted := fwresource.DeleteResponse{State: state}
			r.Delete(t.Context(), fwresource.DeleteRequest{State: state}, &deleted)
			if deleted.Diagnostics.HasError() == test.wantGone || (deleted.Diagnostics.WarningsCount() > 0) != test.wantWarn {
				t.Errorf("delete: %v", deleted.Diagnostics)
			}
		})
	}
}

// Litmus reports success when it updates an environment that does not exist.
func TestUpdateMissingEnvironment(t *testing.T) {
	r := &environmentResource{client: fakeLitmus(t, map[string]answer{
		"updateEnvironment": {body: `{"data":{"updateEnvironment":"ok"}}`},
		"listEnvironments":  environmentList(),
	})}
	state := environmentState(t, r)
	resp := fwresource.UpdateResponse{State: state}
	r.Update(t.Context(), fwresource.UpdateRequest{Plan: tfsdk.Plan(state), State: state}, &resp)
	if !strings.Contains(fmt.Sprint(resp.Diagnostics), "deleted outside Terraform") {
		t.Errorf("diagnostics = %v", resp.Diagnostics)
	}
}

func TestReadRepeatedTags(t *testing.T) {
	r := &environmentResource{client: fakeLitmus(t, map[string]answer{"listEnvironments": environmentList("id")})}
	state := environmentState(t, r)
	resp := fwresource.ReadResponse{State: state}
	r.Read(t.Context(), fwresource.ReadRequest{State: state}, &resp)
	var got environmentResourceModel
	resp.Diagnostics.Append(resp.State.Get(t.Context(), &got)...)
	want := types.SetValueMust(types.StringType, []attr.Value{types.StringValue("a"), types.StringValue("b")})
	if resp.Diagnostics.HasError() || !got.Tags.Equal(want) {
		t.Errorf("tags = %v, %v", got.Tags, resp.Diagnostics)
	}
}

// The answer to a creation can be lost, for example in a timeout of a proxy.
func TestCreateWithLostAnswer(t *testing.T) {
	lost := answer{status: http.StatusGatewayTimeout}
	refused := answer{body: `{"errors":[{"message":"permission_denied"}]}`}
	chosen := types.StringValue("mine")
	tests := map[string]struct {
		id        types.String
		create    answer
		find      func(id string) answer
		wantState bool
		wantError bool
	}{
		"created":                  {types.StringUnknown(), lost, func(id string) answer { return environmentList(id) }, true, false},
		"not there yet":            {types.StringUnknown(), lost, func(string) answer { return environmentList() }, true, true},
		"cannot tell":              {types.StringUnknown(), lost, func(string) answer { return lost }, true, true},
		"refused":                  {types.StringUnknown(), refused, func(string) answer { return refused }, false, true},
		"error, but created":       {types.StringUnknown(), refused, func(id string) answer { return environmentList(id) }, true, false},
		"chosen ID":                {chosen, lost, nil, false, true}, // it may be of someone else
		"chosen ID, already taken": {chosen, answer{body: `{"errors":[{"message":"E11000 duplicate key"}]}`}, nil, false, true},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			var id string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Query     string
					Variables struct {
						Request struct{ EnvironmentID string }
					}
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				answer := test.create
				if strings.Contains(body.Query, "createEnvironment") {
					id = body.Variables.Request.EnvironmentID
				} else if test.find != nil {
					answer = test.find(id)
				} else {
					t.Error("looked for an environment that may not be its own")
				}
				w.WriteHeader(cmp.Or(answer.status, http.StatusOK))
				_, _ = w.Write([]byte(answer.body))
			}))
			defer server.Close()
			client, err := litmus.New(t.Context(), server.URL, litmus.Credentials{Token: "token"})
			if err != nil {
				t.Fatal(err)
			}
			r := &environmentResource{client: client}
			state := environmentState(t, r)
			plan := tfsdk.Plan(state)
			if diags := plan.SetAttribute(t.Context(), path.Root("id"), test.id); diags.HasError() {
				t.Fatal(diags)
			}
			state.RemoveResource(t.Context())

			resp := fwresource.CreateResponse{State: state}
			r.Create(t.Context(), fwresource.CreateRequest{Plan: plan}, &resp)
			if resp.State.Raw.IsNull() == test.wantState || resp.Diagnostics.HasError() != test.wantError {
				t.Fatalf("state = %v, %v", resp.State.Raw, resp.Diagnostics)
			}
			if test.wantError && !strings.Contains(fmt.Sprint(resp.Diagnostics), id) {
				t.Errorf("the error does not say the ID: %v", resp.Diagnostics)
			}
			if test.wantState {
				var got types.String
				if diags := resp.State.GetAttribute(t.Context(), path.Root("id"), &got); diags.HasError() || got.ValueString() != id {
					t.Errorf("ID in the state = %v, want %s, %v", got, id, diags)
				}
			}
		})
	}
}

// environmentList is the answer of Litmus with these environments, whose tags are repeated.
func environmentList(ids ...string) answer {
	environments := make([]string, len(ids))
	for i, id := range ids {
		environments[i] = fmt.Sprintf(`{"environmentID":%q,"name":"name","type":"PROD","tags":["a","b","a"]}`, id)
	}
	return answer{body: fmt.Sprintf(`{"data":{"listEnvironments":{"totalNoOfEnvironments":%d,"environments":[%s]}}}`,
		len(ids), strings.Join(environments, ","))}
}

func environmentState(t *testing.T, r *environmentResource) tfsdk.State {
	t.Helper()
	var schema fwresource.SchemaResponse
	r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
	state := tfsdk.State{
		Schema: schema.Schema,
		Raw:    tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil),
	}
	diags := state.Set(t.Context(), environmentResourceModel{
		ID: types.StringValue("id"), ProjectID: types.StringValue("project"), Name: types.StringValue("name"),
		Type: types.StringValue("PROD"), Description: types.StringValue(""), Tags: types.SetValueMust(types.StringType, nil),
	})
	if diags.HasError() {
		t.Fatal(diags)
	}
	return state
}
