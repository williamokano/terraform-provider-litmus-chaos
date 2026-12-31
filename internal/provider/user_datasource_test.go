package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

func TestAccUserDataSource(t *testing.T) {
	client := testAccClient(t)
	// Litmus cannot delete users, so this one stays.
	user, err := client.CreateUser(t.Context(), litmus.CreateUserRequest{
		Username: "tfacc" + acctest.RandString(8), Password: "Initial@123", Role: litmus.RoleUser,
		Name: "Jane", Email: "jane@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}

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
				ExpectError: regexp.MustCompile("no-such-user"),
			},
		},
	})
}
