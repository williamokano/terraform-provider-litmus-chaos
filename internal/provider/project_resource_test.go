package provider

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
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

const projectAddress = "litmus-chaos_project.test"

func projectConfig(name string) string {
	return fmt.Sprintf("resource \"litmus-chaos_project\" \"test\" {\n  name = %q\n}\n", name)
}

func TestAccProjectResource(t *testing.T) {
	admin := testAccClient(t)
	t.Run("admin", func(t *testing.T) { testAccProjectResource(t, admin) })
	// Litmus answers differently to other users, for example about missing projects.
	t.Run("user", func(t *testing.T) { testAccProjectResource(t, testAccUserClient(t, admin)) })
}

func testAccProjectResource(t *testing.T, client *litmus.Client) {
	t.Helper()
	name := acctest.RandomWithPrefix("tf-acc")
	var id string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			if _, err := client.GetProjectRole(t.Context(), id); !errors.Is(err, litmus.ErrNotFound) {
				return fmt.Errorf("project %s is still in Litmus: %w", id, err)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: projectConfig(name),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectAddress, "name", name),
					resource.TestCheckResourceAttrSet(projectAddress, "last_updated"),
					resource.TestCheckResourceAttrWith(projectAddress, "id", func(value string) error {
						id = value
						_, err := client.GetProject(t.Context(), value)
						return err
					}),
				),
			},
			{
				ResourceName:            projectAddress,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"last_updated"},
			},
			{
				ResourceName:  projectAddress,
				ImportState:   true,
				ImportStateId: "no-such-project",
				ExpectError:   regexp.MustCompile("no-such-project"),
			},
			{
				// Renames in place.
				Config: projectConfig(name + "-renamed"),
				Check: resource.TestCheckResourceAttrWith(projectAddress, "id", func(value string) error {
					if value != id {
						return fmt.Errorf("the project was replaced: %s became %s", id, value)
					}
					project, err := client.GetProject(t.Context(), value)
					if err == nil && project.Name != name+"-renamed" {
						return fmt.Errorf("name in Litmus = %q", project.Name)
					}
					return err
				}),
			},
			{
				// Creates it again when someone else deleted it.
				PreConfig: func() {
					if err := client.DeleteProject(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				},
				Config: projectConfig(name + "-renamed"),
				Check: resource.TestCheckResourceAttrWith(projectAddress, "id", func(value string) error {
					if value == id {
						return fmt.Errorf("the project was not created again")
					}
					id = value
					return nil
				}),
			},
		},
	})
}

func TestAccProjectDetails(t *testing.T) {
	client := testAccUserClient(t, testAccClient(t))
	name := acctest.RandomWithPrefix("tf-acc")
	var id string
	config := func(name, attributes string) string {
		return fmt.Sprintf("resource \"litmus-chaos_project\" \"test\" {\n  name = %q\n  %s\n}\n", name, attributes)
	}
	const details = `
  description = "Described"
  tags        = ["b", "a"]`
	inLitmus := resource.TestCheckResourceAttrWith(projectAddress, "id", func(value string) error {
		if id != "" && value != id {
			return fmt.Errorf("the project was replaced: %s became %s", id, value)
		}
		id = value
		project, err := client.GetProject(t.Context(), id)
		if err == nil && (project.Description != "Described" || len(project.Tags) != 2) {
			return fmt.Errorf("project = %+v", project)
		}
		return err
	})

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      config(name, "tags = [null]"),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("(?i)null"),
			},
			{
				Config: config(name, details),
				Check:  inLitmus,
			},
			{
				ResourceName:            projectAddress,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"last_updated"},
			},
			{
				Config: config(name+"-renamed", details),
				Check:  inLitmus,
			},
			{
				Config:      config(name, `description = "Another"`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("cannot change the description"),
			},
			{
				Config:      config(name, `tags = ["a"]`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile("cannot change the tags"),
			},
			{
				// The value is only known while applying.
				Config: config(name, "description = terraform_data.test.output") + `
resource "terraform_data" "test" {
  input = "Another"
}
`,
				SkipFunc:    func() (bool, error) { return !hasTerraformData(t), nil },
				ExpectError: regexp.MustCompile("cannot change the description"),
			},
			{
				// Leaving them out accepts the ones in Litmus.
				Config: config(name+"-renamed", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(projectAddress, plancheck.ResourceActionNoop),
				}},
				Check: inLitmus,
			},
		},
	})
}

