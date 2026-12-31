package provider

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func TestAccProjectMemberResource(t *testing.T) {
	admin := testAccClient(t)
	guest := testAccUserClient(t, admin)
	guestUser, err := admin.FindUserByUsername(t.Context(), os.Getenv("LITMUS_CHAOS_USERNAME"))
	if err != nil {
		t.Fatal(err)
	}
	testAccUserClient(t, admin)
	otherUser, err := admin.FindUserByUsername(t.Context(), os.Getenv("LITMUS_CHAOS_USERNAME"))
	if err != nil {
		t.Fatal(err)
	}
	owner := testAccUserClient(t, admin) // Terraform runs as the last user created
	project := acctest.RandomWithPrefix("tf-acc")
	const address = "litmus-chaos_project_member.test"
	var projectID string

	config := func(role string) string {
		return projectConfig(project) + fmt.Sprintf(`
resource "litmus-chaos_project_member" "test" {
  project_id = litmus-chaos_project.test.id
  user_id    = %q
  role       = %q
}
`, guestUser.ID, role)
	}
	action := func(want plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, want)}}
	}
	// inLitmus checks the role and invitation in Litmus, "" if the user is not there.
	inLitmus := func(role litmus.MemberRole, invitation litmus.InvitationState) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			projectID = s.RootModule().Resources[projectAddress].Primary.ID
			members, err := owner.ListMembers(t.Context(), projectID)
			if err != nil {
				return err
			}
			var got litmus.Member
			for _, member := range members {
				if member.UserID == guestUser.ID {
					got = member
				}
			}
			if got.Role != role || got.Invitation != invitation {
				return fmt.Errorf("member = %+v, want %s %s", got, role, invitation)
			}
			return nil
		}
	}
	again := fmt.Sprintf(`
resource "litmus-chaos_project_member" "again" {
  project_id = litmus-chaos_project.test.id
  user_id    = %q
  role       = "Owner"
}
`, guestUser.ID)
	do := func(action func() error) func() {
		return func() {
			if err := action(); err != nil {
				t.Fatal(err)
			}
		}
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      config("Editor"),
				ExpectError: regexp.MustCompile("Executor"),
			},
			{
				Config: config("Viewer"),
				Check: resource.ComposeAggregateTestCheckFunc(
					inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
					resource.TestCheckResourceAttr(address, "invitation", "Pending"),
				),
			},
			{
				// Does not take over the pending invitation.
				Config:      config("Viewer") + again,
				ExpectError: regexp.MustCompile("terraform import"),
			},
			{
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionNoop),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
			},
			{
				Config:           config("Executor"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inLitmus(litmus.MemberRoleExecutor, litmus.InvitationPending),
			},
			{
				// Accepting changes nothing for Terraform.
				PreConfig:        do(func() error { return guest.AcceptInvitation(t.Context(), projectID) }),
				Config:           config("Executor"),
				ConfigPlanChecks: action(plancheck.ResourceActionNoop),
				Check:            resource.TestCheckResourceAttr(address, "invitation", "Accepted"),
			},
			{
				ResourceName:                         address,
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "user_id",
				ImportStateIdFunc:                    func(*terraform.State) (string, error) { return projectID + "/" + guestUser.ID, nil },
			},
			{
				ResourceName:  address,
				ImportState:   true,
				ImportStateId: "only-one-id",
				ExpectError:   regexp.MustCompile("project_id/user_id"),
			},
			{
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationAccepted),
			},
			{
				PreConfig: do(func() error {
					return owner.UpdateMemberRole(t.Context(), projectID, guestUser.ID, litmus.MemberRoleOwner)
				}),
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationAccepted),
			},
			{
				Config:      config("Viewer") + again,
				ExpectError: regexp.MustCompile("terraform import"),
			},
			{
				PreConfig:        do(func() error { return guest.LeaveProject(t.Context(), projectID) }),
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
			},
			{
				PreConfig:        do(func() error { return guest.DeclineInvitation(t.Context(), projectID) }),
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
			},
			{
				PreConfig:        do(func() error { return owner.RemoveMember(t.Context(), projectID, guestUser.ID) }),
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
			},
			{
				PreConfig:        do(func() error { return owner.DeleteProject(t.Context(), projectID) }),
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionCreate),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
			},
			{
				// Another user replaces the first one.
				Config:           strings.ReplaceAll(config("Viewer"), guestUser.ID, otherUser.ID),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus("", ""),
			},
			{
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
			},
			{
				// So does the same user in another project.
				Config: strings.Replace(config("Viewer"), "litmus-chaos_project.test.id", "litmus-chaos_project.other.id", 1) +
					fmt.Sprintf("resource \"litmus-chaos_project\" \"other\" {\n  name = \"%s-other\"\n}\n", project),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus("", ""),
			},
			{
				Config:           config("Viewer"),
				ConfigPlanChecks: action(plancheck.ResourceActionReplace),
				Check:            inLitmus(litmus.MemberRoleViewer, litmus.InvitationPending),
			},
			{
				// Removes the member and keeps the project.
				PreConfig: do(func() error { return guest.AcceptInvitation(t.Context(), projectID) }),
				Config:    projectConfig(project),
				Check:     inLitmus("", ""),
			},
		},
	})
}

