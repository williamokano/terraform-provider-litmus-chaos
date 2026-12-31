package provider

import (
	"context"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

func TestAccUserDataSource(t *testing.T) {
	client := testAccClient(t)
	user, err := client.CreateUser(t.Context(), litmus.CreateUserRequest{
		Username: "tfacc" + acctest.RandString(8), Password: "Aa1@" + acctest.RandString(12), Role: litmus.RoleUser,
		Name: "Jane", Email: "jane@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // Litmus cannot delete users
		if err := client.DeactivateUser(context.WithoutCancel(t.Context()), user.Username); err != nil {
			t.Error(err)
		}
	})

	const address = "data.litmus-chaos_user.test"
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `data "litmus-chaos_user" "test" { username = "` + user.Username + `" }`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(address, "id", user.ID),
					resource.TestCheckResourceAttr(address, "name", "Jane"),
					resource.TestCheckResourceAttr(address, "email", "jane@example.com"),
					resource.TestCheckResourceAttr(address, "role", "user"),
				),
			},
			{
				Config:      `data "litmus-chaos_user" "test" { username = "no-such-user" }`,
				ExpectError: regexp.MustCompile(`Could not read Litmus Chaos User with username\s+no-such-user`),
			},
		},
	})
}

func TestUserWithoutEmail(t *testing.T) {
	d := &userDataSource{client: fakeLitmus(t, map[string]answer{
		"/auth/get_user_with_project/jane": {body: `{"data":{"id":"id"}}`},
		"/auth/get_user/id":                {body: `{"userID":"id","username":"jane","role":"user"}`},
	})}
	var schema datasource.SchemaResponse
	d.Schema(t.Context(), datasource.SchemaRequest{}, &schema)
	state := tfsdk.State{
		Schema: schema.Schema,
		Raw:    tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil),
	}
	if diags := state.Set(t.Context(), userDataSourceModel{Username: types.StringValue("jane")}); diags.HasError() {
		t.Fatal(diags)
	}

	resp := datasource.ReadResponse{State: state}
	d.Read(t.Context(), datasource.ReadRequest{Config: tfsdk.Config(state)}, &resp)
	var got userDataSourceModel
	resp.Diagnostics.Append(resp.State.Get(t.Context(), &got)...)
	if resp.Diagnostics.HasError() || !got.Email.IsNull() || got.ID.ValueString() != "id" {
		t.Errorf("user = %+v, %v", got, resp.Diagnostics)
	}
}