// hasTerraformData reports whether this Terraform has the terraform_data resource, since 1.4.
func hasTerraformData(t *testing.T) bool {
	t.Helper()
	path := cmp.Or(os.Getenv("TF_ACC_TERRAFORM_PATH"), "terraform")
	out, err := exec.CommandContext(t.Context(), path, "version").Output()
	return err != nil || !regexp.MustCompile(`v1\.[0-3]\.`).Match(out)
}

// The state of v0.3.0 has no description nor tags.
func TestAccProjectUpgrade(t *testing.T) {
	testAccUserClient(t, testAccClient(t))
	name := acctest.RandomWithPrefix("tf-acc")
	resource.Test(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				ExternalProviders: map[string]resource.ExternalProvider{
					"litmus-chaos": {Source: "williamokano/litmus-chaos", VersionConstraint: "0.3.0"},
				},
				Config: projectConfig(name),
			},
			{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Config:                   projectConfig(name),
				PlanOnly:                 true,
			},
			{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Config:                   projectConfig(name + "-renamed"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectAddress, "description", ""),
					resource.TestCheckResourceAttr(projectAddress, "tags.#", "0"),
				),
			},
		},
	})
}

// With -refresh=false, the state of v0.3.0 gets to the update without them.
func TestRenameProjectWithoutDetails(t *testing.T) {
	r := &projectResource{client: fakeLitmus(t, map[string]answer{
		"/auth/update_project_name": {body: `{"message":"Successful"}`},
		"/auth/get_project/id":      {body: `{"data":{"projectID":"id","name":"new","description":"d","tags":["a","a"]}}`},
	})}
	var schema fwresource.SchemaResponse
	r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
	empty := tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil)
	state := tfsdk.State{Schema: schema.Schema, Raw: empty}
	plan := tfsdk.Plan{Schema: schema.Schema, Raw: empty}
	diags := state.Set(t.Context(), projectResourceModel{
		ID: types.StringValue("id"), Name: types.StringValue("old"), Tags: types.SetNull(types.StringType),
	})
	diags.Append(plan.Set(t.Context(), projectResourceModel{
		ID: types.StringValue("id"), Name: types.StringValue("new"),
		Description: types.StringUnknown(), Tags: types.SetUnknown(types.StringType),
	})...)
	resp := fwresource.UpdateResponse{State: state}
	r.Update(t.Context(), fwresource.UpdateRequest{Plan: plan, State: state}, &resp)
	var got projectResourceModel
	diags.Append(resp.Diagnostics...)
	diags.Append(resp.State.Get(t.Context(), &got)...)
	if diags.HasError() || got.Name.ValueString() != "new" || got.Description.ValueString() != "d" || len(got.Tags.Elements()) != 1 {
		t.Errorf("state = %+v, %v", got, diags)
	}
}

func TestProjectFailures(t *testing.T) {
	refused := answer{http.StatusUnauthorized, `{"error":"unauthorized"}`}
	broken := answer{http.StatusInternalServerError, `{"error":"server_error"}`}
	missing := answer{http.StatusBadRequest, `{"error":"project does not exist"}`}
	tests := map[string]struct {
		request, role answer
		wantGone      bool
	}{
		"gone, as admin":        {broken, missing, true},
		"gone, as user":         {refused, missing, true},
		"not a member":          {refused, answer{body: `{"role":"N/A"}`}, false},
		"not an owner":          {refused, answer{body: `{"role":"Viewer"}`}, false},
		"token expired":         {refused, refused, false},
		"outage":                {broken, broken, false},
		"broken proxy":          {broken, answer{body: `{}`}, false},
		"proxy without backend": {answer{status: http.StatusNotFound}, answer{status: http.StatusNotFound}, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &projectResource{client: fakeLitmus(t, map[string]answer{
				"/auth/get_project/id":      test.request,
				"/auth/delete_project/id":   test.request,
				"/auth/get_project_role/id": test.role,
			})}
			var schema fwresource.SchemaResponse
			r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
			state := tfsdk.State{
				Schema: schema.Schema,
				Raw:    tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil),
			}
			if diags := state.Set(t.Context(), projectResourceModel{
				ID: types.StringValue("id"), Name: types.StringValue("name"), Tags: types.SetNull(types.StringType),
			}); diags.HasError() {
				t.Fatal(diags)
			}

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
