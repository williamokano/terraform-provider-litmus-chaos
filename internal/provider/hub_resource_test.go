package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

func TestAccHubResource(t *testing.T) {
	client := testAccUserClient(t, testAccClient(t))
	const address = "litmus-chaos_hub.test"
	project := acctest.RandomWithPrefix("tf-acc")
	config := func(name, branch, attributes string) string {
		return fmt.Sprintf(`
resource "litmus-chaos_project" "test" {
  name = %q
}
resource "litmus-chaos_hub" "test" {
  project_id = litmus-chaos_project.test.id
  name       = %q
  url        = "https://github.com/octocat/Hello-World"
  branch     = %q
  %s
}
`, project, name, branch, attributes)
	}
	action := func(want plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, want)}}
	}
	var projectID, id string
	inLitmus := func(name string, tags int) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			attributes := s.RootModule().Resources[address].Primary.Attributes
			projectID, id = attributes["project_id"], attributes["id"]
			hub, err := client.GetHub(t.Context(), projectID, id)
			if err == nil && (hub.Name != name || len(hub.Tags) != tags || !hub.IsAvailable) {
				return fmt.Errorf("hub = %+v", hub)
			}
			return err
		}
	}
	importID := func(*terraform.State) (string, error) { return projectID + "/" + id, nil }

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      config("a/b", "master", ""),
				ExpectError: regexp.MustCompile("slashes"),
			},
			{
				Config:      config("..", "master", ""),
				ExpectError: regexp.MustCompile("(?i)none of"),
			},
			{
				Config:      config("test", "master", `auth_type = "SSH"`+"\n"+`ssh_private_key_wo = "broken"`),
				ExpectError: regexp.MustCompile("Invalid SSH key"),
			},
			{
				Config:      config("test", "master", `auth_type = "BASIC"`+"\n"+`username = "me"`+"\n"+`token_wo = "x"`),
				ExpectError: regexp.MustCompile("(?s)Missing password_wo.*Unexpected token_wo|Unexpected token_wo.*Missing password_wo"),
			},
			{
				Config:      config("test", "no-such-branch", ""),
				ExpectError: regexp.MustCompile("(?s)does not work.*no-such-branch"),
			},
			{
				Config:           config("test", "master", ""),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus("test", 0),
			},
			{
				ResourceName: address, ImportState: true, ImportStateVerify: true, ImportStateIdFunc: importID,
			},
			{
				ResourceName: address, ImportState: true, ImportStateId: "only-one-id", ExpectError: regexp.MustCompile("project_id/hub_id"),
			},
			{
				ResourceName: address, ImportState: true, ExpectError: regexp.MustCompile("default one"),
				ImportStateIdFunc: func(*terraform.State) (string, error) {
					hubs, err := client.ListHubs(t.Context(), projectID, litmus.ListHubsRequest{})
					if err != nil {
						return "", err
					}
					return projectID + "/" + hubs[0].ID, nil
				},
			},
			{
				Config:           config("renamed", "master", `description = "d"`+"\n"+`tags = ["b", "a"]`),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inLitmus("renamed", 2),
			},
			{
				Config:      config("Litmus ChaosHub", "master", ""),
				ExpectError: regexp.MustCompile("another hub"),
			},
			{
				// Litmus drops its copy of the repository before it finds out.
				Config:      config("renamed", "no-such-branch", ""),
				ExpectError: regexp.MustCompile("(?s)Could not update.*no-such-branch"),
			},
			{
				Config:           config("renamed", "master", `description = "d"`+"\n"+`tags = ["b", "a"]`),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inLitmus("renamed", 2),
			},
			{
				PreConfig: func() {
					if err := client.DeleteHub(t.Context(), projectID, id); err != nil {
						t.Fatal(err)
					}
				},
				Config:           config("test", "master", ""),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            inLitmus("test", 0),
			},
		},
	})
}

const (
	hubGood   = `{"data":{"listChaosHub":[{"id":"id","name":"name","repoURL":"url","repoBranch":"main","authType":"TOKEN","isAvailable":true,"totalFaults":"0","totalExperiments":"0"}]}}`
	hubBroken = `{"data":{"listChaosHub":[{"id":"id","name":"name","repoURL":"url","repoBranch":"main","authType":"TOKEN","isAvailable":false,"totalFaults":"0","totalExperiments":"0"}]}}`
	noHubs    = `{"data":{"listChaosHub":[]}}`
)

