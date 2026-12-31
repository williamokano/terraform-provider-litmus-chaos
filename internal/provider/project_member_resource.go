package provider

import (
	"context"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

var (
	_ resource.Resource                = &projectMemberResource{}
	_ resource.ResourceWithConfigure   = &projectMemberResource{}
	_ resource.ResourceWithImportState = &projectMemberResource{}
)

type projectMemberResource struct {
	client *litmus.Client
}

type projectMemberResourceModel struct {
	ProjectID  types.String `tfsdk:"project_id"`
	UserID     types.String `tfsdk:"user_id"`
	Role       types.String `tfsdk:"role"`
	Invitation types.String `tfsdk:"invitation"`
}

// NewProjectMemberResource returns the resource that manages the members of projects.
func NewProjectMemberResource() resource.Resource {
	return &projectMemberResource{}
}

func (r *projectMemberResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *projectMemberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_member"
}

func (r *projectMemberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a member of a project. It invites the user, who joins after accepting in Litmus; Terraform does " +
			"not wait for that. A user who declines, or leaves the project, is invited again by the next apply. " +
			"Destroying it removes the member or withdraws the invitation. " +
			"Only owners of a project can manage its members, and not themselves.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{
				Description:   "ID of the project. Changing it removes the member and invites them to the other project.",
				Required:      true,
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"user_id": schema.StringAttribute{
				Description:   "ID of the user, not the username. Changing it removes the member and invites the other user.",
				Required:      true,
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"role": schema.StringAttribute{
				Description: "Role in the project: `Owner`, `Executor` or `Viewer`.",
				Required:    true,
				Validators: []validator.String{stringvalidator.OneOf(
					string(litmus.MemberRoleOwner), string(litmus.MemberRoleExecutor), string(litmus.MemberRoleViewer),
				)},
			},
			"invitation": schema.StringAttribute{
				Description:   "`Pending` until the user accepts the invitation, then `Accepted`.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *projectMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// If there is a pending invitation, this only changes its role.
	projectID, userID := plan.ProjectID.ValueString(), plan.UserID.ValueString()
	if err := r.client.InviteMember(ctx, projectID, userID, litmus.MemberRole(plan.Role.ValueString())); err != nil {
		detail := "Could not invite the user: " + err.Error()
		if strings.Contains(err.Error(), "already a member") {
			detail += "\n\nTo manage them with Terraform, use `terraform import` with the ID \"" + projectID + "/" + userID + "\"."
		}
		resp.Diagnostics.AddError("Error creating Litmus Chaos Project Member", detail)
		return
	}

	plan.Invitation = types.StringValue(string(litmus.InvitationPending))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *projectMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	member, err := r.find(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos Project Member", "Could not read the member: "+err.Error())
		return
	}
	if member == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	state.Role = types.StringValue(string(member.Role))
	state.Invitation = types.StringValue(string(member.Invitation))
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *projectMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan projectMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.UpdateMemberRole(ctx, plan.ProjectID.ValueString(), plan.UserID.ValueString(), litmus.MemberRole(plan.Role.ValueString()))
	if err != nil {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Project Member", "Could not change the role: "+err.Error())
		return
	}

	// Litmus also reports success when the user is not a member.
	member, err := r.find(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Project Member", "The role was accepted, but it could not be confirmed: "+err.Error())
		return
	}
	if member == nil {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Project Member", "The user is not in the project anymore. Apply again to invite them.")
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *projectMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.RemoveMember(ctx, state.ProjectID.ValueString(), state.UserID.ValueString()); err != nil {
		// Litmus refuses to remove users who declined or left.
		if member, findErr := r.find(ctx, state); findErr == nil && member == nil {
			return
		}
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Project Member", "Could not remove the member: "+err.Error())
	}
}

// ImportState takes the IDs of the project and the user, separated by a slash.
func (r *projectMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, userID, _ := strings.Cut(req.ID, "/")
	if projectID == "" || userID == "" {
		resp.Diagnostics.AddError(
			"Invalid ID to import a Litmus Chaos Project Member",
			"Expected \"project_id/user_id\", got \""+req.ID+"\".",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), userID)...)
}

// find returns a member or invited user, or nil if the user certainly is neither, or the
// project does not exist. Litmus still lists the users who declined or left.
func (r *projectMemberResource) find(ctx context.Context, m projectMemberResourceModel) (*litmus.Member, error) {
	members, err := r.client.ListMembers(ctx, m.ProjectID.ValueString())
	if err != nil {
		if isProjectGone(ctx, r.client, m.ProjectID.ValueString()) {
			return nil, nil
		}
		return nil, err
	}
	for _, member := range members {
		if member.UserID != m.UserID.ValueString() {
			continue
		}
		switch member.Invitation {
		case litmus.InvitationPending, litmus.InvitationAccepted:
			return &member, nil
		case litmus.InvitationDeclined, litmus.InvitationExited:
			return nil, nil
		}
		return nil, errors.New("unknown state of the invitation: \"" + string(member.Invitation) + "\"")
	}
	return nil, nil
}