func TestProjectMemberFailures(t *testing.T) {
	const member = `{"data":[{"userID":"someone","role":"Owner","invitation":"Accepted"},{"userID":"user","role":"Viewer","invitation":%q}]}`
	list := func(invitation litmus.InvitationState) answer { return answer{body: fmt.Sprintf(member, invitation)} }
	unauthorized := answer{http.StatusUnauthorized, `{"error":"unauthorized"}`}
	noRole := answer{body: `{"role":"N/A"}`}
	projectGone := answer{http.StatusBadRequest, `{"error":"project does not exist"}`}
	broken := answer{http.StatusInternalServerError, `{"error":"server_error"}`}
	const gone, kept, fails = "gone", "kept", "fails"
	tests := map[string]struct {
		list, role answer
		want       string
	}{
		"pending":       {list(litmus.InvitationPending), noRole, kept},
		"accepted":      {list(litmus.InvitationAccepted), noRole, kept},
		"declined":      {list(litmus.InvitationDeclined), noRole, gone},
		"left":          {list(litmus.InvitationExited), noRole, gone},
		"unknown state": {list("Expired"), noRole, fails},
		"not listed":    {answer{body: `{"data":[]}`}, noRole, gone},
		"project gone":  {unauthorized, projectGone, gone},
		"not an owner":  {unauthorized, noRole, fails},
		"outage":        {broken, broken, fails},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			answers := map[string]answer{
				"/auth/get_project_members/project/all": test.list,
				"/auth/get_project_role/project":        test.role,
				"/auth/update_member_role":              {body: `{"message":"Successfully updated Role"}`},
				"/auth/remove_invitation":               {http.StatusBadRequest, `{"error":"User is not a part of your project"}`},
			}
			r := &projectMemberResource{client: fakeLitmus(t, answers)}
			state := projectMemberState(t, r)

			read := fwresource.ReadResponse{State: state}
			r.Read(t.Context(), fwresource.ReadRequest{State: state}, &read)
			if name == "not an owner" && !strings.Contains(fmt.Sprint(read.Diagnostics), "Only owners") {
				t.Errorf("read: %v", read.Diagnostics)
			}
			if read.Diagnostics.HasError() != (test.want == fails) || read.State.Raw.IsNull() != (test.want == gone) {
				t.Errorf("read: state = %v, %v", read.State.Raw, read.Diagnostics)
			}

			// Litmus reports success when it changes the role of someone who is not there.
			updated := fwresource.UpdateResponse{State: state}
			r.Update(t.Context(), fwresource.UpdateRequest{Plan: tfsdk.Plan(state), State: state}, &updated)
			if updated.Diagnostics.HasError() != (test.want != kept) {
				t.Errorf("update: %v", updated.Diagnostics)
			}
			if test.want == gone && !strings.Contains(fmt.Sprint(updated.Diagnostics), "Apply again") {
				t.Errorf("update: %v", updated.Diagnostics)
			}

			deleted := fwresource.DeleteResponse{State: state}
			r.Delete(t.Context(), fwresource.DeleteRequest{State: state}, &deleted)
			if deleted.Diagnostics.HasError() != (test.want != gone) {
				t.Errorf("delete: %v", deleted.Diagnostics)
			}
		})
	}
}

