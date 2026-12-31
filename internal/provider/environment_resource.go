package provider

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

var (
	_ resource.Resource                = &environmentResource{}
	_ resource.ResourceWithConfigure   = &environmentResource{}
	_ resource.ResourceWithImportState = &environmentResource{}
)

type environmentResource struct {
	client *litmus.Client
}

type environmentResourceModel struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	Name        types.String `tfsdk:"name"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
	Tags        types.Set    `tfsdk:"tags"`
}

// NewEnvironmentResource returns the resource that manages environments.
func NewEnvironmentResource() resource.Resource {
	return &environmentResource{}
}

func (r *environmentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *environmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_environment"
}

func (r *environmentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	notEmpty := []validator.String{stringvalidator.LengthAtLeast(1)}

	resp.Schema = schema.Schema{
		Description: "Manages an environment, which groups the chaos infrastructures of a project.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the environment. Litmus needs it to be unique across all projects, so by default it is " +
					"the name followed by random characters. A chosen ID stays taken if the project is deleted before the environment, and does not work with " +
					"`create_before_destroy`. Changing it creates a new environment.",
				Optional:   true,
				Computed:   true,
				Validators: notEmpty,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"project_id": schema.StringAttribute{
				Description:   "ID of the project it belongs to. Changing it creates a new environment.",
				Required:      true,
				Validators:    notEmpty,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Description: "Name of the environment.",
				Required:    true,
				Validators:  notEmpty,
			},
			"type": schema.StringAttribute{
				Description: "Either `PROD` or `NON_PROD`.",
				Required:    true,
				Validators: []validator.String{stringvalidator.OneOf(
					string(litmus.EnvironmentTypeProd), string(litmus.EnvironmentTypeNonProd),
				)},
			},
			"description": schema.StringAttribute{
				Description: "Description of the environment. Empty by default.",
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
			},
			"tags": schema.SetAttribute{
				Description: "Tags of the environment. None by default.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, nil)),
				Validators:  []validator.Set{setvalidator.NoNullValues(), setvalidator.ValueStringsAre(notEmpty...)},
			},
		},
	}
}

func (r *environmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan environmentResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	tags := plan.tags(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	id := plan.ID.ValueString()
	if id == "" {
		id = newEnvironmentID(plan.Name.ValueString())
	}
	environment, err := r.client.CreateEnvironment(ctx, plan.ProjectID.ValueString(), litmus.CreateEnvironmentRequest{
		ID:          id,
		Name:        plan.Name.ValueString(),
		Type:        litmus.EnvironmentType(plan.Type.ValueString()),
		Description: plan.Description.ValueString(),
		Tags:        tags,
	})
	generated := plan.ID.ValueString() == ""
	if err != nil && generated {
		// Litmus may have created it, or still be doing so. Nobody else has this ID.
		environment = r.findCreated(ctx, plan.ProjectID.ValueString(), id)
		if environment == nil && !isRejected(err) {
			// With an error, Terraform marks it as tainted: the next apply forgets it if it
			// does not exist, and replaces it if it does.
			plan.ID = types.StringValue(id)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		}
	}
	if environment == nil {
		detail := "Could not create the environment with ID \"" + id + "\": " + err.Error()
		if strings.Contains(err.Error(), "duplicate key") {
			detail += "\n\nAnother environment has that ID. It may be in another project, or left behind by a deleted one. " +
				"Choose a different ID, leave it out to generate one, or use `terraform import` if the environment is yours."
		}
		resp.Diagnostics.AddError("Error creating Litmus Chaos Environment", detail)
		return
	}

	plan.ID = types.StringValue(environment.ID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// isRejected reports whether Litmus itself answered a GraphQL request with an error, unlike
// a failure on the way. It usually means that nothing was created, but not if the error is
// of its database.
func isRejected(err error) bool {
	apiErr, ok := errors.AsType[*litmus.APIError](err)
	return ok && apiErr.StatusCode == http.StatusOK
}

// findCreated looks for an environment after failing to create it. It returns nil if it is not
// there, or not yet. It also works when Terraform was interrupted.
func (r *environmentResource) findCreated(ctx context.Context, projectID, id string) *litmus.Environment {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	environment, err := r.find(ctx, projectID, id)
	if err != nil {
		return nil
	}
	return environment
}

// find returns an environment, or nil if it certainly does not exist.
//
// It lists them because the error of GetEnvironment for a missing environment is the same
// text from the database that Litmus sends when, for example, it is the user that is missing.
func (r *environmentResource) find(ctx context.Context, projectID, id string) (*litmus.Environment, error) {
	list, err := r.client.ListEnvironments(ctx, projectID, litmus.ListEnvironmentsRequest{IDs: []string{id}})
	if err != nil {
		return nil, err
	}
	for _, environment := range list.Environments {
		if environment.ID == id {
			return &environment, nil
		}
	}
	return nil, nil
}

// newEnvironmentID follows the control plane, which suggests the name without some
// characters, and adds random ones, because two projects often have a "staging".
func newEnvironmentID(name string) string {
	prefix := strings.NewReplacer("-", "", "_", "", " ", "_").Replace(name)
	return prefix + "_" + strings.ToLower(rand.Text()[:8])
}

func (r *environmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state environmentResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	environment, err := r.find(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
	if err != nil && r.isLeftBehind(ctx, state, &resp.Diagnostics) {
		err = nil
	}
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos Environment", "Could not read the environment: "+err.Error())
		return
	}
	if environment == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	resp.Diagnostics.Append(state.set(ctx, environment)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *environmentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan environmentResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	tags := plan.tags(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	environmentType := litmus.EnvironmentType(plan.Type.ValueString())
	err := r.client.UpdateEnvironment(ctx, plan.ProjectID.ValueString(), litmus.UpdateEnvironmentRequest{
		ID:          plan.ID.ValueString(),
		Name:        plan.Name.ValueStringPointer(),
		Type:        &environmentType,
		Description: plan.Description.ValueStringPointer(),
		Tags:        tags,
	})
	if err == nil {
		// Litmus also reports success when the environment does not exist.
		var environment *litmus.Environment
		environment, err = r.find(ctx, plan.ProjectID.ValueString(), plan.ID.ValueString())
		if err == nil && environment == nil {
			err = errors.New("it was deleted outside Terraform. Apply again to create it")
		} else if err != nil {
			err = fmt.Errorf("the change was accepted, but it could not be confirmed: %w", err)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Environment", "Could not update the environment: "+err.Error())
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *environmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state environmentResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	projectID, id := state.ProjectID.ValueString(), state.ID.ValueString()
	if err := r.client.DeleteEnvironment(ctx, projectID, id); err != nil {
		if environment, findErr := r.find(ctx, projectID, id); findErr == nil && environment == nil {
			return
		}
		if r.isLeftBehind(ctx, state, &resp.Diagnostics) {
			return
		}
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Environment", "Could not delete the environment: "+err.Error())
	}
}

// ImportState takes the IDs of the project and the environment, separated by a slash.
func (r *environmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, id, _ := strings.Cut(req.ID, "/")
	if projectID == "" || id == "" {
		resp.Diagnostics.AddError(
			"Invalid ID to import a Litmus Chaos Environment",
			"Expected \"project_id/environment_id\", got \""+req.ID+"\".",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// isLeftBehind reports whether the project of an environment does not exist. If it was
// deleted first, Litmus keeps the environment, but nobody can reach it anymore, so all
// there is left is to warn.
func (r *environmentResource) isLeftBehind(ctx context.Context, state environmentResourceModel, diags *diag.Diagnostics) bool {
	if !isProjectGone(ctx, r.client, state.ProjectID.ValueString()) {
		return false
	}
	diags.AddWarning(
		"Litmus Chaos Project does not exist",
		"There is no project with ID \""+state.ProjectID.ValueString()+"\". If it was deleted before its environment with ID \""+
			state.ID.ValueString()+"\", Litmus keeps that environment out of reach, and its ID stays taken.",
	)
	return true
}

// tags never returns nil, which would keep the current tags when updating.
func (m *environmentResourceModel) tags(ctx context.Context, diags *diag.Diagnostics) []string {
	tags := []string{}
	diags.Append(m.Tags.ElementsAs(ctx, &tags, false)...)
	return tags
}

func (m *environmentResourceModel) set(ctx context.Context, environment *litmus.Environment) diag.Diagnostics {
	// Litmus accepts repeated tags, and sets do not.
	tags := append([]string{}, environment.Tags...)
	slices.Sort(tags)
	tags = slices.Compact(tags)
	var diags diag.Diagnostics
	m.Name = types.StringValue(environment.Name)
	m.Type = types.StringValue(string(environment.Type))
	m.Description = types.StringValue(environment.Description)
	m.Tags, diags = types.SetValueFrom(ctx, types.StringType, tags)
	return diags
}
