package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

func TestAccDataSources(t *testing.T) {
	admin := testAccClient(t)
	client := testAccUserClient(t, admin)
	name := acctest.RandomWithPrefix("tf-acc")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	project, err := client.CreateProject(t.Context(), litmus.CreateProjectRequest{Name: name, Description: "Described", Tags: []string{"a", "b"}})
	must(err)
	t.Cleanup(func() {
		if err := client.DeleteProject(context.WithoutCancel(t.Context()), project.ID); err != nil {
			t.Error(err)
		}
	})
	for i, kind := range []litmus.EnvironmentType{"PROD", "NON_PROD", "NON_PROD"} {
		_, err = client.CreateEnvironment(t.Context(), project.ID, litmus.CreateEnvironmentRequest{
			ID: fmt.Sprint(name, i), Name: []string{"one", "two", "two"}[i], Type: kind, Tags: []string{"a", "b"}[:i%2+1],
		})
		must(err)
	}
	for i, scope := range []litmus.InfrastructureScope{"cluster", "namespace"} {
		_, err = client.RegisterInfrastructure(t.Context(), project.ID, litmus.RegisterInfrastructureRequest{
			Name: "agent", EnvironmentID: fmt.Sprint(name, i), Scope: scope, PlatformName: []string{"AWS", "GCP"}[i], Tags: []string{"a"},
		})
		must(err)
	}
	settings := litmus.ProbeSettings{Timeout: "1s", Interval: "1s"}
	for _, spec := range []litmus.ProbeSpec{
		{Name: "pods", Tags: []string{"a"}, Kubernetes: &litmus.KubernetesProbe{ProbeSettings: settings, Version: "v1", Resource: "pods", Operation: "present"}},
		{Name: "up", Prometheus: &litmus.PrometheusProbe{ProbeSettings: settings, Endpoint: "x", Query: "up", Comparator: litmus.Comparator{Type: "float", Criteria: "==", Value: "1"}}},
	} {
		_, err = client.CreateProbe(t.Context(), project.ID, spec)
		must(err)
	}
	guest, err := admin.CreateUser(t.Context(), litmus.CreateUserRequest{
		Username: "tfacc" + acctest.RandString(8), Password: "Aa1@" + acctest.RandString(12), Role: litmus.RoleUser, Name: "Guest",
	})
	must(err)
	t.Cleanup(func() { // Litmus cannot delete users
		if err := admin.DeactivateUser(context.WithoutCancel(t.Context()), guest.Username); err != nil {
			t.Error(err)
		}
	})
	must(client.InviteMember(t.Context(), project.ID, guest.ID, litmus.MemberRoleViewer))
	members, err := client.ListMembers(t.Context(), project.ID)
	must(err)
	var ownerID string
	for _, member := range members {
		if member.Role == litmus.MemberRoleOwner {
			ownerID = member.UserID
		}
	}

	config := fmt.Sprintf(`
locals { project_id = data.litmus-chaos_project.name.id }
data "litmus-chaos_project" "name" { name = %[1]q }
data "litmus-chaos_project" "id" { id = local.project_id }
data "litmus-chaos_projects" "mine" {
  name_regex    = "^%[1]s$"
  tags          = ["b"]
  created_by_me = true
}
data "litmus-chaos_projects" "others" { created_by_me = false }

data "litmus-chaos_environment" "name" {
  project_id = local.project_id
  name       = "one"
}
data "litmus-chaos_environment" "id" {
  project_id = local.project_id
  id         = "%[1]s1"
}
data "litmus-chaos_environments" "all" { project_id = local.project_id }
data "litmus-chaos_environments" "filtered" {
  project_id = local.project_id
  name_regex = "(?i)^TWO"
  type       = "NON_PROD"
  tags       = ["a", "b"]
}

data "litmus-chaos_infrastructures" "all" {
  project_id = local.project_id
  active     = false
  tags       = ["a"]
}
data "litmus-chaos_infrastructures" "filtered" {
  project_id     = local.project_id
  environment_id = "%[1]s0"
  scope          = "cluster"
  platform_name  = "AWS"
}
data "litmus-chaos_infrastructures" "connected" {
  project_id = local.project_id
  active     = true
}
data "litmus-chaos_infrastructure" "id" {
  project_id = local.project_id
  id         = data.litmus-chaos_infrastructures.filtered.infrastructures[0].id
}

data "litmus-chaos_hub" "default" {
  project_id = local.project_id
  name       = "Litmus ChaosHub"
}
data "litmus-chaos_hubs" "added" {
  project_id = local.project_id
  default    = false
}

data "litmus-chaos_probe" "pods" {
  project_id = local.project_id
  name       = "pods"
}
data "litmus-chaos_probes" "all" { project_id = local.project_id }
data "litmus-chaos_probes" "prometheus" {
  project_id = local.project_id
  type       = "prometheus"
}

data "litmus-chaos_project_member" "owner" {
  project_id = local.project_id
  username   = %[2]q
}
data "litmus-chaos_project_member" "guest" {
  project_id = local.project_id
  user_id    = %[3]q
}
data "litmus-chaos_project_members" "all" { project_id = local.project_id }
data "litmus-chaos_project_members" "owners" {
  project_id = local.project_id
  role       = "Owner"
  invitation = "Accepted"
}
`, name, project.CreatedBy.Username, guest.ID)
	if project.CreatedBy.Username == "" {
		created, err := client.GetProject(t.Context(), project.ID)
		must(err)
		config = strings.Replace(config, `username   = ""`, fmt.Sprintf("username   = %q", created.CreatedBy.Username), 1)
	}

	want := func(address string, attributes ...string) resource.TestCheckFunc {
		var checks []resource.TestCheckFunc
		for i := 0; i < len(attributes); i += 2 {
			checks = append(checks, resource.TestCheckResourceAttr("data.litmus-chaos_"+address, attributes[i], attributes[i+1]))
		}
		return resource.ComposeAggregateTestCheckFunc(checks...)
	}
	fails := func(kind, attributes, message string) resource.TestStep {
		return resource.TestStep{
			Config: fmt.Sprintf("data %q \"test\" {\n%s\n}\n", "litmus-chaos_"+kind, attributes), ExpectError: regexp.MustCompile(message),
		}
	}
	inProject := fmt.Sprintf("project_id = %q\n", project.ID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					want("project.name", "id", project.ID, "description", "Described", "tags.#", "2"),
					want("project.id", "name", name, "description", "Described", "tags.#", "2"),
					want("projects.mine", "projects.#", "1", "projects.0.id", project.ID),
					want("projects.others", "projects.#", "0"),
					want("environment.name", "id", name+"0", "type", "PROD", "project_id", project.ID),
					want("environment.id", "name", "two", "type", "NON_PROD"),
					want("environments.all", "environments.#", "3", "environments.0.name", "one"),
					want("environments.filtered", "environments.#", "1", "environments.0.id", name+"1"),
					want("infrastructures.all", "infrastructures.#", "2"),
					want("infrastructures.filtered", "infrastructures.#", "1"),
					want("infrastructures.connected", "infrastructures.#", "0"),
					want("infrastructure.id", "name", "agent", "environment_id", name+"0", "scope", "cluster", "namespace", "litmus", "active", "false"),
					resource.TestCheckNoResourceAttr("data.litmus-chaos_infrastructure.id", "agent_version"),
					want("hub.default", "default", "true", "auth_type", "NONE"),
					want("hubs.added", "hubs.#", "0"),
					want("probe.pods", "type", "kubernetes", "tags.#", "1"),
					want("probes.all", "probes.#", "2", "probes.0.name", "pods", "probes.1.name", "up"),
					want("probes.prometheus", "probes.#", "1", "probes.0.name", "up"),
					want("project_member.owner", "user_id", ownerID, "role", "Owner", "invitation", "Accepted"),
					want("project_member.guest", "username", guest.Username, "name", "Guest", "invitation", "Pending"),
					want("project_members.all", "members.#", "2"),
					want("project_members.owners", "members.#", "1", "members.0.user_id", ownerID),
				),
			},
			fails("project", ``, "(?i)exactly one"),
			fails("project", `name = "no-such-project"`, "not found"),
			fails("project", `id = "00000000-0000-0000-0000-000000000000"`, "There is no project"),
			fails("projects", `name_regex = "("`, "Invalid regular expression"),
			fails("environment", inProject+`name = "two"`, `(?s)Several.*`+name+`1,\s+`+name+`2`),
			fails("environment", inProject+`id = "x"`, "not found"),
			fails("environments", `project_id = "00000000-0000-0000-0000-000000000000"`, "There is no project"),
			fails("infrastructure", inProject+`name = "agent"`, "Several"),
			fails("infrastructures", inProject+`scope = "x"`, "one of"),
			fails("project_member", inProject+`username = "nobody"`, "not found"),
			fails("project_members", `project_id = "00000000-0000-0000-0000-000000000000"`, "There is no project"),
			fails("hub", inProject+`name = "x"`, "not found"),
			fails("probe", inProject+`name = "x"`, "not found"),
			fails("users", ``, "(?i)unauthorized"),
		},
	})
}

