package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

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

// inviting makes the check for an invitation and sending it a single step, because Terraform
// creates resources in parallel, and two of them may be for the same user.
var inviting sync.Mutex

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
			"Only owners of a project can manage its members, and not themselves. " +
			"Replacing it for the same user does not work with `create_before_destroy`.",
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

	const summary = "Error creating Litmus Chaos Project Member"
	projectID, userID := plan.ProjectID.ValueString(), plan.UserID.ValueString()
	// Inviting again someone who did not accept yet succeeds, and would take over an
	// invitation that something else manages.
	inviting.Lock()
	defer inviting.Unlock()
	member, err := r.find(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError(summary, "Could not check whether the user is already a member: "+explain(err))
		return
	}
	if member != nil {
		resp.Diagnostics.AddError(summary, "The user is already a member, or invited. "+
			"To manage them with Terraform, use `terraform import` with the ID \""+projectID+"/"+userID+"\". "+
			"Do not import the user that Terraform runs as, because owners cannot change or remove themselves.")
		return
	}

	err = r.client.InviteMember(ctx, projectID, userID, litmus.MemberRole(plan.Role.ValueString()))
	if err != nil {
		apiErr, ok := errors.AsType[*litmus.APIError](err)
		if refused := ok && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500; refused {
			resp.Diagnostics.AddError(summary, "Could not invite the user: "+explain(err))
			return
		}
		// Litmus may have invited them even if the answer was lost. If that is not certain,
		// the error makes Terraform mark the member as tainted, and the next apply cleans up.
		if !r.isInvited(ctx, plan) {
			resp.Diagnostics.AddError(summary, "It is not clear whether the user was invited: "+explain(err))
		}
	}

	plan.Invitation = types.StringValue(string(litmus.InvitationPending))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// isInvited reports whether the user certainly has the planned role. It also works when
// Terraform was interrupted.
func (r *projectMemberResource) isInvited(ctx context.Context, plan projectMemberResourceModel) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	member, err := r.find(ctx, plan)
	return err == nil && member != nil && string(member.Role) == plan.Role.ValueString()
}

func (r *projectMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	member, err := r.find(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos Project Member", "Could not read the member: "+explain(err))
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
		resp.Diagnostics.AddError("Error updating Litmus Chaos Project Member", "Could not change the role: "+explain(err))
		return
	}

	// Litmus also reports success when the user is not a member.
	member, err := r.find(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Project Member", "The role was accepted, but it could not be confirmed: "+explain(err))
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
		member, findErr := r.find(ctx, state)
		if findErr == nil && member == nil {
			return
		}
		detail := "Could not remove the member: " + explain(err)
		if findErr != nil {
			detail += "\n\nCould not check whether they are still in the project either: " + findErr.Error()
		}
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Project Member", detail)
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

// explain adds the most likely reason to the error of Litmus for a forbidden request.
func explain(err error) string {
	if apiErr, ok := errors.AsType[*litmus.APIError](err); ok && apiErr.StatusCode == http.StatusUnauthorized {
		return err.Error() + ". Only owners of a project can manage its members."
	}
	return err.Error()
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
