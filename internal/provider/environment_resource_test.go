package provider

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"testing"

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
				ExpectError: regexp.MustCompile("Another environment has the ID"),
			},
		},
	})
}

func TestEnvironmentFailures(t *testing.T) {
	denied := answer{body: `{"errors":[{"message":"permission_denied"}]}`}
	broken := answer{http.StatusInternalServerError, `{"error":"server_error"}`}
	tests := map[string]struct {
		request, role answer
		wantGone      bool
	}{
		"gone":          {answer{body: `{"errors":[{"message":"mongo: no documents in result"}]}`}, broken, true},
		"project gone":  {denied, answer{http.StatusBadRequest, `{"error":"project does not exist"}`}, true},
		"not a member":  {denied, answer{body: `{"role":"N/A"}`}, false},
		"outage":        {broken, broken, false},
		"token expired": {denied, answer{http.StatusUnauthorized, `{"error":"unauthorized"}`}, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &environmentResource{client: fakeLitmus(t, map[string]answer{
				"/api/query":                     test.request,
				"/auth/get_project_role/project": test.role,
			})}
			state := environmentState(t, r)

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

// Litmus reports success when it updates an environment that does not exist.
func TestUpdateMissingEnvironment(t *testing.T) {
	r := &environmentResource{client: fakeLitmus(t, map[string]answer{
		"/api/query": {body: `{"data":{"updateEnvironment":"ok"}}`},
	})}
	state := environmentState(t, r)
	resp := fwresource.UpdateResponse{State: state}
	r.Update(t.Context(), fwresource.UpdateRequest{Plan: tfsdk.Plan(state), State: state}, &resp)
	if !resp.Diagnostics.HasError() {
		t.Error("the update succeeded")
	}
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
