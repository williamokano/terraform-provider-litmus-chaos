package provider

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

func TestAccUserResource(t *testing.T) {
	admin := testAccClient(t)
	const address = "litmus-chaos_user.test"
	username := "Tf.acc" + acctest.RandString(8)
	first, second := "Aa1@"+acctest.RandString(12), "Aa1@"+acctest.RandString(12)
	config := func(username, password, attributes string) string {
		return fmt.Sprintf(`
resource "litmus-chaos_user" "test" {
  username    = %q
  password_wo = %q
  %s
}
`, username, password, attributes)
	}
	const minimal = `role = "user"`
	action := func(want plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, want)}}
	}
	login := func(password string, want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			_, err := litmus.New(t.Context(), os.Getenv("LITMUS_CHAOS_HOST"), litmus.Credentials{Username: username, Password: password})
			if (err == nil) != want {
				return fmt.Errorf("login: %w, want it to work: %v", err, want)
			}
			return nil
		}
	}
	isInactive := func(*terraform.State) error {
		user, err := admin.FindUserByUsername(t.Context(), username)
		if err == nil && isActive(user) {
			err = errors.New("the user is still active")
		}
		return err
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             isInactive,
		Steps: []resource.TestStep{
			{
				Config:      config("no spaces", first, minimal),
				ExpectError: regexp.MustCompile("letters, digits"),
			},
			{
				Config: config(username, first, minimal+"\n"+`name = "Some One"`+"\n"+`email = "one@example.com"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					login(first, true),
					resource.TestCheckNoResourceAttr(address, "password_wo"),
					resource.TestCheckResourceAttr(address, "name", "Some One"),
					resource.TestCheckResourceAttr(address, "email", "one@example.com"),
					resource.TestCheckResourceAttr(address, "active", "true"),
				),
			},
			{
				// Without a new version, nobody knows that the password changed.
				Config:           config(username, second, minimal),
				ConfigPlanChecks: action(plancheck.ResourceActionNoop),
				Check:            login(first, true),
			},
			{
				Config:           config(username, second, minimal+"\npassword_wo_version = 2"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            resource.ComposeAggregateTestCheckFunc(login(first, false), login(second, true)),
			},
			{
				ResourceName:            address,
				ImportState:             true,
				ImportStateId:           username,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"password_wo_version"},
			},
			{
				ResourceName:  address,
				ImportState:   true,
				ImportStateId: username + "x",
				ExpectError:   regexp.MustCompile("There is no user"),
			},
			{
				Config:      config(username, second, `role = "admin"`),
				ExpectError: regexp.MustCompile("cannot change the role"),
			},
			{
				Config:      config(username+"x", second, minimal),
				ExpectError: regexp.MustCompile("cannot change the username"),
			},
			{
				Config:      config(username, second, minimal+"\n"+`name = "Someone Else"`),
				ExpectError: regexp.MustCompile("cannot change the name"),
			},
			{
				PreConfig: func() {
					if err := admin.DeactivateUser(t.Context(), username); err != nil {
						t.Fatal(err)
					}
				},
				Config:           config(username, first, minimal+"\npassword_wo_version = 2"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            resource.ComposeAggregateTestCheckFunc(login(second, false), login(first, true)),
			},
			{
				Config:  config(username, first, minimal+"\npassword_wo_version = 2"),
				Destroy: true,
			},
			{
				Config:      config(username, first, minimal),
				ExpectError: regexp.MustCompile("(?s)Usernames stay taken.*import"),
			},
			{
				Config:             config(username, second, minimal),
				ResourceName:       address,
				ImportState:        true,
				ImportStateId:      username,
				ImportStatePersist: true,
			},
			{
				Config:           config(username, second, minimal),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            login(second, true),
			},
		},
	})
}

func TestUserFailures(t *testing.T) {
	user := func(role string, deactivatedAt int) answer {
		return answer{body: fmt.Sprintf(`{"userID":"id","username":"name","role":%q,"deactivatedAt":%d}`, role, deactivatedAt)}
	}
	missing := answer{http.StatusBadRequest, `{"error":"user does not exist"}`}
	refused := answer{http.StatusBadRequest, `{"error":"cannot remove admin"}`}
	tests := map[string]struct {
		role          string
		get, list     answer
		wantGone      bool // from the state, after reading
		wantReadErr   bool
		wantDeleteErr string
	}{
		"gone": {role: "user", get: missing, list: answer{body: `[]`}, wantGone: true},
		"database error": {
			role: "user", get: missing, list: answer{http.StatusInternalServerError, `{"error":"server_error"}`},
			wantReadErr: true, wantDeleteErr: "Could not deactivate",
		},
		"already deactivated": {role: "user", get: user("user", 1)},
		"admin":               {role: "admin", get: user("admin", 0), wantDeleteErr: "terraform state rm"},
		"outage":              {role: "user", get: answer{status: http.StatusBadGateway}, wantReadErr: true, wantDeleteErr: "Could not deactivate"},
		"token expired": {
			role: "user", get: answer{http.StatusUnauthorized, `{"error":"unauthorized"}`}, wantReadErr: true, wantDeleteErr: "Could not deactivate",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &userResource{client: fakeLitmus(t, map[string]answer{
				"/auth/get_user/id": test.get, "/auth/users": test.list, "/auth/update/state": refused,
			})}
			state := userState(t, r, test.role)

			read := fwresource.ReadResponse{State: state}
			r.Read(t.Context(), fwresource.ReadRequest{State: state}, &read)
			if read.Diagnostics.HasError() != test.wantReadErr || read.State.Raw.IsNull() != test.wantGone {
				t.Errorf("read: state = %v, %v", read.State.Raw, read.Diagnostics)
			}

			deleted := fwresource.DeleteResponse{State: state}
			r.Delete(t.Context(), fwresource.DeleteRequest{State: state}, &deleted)
			if deleted.Diagnostics.HasError() != (test.wantDeleteErr != "") || !strings.Contains(fmt.Sprint(deleted.Diagnostics), test.wantDeleteErr) {
				t.Errorf("delete: %v", deleted.Diagnostics)
			}
		})
	}
}

// If the new password is refused, the user must not become active with the old one.
func TestActivateUser(t *testing.T) {
	ok, refused := answer{body: `{}`}, answer{http.StatusUnauthorized, `{"error":"password_policy_violation"}`}
	tests := map[string]struct {
		answers map[string]answer
		want    string
	}{
		"password refused":   {map[string]answer{"/auth/reset/password": refused}, "Could not set the password"},
		"activation refused": {map[string]answer{"/auth/reset/password": ok, "/auth/update/state": refused}, "Could not activate"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &userResource{client: fakeLitmus(t, test.answers)}
			plan := userState(t, r, "user")
			var model userResourceModel
			if diags := plan.Get(t.Context(), &model); diags.HasError() {
				t.Fatal(diags)
			}
			model.Active = types.BoolValue(false)
			state := stateOf(t, r, model)
			model.Password = types.StringValue("Litmus@1234")
			config := stateOf(t, r, model)
			resp := fwresource.UpdateResponse{State: state}
			r.Update(t.Context(), fwresource.UpdateRequest{Plan: tfsdk.Plan(plan), State: state, Config: tfsdk.Config(config)}, &resp)
			if !strings.Contains(fmt.Sprint(resp.Diagnostics), test.want) || !resp.State.Raw.Equal(state.Raw) {
				t.Errorf("state = %v, %v", resp.State.Raw, resp.Diagnostics)
			}
		})
	}
}

func TestPasswordValidator(t *testing.T) {
	for password, want := range map[string]bool{
		"Litmus@1": true, "Litmus@123456789": true, "Litmus@1234567890": false, "Lit@1": false,
		"litmus@1": false, "LITMUS@1": false, "Litmus@@": false, "Litmus-11": false,
	} {
		var resp validator.StringResponse
		passwordValidator{}.ValidateString(t.Context(), validator.StringRequest{ConfigValue: types.StringValue(password)}, &resp)
		if resp.Diagnostics.HasError() == want {
			t.Errorf("%s: %v", password, resp.Diagnostics)
		}
		if strings.Contains(fmt.Sprint(resp.Diagnostics), password) {
			t.Errorf("the error shows the password: %v", resp.Diagnostics)
		}
	}
}

func userState(t *testing.T, r *userResource, role string) tfsdk.State {
	t.Helper()
	text := types.StringValue
	return stateOf(t, r, userResourceModel{
		ID: text("id"), Username: text("name"), Role: text(role), Name: text(""), Email: text(""), Active: types.BoolValue(true),
	})
}

// stateOf returns the state of a resource with these values.
func stateOf(t *testing.T, r fwresource.Resource, model any) tfsdk.State {
	t.Helper()
	var schema fwresource.SchemaResponse
	r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
	state := tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil)}
	if diags := state.Set(t.Context(), model); diags.HasError() {
		t.Fatal(diags)
	}
	return state
}