func TestInviteMember(t *testing.T) {
	list := func(role litmus.MemberRole, invitation litmus.InvitationState) answer {
		return answer{body: fmt.Sprintf(`{"data":[{"userID":"user","role":%q,"invitation":%q}]}`, role, invitation)}
	}
	nobody := answer{body: `{"data":[]}`}
	invited := list(litmus.MemberRoleViewer, litmus.InvitationPending)
	lost := answer{status: http.StatusGatewayTimeout}
	const none, saved, tainted = "none", "saved", "tainted"
	tests := map[string]struct {
		before, invite, after answer
		want                  string
	}{
		"invited":                 {nobody, answer{body: `{"message":"ok"}`}, invited, saved},
		"left before":             {list(litmus.MemberRoleOwner, litmus.InvitationExited), answer{body: `{"message":"ok"}`}, invited, saved},
		"already pending":         {invited, answer{body: `{"message":"ok"}`}, invited, none},
		"cannot check":            {lost, answer{body: `{"message":"ok"}`}, invited, none},
		"refused":                 {nobody, answer{http.StatusBadRequest, `{"error":"user does not exist"}`}, nobody, none},
		"lost, but invited":       {nobody, lost, invited, saved},
		"lost, with another role": {nobody, lost, list(litmus.MemberRoleOwner, litmus.InvitationPending), tainted},
		"lost, not there yet":     {nobody, lost, nobody, tainted},
		"lost, cannot tell":       {nobody, lost, lost, tainted},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			invitations := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var answer answer
				switch {
				case req.URL.Path == "/auth/send_invitation":
					invitations++
					answer = test.invite
				case req.URL.Path == "/auth/get_project_role/project":
					answer.body = `{"role":"Owner"}`
				case invitations == 0:
					answer = test.before
				default:
					answer = test.after
				}
				w.WriteHeader(cmp.Or(answer.status, http.StatusOK))
				_, _ = w.Write([]byte(answer.body))
			}))
			defer server.Close()
			client, err := litmus.New(t.Context(), server.URL, litmus.Credentials{Token: "token"})
			if err != nil {
				t.Fatal(err)
			}
			r := &projectMemberResource{client: client}
			state := projectMemberState(t, r)
			plan := tfsdk.Plan(state)
			state.RemoveResource(t.Context())
			resp := fwresource.CreateResponse{State: state}
			r.Create(t.Context(), fwresource.CreateRequest{Plan: plan}, &resp)

			if resp.State.Raw.IsNull() != (test.want == none) || resp.Diagnostics.HasError() != (test.want != saved) {
				t.Errorf("state = %v, %v", resp.State.Raw, resp.Diagnostics)
			}
			if name == "already pending" && invitations != 0 {
				t.Error("took over the invitation")
			}
		})
	}
}

// Terraform creates resources in parallel, each with its own projectMemberResource.
func TestInviteSameUserTwice(t *testing.T) {
	var invitations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body := `{"data":[]}`
		if invitations.Load() > 0 {
			body = `{"data":[{"userID":"user","role":"Viewer","invitation":"Pending"}]}`
		}
		time.Sleep(20 * time.Millisecond) // so that both would check before either invites
		if req.URL.Path == "/auth/send_invitation" {
			invitations.Add(1)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	client, err := litmus.New(t.Context(), server.URL, litmus.Credentials{Token: "token"})
	if err != nil {
		t.Fatal(err)
	}
	var failed atomic.Int32
	var group sync.WaitGroup
	for range 2 {
		r := &projectMemberResource{client: client}
		state := projectMemberState(t, r)
		plan := tfsdk.Plan(state)
		state.RemoveResource(t.Context())
		group.Go(func() {
			resp := fwresource.CreateResponse{State: state}
			r.Create(t.Context(), fwresource.CreateRequest{Plan: plan}, &resp)
			if resp.Diagnostics.HasError() {
				failed.Add(1)
			}
		})
	}
	group.Wait()
	if invitations.Load() != 1 || failed.Load() != 1 {
		t.Errorf("%d invitations and %d errors, want one of each", invitations.Load(), failed.Load())
	}
}

func projectMemberState(t *testing.T, r *projectMemberResource) tfsdk.State {
	t.Helper()
	var schema fwresource.SchemaResponse
	r.Schema(t.Context(), fwresource.SchemaRequest{}, &schema)
	state := tfsdk.State{
		Schema: schema.Schema,
		Raw:    tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil),
	}
	diags := state.Set(t.Context(), projectMemberResourceModel{
		ProjectID: types.StringValue("project"), UserID: types.StringValue("user"),
		Role: types.StringValue("Viewer"), Invitation: types.StringValue("Pending"),
	})
	if diags.HasError() {
		t.Fatal(diags)
	}
	return state
}