func TestAccUsersDataSource(t *testing.T) {
	admin := testAccClient(t)
	prefix := "tfacc" + acctest.RandString(8)
	for _, name := range []string{"b", "a"} {
		_, err := admin.CreateUser(t.Context(), litmus.CreateUserRequest{Username: prefix + name, Password: "Aa1@" + acctest.RandString(12), Role: litmus.RoleUser})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := admin.DeactivateUser(t.Context(), prefix+"b"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.DeactivateUser(context.WithoutCancel(t.Context()), prefix+"a"); err != nil {
			t.Error(err)
		}
	})
	check := func(kind string, attributes ...string) resource.TestCheckFunc {
		var checks []resource.TestCheckFunc
		for i := 0; i < len(attributes); i += 2 {
			checks = append(checks, resource.TestCheckResourceAttr("data.litmus-chaos_users."+kind, attributes[i], attributes[i+1]))
		}
		return resource.ComposeAggregateTestCheckFunc(checks...)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: fmt.Sprintf(`
data "litmus-chaos_users" "all" { username_regex = "^%[1]s" }
data "litmus-chaos_users" "active" {
  username_regex = "^%[1]s"
  role           = "user"
  active         = true
}
data "litmus-chaos_users" "admins" {
  username_regex = "^%[1]s"
  role           = "admin"
}
data "litmus-chaos_user" "id" { id = data.litmus-chaos_users.all.users[1].id }
`, prefix),
			Check: resource.ComposeAggregateTestCheckFunc(
				check("all", "users.#", "2", "users.0.username", prefix+"a", "users.0.active", "true", "users.1.active", "false"),
				check("active", "users.#", "1", "users.0.username", prefix+"a"),
				check("admins", "users.#", "0"),
				resource.TestCheckResourceAttr("data.litmus-chaos_user.id", "username", prefix+"b"),
				resource.TestCheckResourceAttr("data.litmus-chaos_user.id", "active", "false"),
			),
		}},
	})
}