func TestHubFailures(t *testing.T) {
	denied := answer{body: `{"errors":[{"message":"permission_denied"}]}`}
	broken := answer{status: http.StatusBadGateway}
	tests := map[string]struct {
		list, remove, role answer
		wantGone           bool
	}{
		"gone":         {list: answer{body: noHubs}, remove: denied, wantGone: true},
		"project gone": {list: denied, remove: denied, role: answer{http.StatusBadRequest, `{"error":"project does not exist"}`}, wantGone: true},
		"not a member": {list: denied, remove: denied, role: answer{body: `{"role":"N/A"}`}},
		"outage":       {list: broken, remove: broken, role: broken},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			r := &hubResource{client: fakeLitmus(t, map[string]answer{
				"listChaosHub": test.list, "deleteChaosHub": test.remove, "/auth/get_project_role/project": test.role,
			})}
			state := hubState(t, r)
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

// Without its copy of the repository, a hub has to be planned again.
func TestReadBrokenHub(t *testing.T) {
	r := &hubResource{client: fakeLitmus(t, map[string]answer{"listChaosHub": {body: hubBroken}})}
	state := hubState(t, r)
	resp := fwresource.ReadResponse{State: state}
	r.Read(t.Context(), fwresource.ReadRequest{State: state}, &resp)
	var got hubResourceModel
	resp.Diagnostics.Append(resp.State.Get(t.Context(), &got)...)
	if resp.Diagnostics.HasError() || got.Available.ValueBool() {
		t.Errorf("available = %v, %v", got.Available, resp.Diagnostics)
	}
}

// Failing to check a new hub does not mean that it is broken, and must not replace it.
func TestCreateUncheckedHub(t *testing.T) {
	r := &hubResource{client: fakeLitmus(t, map[string]answer{
		"addChaosHub":                    {body: `{"data":{"addChaosHub":{"id":"id"}}}`},
		"listChaosHub":                   {status: http.StatusBadGateway},
		"/auth/get_project_role/project": {body: `{"role":"Owner"}`},
	})}
	state := hubState(t, r)
	resp := fwresource.CreateResponse{State: state}
	r.Create(t.Context(), fwresource.CreateRequest{Plan: tfsdk.Plan(state), Config: tfsdk.Config(state)}, &resp)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 {
		t.Errorf("diagnostics = %v", resp.Diagnostics)
	}
}

// The credentials come from the configuration, and none of them can end up in the state.
func TestHubCredentials(t *testing.T) {
	text := types.StringValue
	tests := map[string]struct {
		set  func(m *hubResourceModel)
		want map[string]any
	}{
		"BASIC": {
			func(m *hubResourceModel) { m.Username, m.Password = text("me"), text("secret") },
			map[string]any{"userName": "me", "password": "secret"},
		},
		"TOKEN": {func(m *hubResourceModel) { m.Token = text("secret") }, map[string]any{"token": "secret"}},
		"SSH":   {func(m *hubResourceModel) { m.SSHPrivateKey = text("secret") }, map[string]any{"sshPrivateKey": "secret"}},
		"NONE":  {func(*hubResourceModel) {}, map[string]any{}},
	}
	for authType, test := range tests {
		t.Run(authType, func(t *testing.T) {
			var requests []map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body struct {
					Query     string
					Variables struct{ Request map[string]any }
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				switch {
				case strings.Contains(body.Query, "listChaosHub"):
					_, _ = w.Write([]byte(hubGood))
				default:
					requests = append(requests, body.Variables.Request)
					_, _ = w.Write([]byte(`{"data":{"addChaosHub":{"id":"id"},"updateChaosHub":{"id":"id"}}}`))
				}
			}))
			defer server.Close()
			client, err := litmus.New(t.Context(), server.URL, litmus.Credentials{Token: "token"})
			if err != nil {
				t.Fatal(err)
			}
			r := &hubResource{client: client}

			model := hubModel()
			model.AuthType = text(authType)
			planned := model
			test.set(&model)
			planned.Username = model.Username
			config := stateOf(t, r, model)
			plan := stateOf(t, r, planned)

			created := fwresource.CreateResponse{State: plan}
			r.Create(t.Context(), fwresource.CreateRequest{Plan: tfsdk.Plan(plan), Config: tfsdk.Config(config)}, &created)
			updated := fwresource.UpdateResponse{State: plan}
			r.Update(t.Context(), fwresource.UpdateRequest{Plan: tfsdk.Plan(plan), Config: tfsdk.Config(config), State: plan}, &updated)
			if created.Diagnostics.HasError() || updated.Diagnostics.HasError() {
				t.Fatal(created.Diagnostics, updated.Diagnostics)
			}
			if state := created.State.Raw.String() + updated.State.Raw.String(); strings.Contains(state, "secret") {
				t.Errorf("the state has the secret: %s", state)
			}

			test.want["authType"], test.want["isPrivate"] = authType, authType != "NONE"
			if len(requests) != 2 {
				t.Fatalf("requests = %v", requests)
			}
			for _, request := range requests {
				got := map[string]any{}
				for _, key := range []string{"authType", "isPrivate", "userName", "password", "token", "sshPrivateKey"} {
					if value, ok := request[key]; ok {
						got[key] = value
					}
				}
				if !reflect.DeepEqual(got, test.want) {
					t.Errorf("request = %v, want %v", got, test.want)
				}
			}
		})
	}
}

func hubModel() hubResourceModel {
	text := types.StringValue
	return hubResourceModel{
		ID: text("id"), ProjectID: text("project"), Name: text("name"), URL: text("url"), Branch: text("main"), Description: text(""),
		Tags: types.SetValueMust(types.StringType, nil), AuthType: text("NONE"), Available: types.BoolValue(true),
	}
}

func hubState(t *testing.T, r *hubResource) tfsdk.State {
	t.Helper()
	return stateOf(t, r, hubModel())
}
