package provider

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource                = &projectResource{}
	_ resource.ResourceWithConfigure   = &projectResource{}
	_ resource.ResourceWithImportState = &projectResource{}
	_ resource.ResourceWithModifyPlan  = &projectResource{}
)

// projectResource is the resource implementation.
type projectResource struct {
	client *litmus.Client
}

type projectResourceModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Tags        types.Set    `tfsdk:"tags"`
	LastUpdated types.String `tfsdk:"last_updated"`
}

func NewProjectResource() resource.Resource {
	return &projectResource{}
}

// Configure adds the provider configured client to the resource.
func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

// Metadata returns the resource type name.
func (r *projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

// Schema defines the schema for the resource.
func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a project. Destroying it permanently deletes the project from Litmus, which needs Litmus 3.10.0 or later. " +
			"Delete its environments first, because Litmus leaves them behind with their IDs still taken. " +
			"To keep the project, use `terraform state rm` instead. " +
			"Only owners of a project can rename or delete it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the project.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Description: "Name of the project. It has to be unique in the control plane.",
				Required:    true,
			},
			"description": schema.StringAttribute{
				Description: "Description of the project. Litmus cannot change it later, so that is an error. " +
					"Without it, Terraform accepts the one the project has.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseNonNullStateForUnknown()},
			},
			"tags": schema.SetAttribute{
				Description: "Tags of the project. Litmus cannot change them later, so that is an error. " +
					"Without them, Terraform accepts the ones the project has.",
				ElementType:   types.StringType,
				Optional:      true,
				Computed:      true,
				Validators:    []validator.Set{setvalidator.NoNullValues(), setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1))},
				PlanModifiers: []planmodifier.Set{setplanmodifier.UseNonNullStateForUnknown()},
			},
			"last_updated": schema.StringAttribute{
				Description: "When Terraform last created, updated or imported the project.",
				Computed:    true,
			},
		},
	}
}

// ModifyPlan refuses, while planning, the changes that Litmus cannot make.
func (r *projectResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return // creating or destroying
	}
	var plan, state projectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	refuseFixedChanges(ctx, plan, state, &resp.Diagnostics)
}

// refuseFixedChanges adds an error for each value that differs from the one in the state and
// that Litmus only accepts when it creates a project. Creating it again to change them would
// delete everything in it. Update checks again what is not known yet while planning.
func refuseFixedChanges(ctx context.Context, plan, state projectResourceModel, diags *diag.Diagnostics) {
	refuse := func(name string, planned, current attr.Value) {
		value, err := planned.ToTerraformValue(ctx)
		if err != nil {
			diags.AddAttributeError(path.Root(name), "Invalid "+name, err.Error())
			return
		}
		// The state of v0.3.0 has null instead of the values in Litmus.
		if !value.IsFullyKnown() || current.IsNull() || planned.Equal(current) {
			return
		}
		diags.AddAttributeError(path.Root(name), "Litmus cannot change the "+name+" of a project",
			"It is "+current.String()+" since the project was created. Use that value, or leave \""+name+"\" out to accept it. "+
				"The only way to change it is to destroy the project, with everything in it, and create it again.")
	}
	refuse("description", plan.Description, state.Description)
	refuse("tags", plan.Tags, state.Tags)
}

// Create creates the resource and sets the initial Terraform state.
func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	// Retrieve the values from plan
	var plan projectResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	request := litmus.CreateProjectRequest{Name: plan.Name.ValueString(), Description: plan.Description.ValueString()}
	if !plan.Tags.IsUnknown() {
		resp.Diagnostics.Append(plan.Tags.ElementsAs(ctx, &request.Tags, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	project, err := r.client.CreateProject(ctx, request)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating project",
			"Could not create project, unexpected error: "+err.Error(),
		)
		return
	}

	resp.Diagnostics.Append(plan.set(ctx, project)...)
	plan.LastUpdated = types.StringValue(time.Now().Format(time.RFC850))

	// Set the state to populate all the data
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	project, err := r.client.GetProject(ctx, state.ID.ValueString())
	if err != nil {
		if isProjectGone(ctx, r.client, state.ID.ValueString()) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Error reading Litmus Chaos Project",
			"Could not read Litmus Chaos Project ID "+state.ID.ValueString()+": "+err.Error(),
		)
		return
	}

	resp.Diagnostics.Append(state.set(ctx, project)...)

	// Set refreshed state
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update updates the resource and sets the updated Terraform state on success.
func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state projectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.Description.IsNull() || state.Tags.IsNull() { // from v0.3.0, with -refresh=false
		project, err := r.client.GetProject(ctx, state.ID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(
				"Error updating Litmus Chaos Project Name",
				"Could not read Litmus Chaos project with ID "+state.ID.ValueString()+": "+err.Error(),
			)
			return
		}
		resp.Diagnostics.Append(state.set(ctx, project)...)
	}
	refuseFixedChanges(ctx, plan, state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// Litmus refuses to rename a project to the name it has.
	if !plan.Name.Equal(state.Name) {
		if err := r.client.RenameProject(ctx, plan.ID.ValueString(), plan.Name.ValueString()); err != nil {
			resp.Diagnostics.AddError(
				"Error updating Litmus Chaos Project Name",
				"Could not update Litmus Chaos project name with ID "+plan.ID.ValueString()+": "+err.Error(),
			)
			return
		}
	}

	// They are either equal to the ones in the state, or unknown.
	plan.Description, plan.Tags = state.Description, state.Tags
	plan.LastUpdated = types.StringValue(time.Now().Format(time.RFC850))

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete permanently deletes the project.
func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := state.ID.ValueString()
	if err := r.client.DeleteProject(ctx, id); err != nil {
		if isProjectGone(ctx, r.client, id) {
			return
		}
		resp.Diagnostics.AddError(
			"Error deleting Litmus Chaos Project",
			"Could not delete Litmus Chaos project with ID "+id+": "+err.Error()+". Only owners of a project can delete it.",
		)
	}
}

// isProjectGone reports whether a project was certainly deleted, after another request
// for it failed: Litmus answers that request alike for missing and forbidden projects.
//
// The role is the only thing that any user can ask about any project. Without a role the
// project still exists, but the caller is not a member.
func isProjectGone(ctx context.Context, client *litmus.Client, id string) bool {
	_, err := client.GetProjectRole(ctx, id)
	return errors.Is(err, litmus.ErrNotFound)
}

func (m *projectResourceModel) set(ctx context.Context, project *litmus.Project) diag.Diagnostics {
	var diags diag.Diagnostics
	m.ID = types.StringValue(project.ID)
	m.Name = types.StringValue(project.Name)
	m.Description = types.StringValue(project.Description)
	m.Tags, diags = tagSet(ctx, project.Tags)
	return diags
}

// tagSet returns the set of some tags. Litmus accepts repeated ones, and sets do not.
func tagSet(ctx context.Context, tags []string) (types.Set, diag.Diagnostics) {
	tags = append([]string{}, tags...)
	slices.Sort(tags)
	return types.SetValueFrom(ctx, types.StringType, slices.Compact(tags))
}

// ImportState imports the resource to the Terraform state.
func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	var plan projectResourceModel

	project, err := r.client.GetProject(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error importing Litmus Chaos Project",
			"Could not import Litmus Chaos project with ID "+req.ID+": "+err.Error(),
		)
		return
	}

	resp.Diagnostics.Append(plan.set(ctx, project)...)
	plan.LastUpdated = types.StringValue(time.Now().Format(time.RFC850))

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}
