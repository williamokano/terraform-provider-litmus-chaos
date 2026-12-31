package provider

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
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
				// Terraform only knows while applying that they did not change.
				Config: config(name+"-renamed", `
  description = "Described"
  tags        = ["a", terraform_data.test.output]`) + `
resource "terraform_data" "test" {
  input            = "b"
  triggers_replace = "new"
}
`,
				SkipFunc: func() (bool, error) { return !hasTerraformData(t), nil },
				Check:    inLitmus,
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

// With -refresh=false, the state of v0.3.0 gets to the plan and the update without them.
func TestRenameProjectFromOldState(t *testing.T) {
	stringSet := tftypes.Set{ElementType: tftypes.String}
	old := map[string]tftypes.Value{
		"id":           tftypes.NewValue(tftypes.String, "id"),
		"name":         tftypes.NewValue(tftypes.String, "old"),
		"description":  tftypes.NewValue(tftypes.String, nil),
		"tags":         tftypes.NewValue(stringSet, nil),
		"last_updated": tftypes.NewValue(tftypes.String, "yesterday"),
	}
	tests := map[string]struct {
		name        string
		description any
		wantError   bool
	}{
		"without description": {"new", nil, false},
		"the one in Litmus":   {"new", "d", false},
		"another one":         {"new", "another", true},
		"same name":           {"old", "d", false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			rename := answer{body: `{"message":"Successful"}`}
			if test.name == "old" {
				rename = answer{http.StatusBadRequest, `{"error":"project with name: old already exists"}`}
			}
			client := fakeLitmus(t, map[string]answer{
				"/auth/update_project_name": rename,
				"/auth/get_project/id":      {body: `{"data":{"projectID":"id","name":"old","description":"d","tags":["a","a"]}}`},
			})
			r := &projectResource{client: client}
			var schema fwresource.SchemaResponse
			r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
			objectType := schema.Schema.Type().TerraformType(t.Context())
			dynamic := func(values map[string]tftypes.Value) *tfprotov6.DynamicValue {
				value, err := tfprotov6.NewDynamicValue(objectType, tftypes.NewValue(objectType, values))
				if err != nil {
					t.Fatal(err)
				}
				return &value
			}
			proposed, config := maps.Clone(old), maps.Clone(old)
			for _, values := range []map[string]tftypes.Value{proposed, config} {
				values["name"] = tftypes.NewValue(tftypes.String, test.name)
				values["description"] = tftypes.NewValue(tftypes.String, test.description)
			}
			config["id"] = tftypes.NewValue(tftypes.String, nil)
			config["last_updated"] = tftypes.NewValue(tftypes.String, nil)

			// The plan that Terraform would get.
			planned, err := providerserver.NewProtocol6(New("test")())().PlanResourceChange(t.Context(), &tfprotov6.PlanResourceChangeRequest{
				TypeName: "litmus-chaos_project", PriorState: dynamic(old), ProposedNewState: dynamic(proposed), Config: dynamic(config),
			})
			if err != nil || len(planned.Diagnostics) > 0 {
				t.Fatal(err, planned.Diagnostics)
			}
			raw, err := planned.PlannedState.Unmarshal(objectType)
			if err != nil {
				t.Fatal(err)
			}

			state := tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(objectType, old)}
			resp := fwresource.UpdateResponse{State: state}
			r.Update(t.Context(), fwresource.UpdateRequest{Plan: tfsdk.Plan{Schema: schema.Schema, Raw: raw}, State: state}, &resp)
			if resp.Diagnostics.HasError() != test.wantError {
				t.Fatalf("diagnostics = %v", resp.Diagnostics)
			}
			var got projectResourceModel
			if diags := resp.State.Get(t.Context(), &got); diags.HasError() {
				t.Fatal(diags)
			}
			if !test.wantError && (got.Name.ValueString() != test.name || got.Description.ValueString() != "d" || len(got.Tags.Elements()) != 1) {
				t.Errorf("state = %+v", got)
			}
		})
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
