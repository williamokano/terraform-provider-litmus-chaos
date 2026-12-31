package provider

import (
	"cmp"
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

type projectMemberItem struct {
	ProjectID  types.String `tfsdk:"project_id"`
	UserID     types.String `tfsdk:"user_id"`
	Username   types.String `tfsdk:"username"`
	Name       types.String `tfsdk:"name"`
	Email      types.String `tfsdk:"email"`
	Role       types.String `tfsdk:"role"`
	Invitation types.String `tfsdk:"invitation"`
}

type projectMembersModel struct {
	ProjectID  types.String        `tfsdk:"project_id"`
	Role       types.String        `tfsdk:"role"`
	Invitation types.String        `tfsdk:"invitation"`
	Members    []projectMemberItem `tfsdk:"members"`
}

func projectMemberAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"project_id": computedString("ID of the project."),
		"user_id":    computedString("ID of the user."),
		"username":   computedString("Username."),
		"name":       computedString("Display name when the user joined or was invited. Null when they had none."),
		"email":      computedString("Email when the user joined or was invited. Null when they had none."),
		"role":       computedString("Role in the project: `Owner`, `Executor` or `Viewer`."),
		"invitation": computedString("`Accepted` for members and `Pending` for invited users."),
	}
}

func projectMemberKey(m litmus.Member) (name, id string) { return m.Username, m.UserID }

// NewProjectMemberDataSource returns the data source that looks up a member of a project.
func NewProjectMemberDataSource() datasource.DataSource {
	attributes := projectMemberAttributes()
	attributes["project_id"] = requiredProjectID()
	attributes["user_id"] = lookupString("ID of the user. Either this or `username` is needed.")
	attributes["username"] = lookupString("Username.")
	return &dataSource[projectMemberItem]{
		name:       "project_member",
		schema:     schema.Schema{Description: "Looks up a member or invited user of a project by user ID or username.", Attributes: attributes},
		validators: []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("user_id"), path.MatchRoot("username"))},
		read: func(ctx context.Context, client *litmus.Client, model *projectMemberItem, diags *diag.Diagnostics) {
			members, err := listMembers(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Project Member", model.ProjectID.ValueString(), err, diags)
				return
			}
			member, ok := selectOne("Project Member", members, projectMemberKey, func(m litmus.Member) bool {
				return isInProject(m) && matchesString(model.UserID, m.UserID) && matchesString(model.Username, m.Username)
			}, diags)
			if ok {
				*model = newProjectMemberItem(model.ProjectID, member)
			}
		},
	}
}

// NewProjectMembersDataSource returns the data source that lists the members of a project.
func NewProjectMembersDataSource() datasource.DataSource {
	return &dataSource[projectMembersModel]{
		name: "project_members",
		schema: schema.Schema{
			Description: "Lists the members and invited users of a project that match every filter.",
			Attributes: map[string]schema.Attribute{
				"project_id": requiredProjectID(),
				"role": filterString("Only the ones with this role: `Owner`, `Executor` or `Viewer`.",
					string(litmus.MemberRoleOwner), string(litmus.MemberRoleExecutor), string(litmus.MemberRoleViewer)),
				"invitation": filterString("Only members, with `Accepted`, or only invited users, with `Pending`. `Declined` and `Exited` list "+
					"the users who declined or left, which are not listed otherwise.",
					string(litmus.InvitationAccepted), string(litmus.InvitationPending), string(litmus.InvitationDeclined), string(litmus.InvitationExited)),
				"members": schema.ListNestedAttribute{
					Description: "The members, sorted by username.", Computed: true,
					NestedObject: schema.NestedAttributeObject{Attributes: projectMemberAttributes()},
				},
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *projectMembersModel, diags *diag.Diagnostics) {
			members, err := listMembers(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Project Members", model.ProjectID.ValueString(), err, diags)
				return
			}
			model.Members = selectItems(members, projectMemberKey, func(m litmus.Member) bool {
				if model.Invitation.IsNull() && !isInProject(m) {
					return false
				}
				return matchesString(model.Role, string(m.Role)) && matchesString(model.Invitation, string(m.Invitation))
			}, func(m litmus.Member) projectMemberItem { return newProjectMemberItem(model.ProjectID, m) })
		},
	}
}

// listMembers takes them from the project, which knows the username of the user who created
// it. In the members, Litmus has the display name of that user in place of the username.
func listMembers(ctx context.Context, client *litmus.Client, projectID string) ([]litmus.Member, error) {
	project, err := client.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range project.Members {
		member, creator := &project.Members[i], project.CreatedBy
		if member.UserID != creator.UserID || creator.Username == "" || member.Username == creator.Username {
			continue
		}
		member.Name = cmp.Or(member.Name, member.Username)
		member.Username = creator.Username
	}
	return project.Members, nil
}

func isInProject(m litmus.Member) bool {
	return m.Invitation == litmus.InvitationAccepted || m.Invitation == litmus.InvitationPending
}

func newProjectMemberItem(projectID types.String, m litmus.Member) projectMemberItem {
	return projectMemberItem{
		ProjectID: projectID, UserID: types.StringValue(m.UserID), Username: textOrNull(m.Username), Name: textOrNull(m.Name),
		Email: textOrNull(m.Email), Role: types.StringValue(string(m.Role)), Invitation: types.StringValue(string(m.Invitation)),
	}
}