func TestAllPages(t *testing.T) {
	for _, total := range []int{0, 1, 50, 51, 120} {
		calls := 0
		got, err := allPages(func(page litmus.Pagination) ([]int, int, error) {
			calls++
			var items []int
			for i := page.Page * page.Limit; i < min(total, (page.Page+1)*page.Limit); i++ {
				items = append(items, i)
			}
			return items, total, nil
		})
		if err != nil || len(got) != total || calls > total/50+1 {
			t.Errorf("total %d: %d items in %d calls, %v", total, len(got), calls, err)
		}
	}

	// Something was deleted meanwhile, so the total is never reached.
	got, err := allPages(func(page litmus.Pagination) ([]int, int, error) { return make([]int, max(0, 2-page.Page)), 10, nil })
	if err != nil || len(got) != 3 {
		t.Errorf("got %d items, %v", len(got), err)
	}

	failure := errors.New("failure")
	if got, err := allPages(func(page litmus.Pagination) ([]int, int, error) {
		if page.Page == 1 {
			return nil, 0, failure
		}
		return []int{1}, 2, nil
	}); !errors.Is(err, failure) || got != nil {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestFilters(t *testing.T) {
	text := types.StringValue
	tags := func(values ...attr.Value) types.Set { return types.SetValueMust(types.StringType, values) }
	for name, test := range map[string]struct{ got, want bool }{
		"no regex":       {matchesRegex(types.StringNull(), "a"), true},
		"regex":          {matchesRegex(text("^a"), "ab"), true},
		"other regex":    {matchesRegex(text("^b"), "ab"), false},
		"no string":      {matchesString(types.StringNull(), "a"), true},
		"other string":   {matchesString(text("a"), "A"), false},
		"no bool":        {matchesBool(types.BoolNull(), false), true},
		"false":          {matchesBool(types.BoolValue(false), false), true},
		"false for true": {matchesBool(types.BoolValue(false), true), false},
		"no tags":        {matchesTags(types.SetNull(types.StringType), nil), true},
		"all tags":       {matchesTags(tags(text("a"), text("b")), []string{"b", "c", "a"}), true},
		"some tags":      {matchesTags(tags(text("a"), text("b")), []string{"a"}), false},
	} {
		if test.got != test.want {
			t.Errorf("%s = %v", name, test.got)
		}
	}
}

func TestSelectItems(t *testing.T) {
	items := []string{"b2", "a9", "b1", "c0"}
	key := func(s string) (name, id string) { return s[:1], s }
	keep := func(s string) string { return s }
	got := selectItems(items, key, func(s string) bool { return s != "c0" }, keep)
	if want := []string{"a9", "b1", "b2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := selectItems(items, key, func(string) bool { return false }, keep); got == nil {
		t.Error("no matches have to be an empty list, not null")
	}
	var diags diag.Diagnostics
	if _, ok := selectOne("Thing", items, key, func(s string) bool { return s[:1] == "b" }, &diags); ok || !strings.Contains(fmt.Sprint(diags), "b1, b2") {
		t.Errorf("diagnostics = %v", diags)
	}
}

// Litmus does not tell the username of the member who created the project.
func TestMemberWhoCreatedTheProject(t *testing.T) {
	client := fakeLitmus(t, map[string]answer{"/auth/get_project/project": {body: `{"data":{"projectID":"project",
		"createdBy":{"userID":"1","username":"jane"},"members":[
		{"userID":"1","username":"","role":"Owner","invitation":"Accepted"},
		{"userID":"2","username":"left","role":"Viewer","invitation":"Exited"},
		{"userID":"3","username":"","role":"Viewer","invitation":"Pending"}]}}`}})
	one := readDataSource(t, NewProjectMemberDataSource(), client, projectMemberItem{ProjectID: types.StringValue("project"), Username: types.StringValue("jane")})
	if one.UserID.ValueString() != "1" {
		t.Errorf("member = %+v", one)
	}
	all := readDataSource(t, NewProjectMembersDataSource(), client, projectMembersModel{ProjectID: types.StringValue("project")})
	if len(all.Members) != 2 || !all.Members[0].Username.IsNull() || all.Members[1].Username.ValueString() != "jane" {
		t.Errorf("members = %+v", all.Members)
	}
	left := readDataSource(t, NewProjectMembersDataSource(), client,
		projectMembersModel{ProjectID: types.StringValue("project"), Invitation: types.StringValue("Exited")})
	if len(left.Members) != 1 || left.Members[0].UserID.ValueString() != "2" {
		t.Errorf("members = %+v", left.Members)
	}
}

// A list that could not be read must not look empty.
func TestListFailures(t *testing.T) {
	broken := answer{status: http.StatusBadGateway}
	client := fakeLitmus(t, map[string]answer{
		"/auth/list_projects": broken, "/auth/users": broken, "/auth/get_project/project": broken, "/auth/get_project_role/project": broken,
		"listEnvironments": broken, "listInfras": broken, "listChaosHub": broken, "listProbes": broken,
	})
	for _, d := range []datasource.DataSource{
		NewProjectsDataSource(), NewEnvironmentsDataSource(), NewInfrastructuresDataSource(), NewProjectMembersDataSource(),
		NewHubsDataSource(), NewProbesDataSource(), NewUsersDataSource(),
	} {
		var schema datasource.SchemaResponse
		d.Schema(t.Context(), datasource.SchemaRequest{}, &schema)
		config := tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil)}
		values := map[string]tftypes.Value{}
		for name, attribute := range schema.Schema.Attributes {
			values[name] = tftypes.NewValue(attribute.GetType().TerraformType(t.Context()), nil)
			if attribute.IsRequired() {
				values[name] = tftypes.NewValue(tftypes.String, "project")
			}
		}
		config.Raw = tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), values)
		configureDataSource(t, d, client)
		resp := datasource.ReadResponse{State: config}
		d.Read(t.Context(), datasource.ReadRequest{Config: tfsdk.Config(config)}, &resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("%T reported no error", d)
		}
	}
}

func configureDataSource(t *testing.T, d datasource.DataSource, client *litmus.Client) {
	t.Helper()
	configurable, ok := d.(datasource.DataSourceWithConfigure)
	if !ok {
		t.Fatalf("%T cannot be configured", d)
	}
	var resp datasource.ConfigureResponse
	configurable.Configure(t.Context(), datasource.ConfigureRequest{ProviderData: client}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
}

// readDataSource returns what a data source reads with this configuration.
func readDataSource[M any](t *testing.T, d datasource.DataSource, client *litmus.Client, config M) M {
	t.Helper()
	configureDataSource(t, d, client)
	var schema datasource.SchemaResponse
	d.Schema(t.Context(), datasource.SchemaRequest{}, &schema)
	state := tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil)}
	if diags := state.Set(t.Context(), config); diags.HasError() {
		t.Fatal(diags)
	}
	resp := datasource.ReadResponse{State: state}
	d.Read(t.Context(), datasource.ReadRequest{Config: tfsdk.Config(state)}, &resp)
	var got M
	resp.Diagnostics.Append(resp.State.Get(t.Context(), &got)...)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return got
}
