package provider

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

var (
	_ resource.Resource                = &userResource{}
	_ resource.ResourceWithConfigure   = &userResource{}
	_ resource.ResourceWithModifyPlan  = &userResource{}
	_ resource.ResourceWithImportState = &userResource{}
)

type userResource struct {
	client *litmus.Client
}

type userResourceModel struct {
	ID              types.String `tfsdk:"id"`
	Username        types.String `tfsdk:"username"`
	Password        types.String `tfsdk:"password_wo"` // always null, except in the configuration
	PasswordVersion types.Int64  `tfsdk:"password_wo_version"`
	Role            types.String `tfsdk:"role"`
	Name            types.String `tfsdk:"name"`
	Email           types.String `tfsdk:"email"`
	Active          types.Bool   `tfsdk:"active"`
}

// NewUserResource returns the resource that manages users.
func NewUserResource() resource.Resource {
	return &userResource{}
}

func (r *userResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *userResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user"
}

func (r *userResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	const fixed = " Litmus cannot change it later, so that is an error."

	resp.Schema = schema.Schema{
		Description: "Manages a user of the control plane. Only admins can. Litmus cannot delete users, so destroying this resource " +
			"deactivates the user, whose username stays taken. To use that username again, import the user: the next apply " +
			"activates them, with the access they had. Litmus cannot deactivate admins either, so destroying one is an error: " +
			"use `terraform state rm` instead.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "ID of the user.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"username": schema.StringAttribute{
				Description: "Username to log in with." + fixed,
				Required:    true,
				Validators: []validator.String{stringvalidator.RegexMatches(
					regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]{2,253}$`),
					"must have 3 to 254 letters, digits or . _ - @ +, and start with a letter or digit",
				)},
			},
			"password_wo": schema.StringAttribute{
				Description: "Password to log in with: 8 to 16 characters, with a digit, a lowercase and an uppercase letter, and one of " +
					"`@$!%*?_&#`. Litmus makes new users change it. It is not stored in the state, so " +
					"changing it only has an effect together with `password_wo_version`.",
				Required:   true,
				Sensitive:  true,
				WriteOnly:  true,
				Validators: []validator.String{passwordValidator{}},
			},
			"password_wo_version": schema.Int64Attribute{
				Description: "Change it, for example to the next number, to replace the password of the user with `password_wo`. " +
					"After importing a user, setting it also replaces their password, so leave it out to keep the one they have.",
				Optional: true,
			},
			"role": schema.StringAttribute{
				Description: "Role in the control plane, either `admin` or `user`." + fixed,
				Required:    true,
				Validators:  []validator.String{stringvalidator.OneOf(string(litmus.RoleAdmin), string(litmus.RoleUser))},
			},
			"name": schema.StringAttribute{
				Description: "Display name. Only the user can change it later, so that is an error. " +
					"Without it, Terraform accepts the one the user has.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"email": schema.StringAttribute{
				Description: "Email. Only the user can change it later, so that is an error. " +
					"Without it, Terraform accepts the one the user has.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"active": schema.BoolAttribute{
				Description: "Whether the user can log in. Applying activates a user who was deactivated, with the password in `password_wo`.",
				Computed:    true,
				Default:     booldefault.StaticBool(true),
			},
		},
	}
}

// ModifyPlan refuses, while planning, the changes that Litmus cannot make.
func (r *userResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return // creating or destroying
	}
	var plan, state userResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if !resp.Diagnostics.HasError() {
		refuseFixedUserChanges(plan, state, &resp.Diagnostics)
	}
}

// refuseFixedUserChanges adds an error for each value that Litmus cannot change. Replacing the
// user is not an alternative, because their username stays taken. Update checks again what is
// not known yet while planning.
func refuseFixedUserChanges(plan, state userResourceModel, diags *diag.Diagnostics) {
	refuse := func(name string, planned, current types.String, hint string) {
		if planned.IsUnknown() || planned.Equal(current) {
			return
		}
		diags.AddAttributeError(path.Root(name), "Litmus cannot change the "+name+" of a user", "It is "+current.String()+". "+hint)
	}
	refuse("username", plan.Username, state.Username, "Use that value, or add another resource for a new user and remove this one.")
	refuse("role", plan.Role, state.Role, "Use that value, or create another user.")
	const profile = "Only the user can change it. Use that value, or leave it out to accept the one the user has."
	refuse("name", plan.Name, state.Name, profile)
	refuse("email", plan.Email, state.Email, profile)
}

func (r *userResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config userResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	user, err := r.client.CreateUser(ctx, litmus.CreateUserRequest{
		Username: plan.Username.ValueString(),
		Password: config.Password.ValueString(),
		Role:     litmus.Role(plan.Role.ValueString()),
		Email:    plan.Email.ValueString(),
		Name:     plan.Name.ValueString(),
	})
	if err != nil {
		detail := "Could not create the user: " + err.Error()
		if apiErr, ok := errors.AsType[*litmus.APIError](err); ok && apiErr.Code == "user_exists" {
			detail += "\n\nUsernames stay taken when users are deactivated. If this user is yours, import them with the username as the ID. " +
				"If they are deactivated, the next apply activates them, with the access they had. " +
				"If they are active, they keep their password unless `password_wo_version` is set."
		}
		resp.Diagnostics.AddError("Error creating Litmus Chaos User", detail)
		return
	}

	plan.set(user)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *userResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state userResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	user, err := r.find(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos User", "Could not read the user: "+err.Error())
		return
	}
	if user == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	state.set(user)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update sets the password and activates the user, which is all that an admin can change.
func (r *userResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, config userResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	refuseFixedUserChanges(plan, state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// The password goes first, so that the old one does not work when the user is active again.
	username := state.Username.ValueString()
	if !state.Active.ValueBool() || !plan.PasswordVersion.Equal(state.PasswordVersion) {
		if err := r.client.ResetPassword(ctx, username, config.Password.ValueString()); err != nil {
			resp.Diagnostics.AddError("Error updating Litmus Chaos User", "Could not set the password: "+err.Error())
			return
		}
	}
	if !state.Active.ValueBool() {
		if err := r.client.ReactivateUser(ctx, username); err != nil {
			resp.Diagnostics.AddError("Error updating Litmus Chaos User", "Could not activate the user: "+err.Error())
			return
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *userResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state userResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.DeactivateUser(ctx, state.Username.ValueString())
	if err == nil {
		return
	}
	user, findErr := r.find(ctx, state.ID.ValueString())
	if findErr == nil && (user == nil || !isActive(user)) {
		return
	}
	detail := "Could not deactivate the user: " + err.Error()
	if state.Role.ValueString() == string(litmus.RoleAdmin) {
		detail += "\n\nLitmus cannot deactivate admins. To stop managing this one, use `terraform state rm`. The user can still log in."
	}
	resp.Diagnostics.AddError("Error deleting Litmus Chaos User", detail)
}

// ImportState takes the username, because Litmus does not show the ID.
func (r *userResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	users, err := r.client.ListUsers(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Error importing Litmus Chaos User", "Could not list the users: "+err.Error())
		return
	}
	for _, user := range users {
		if user.Username == req.ID {
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), user.ID)...)
			return
		}
	}
	resp.Diagnostics.AddError("Error importing Litmus Chaos User", "There is no user with the username \""+req.ID+"\".")
}

// find returns a user, or nil if they certainly do not exist. Litmus says that a user does not
// exist when its database fails too, but not when it lists them.
func (r *userResource) find(ctx context.Context, id string) (*litmus.User, error) {
	user, err := r.client.GetUser(ctx, id)
	if !errors.Is(err, litmus.ErrNotFound) {
		return user, err
	}
	users, listErr := r.client.ListUsers(ctx)
	if listErr != nil {
		return nil, listErr
	}
	for _, user := range users {
		if user.ID == id {
			return &user, nil
		}
	}
	return nil, nil
}

func isActive(user *litmus.User) bool {
	return user.DeactivatedAt.IsZero()
}

func (m *userResourceModel) set(user *litmus.User) {
	m.ID = types.StringValue(user.ID)
	m.Username = types.StringValue(user.Username)
	m.Role = types.StringValue(string(user.Role))
	m.Name = types.StringValue(user.Name)
	m.Email = types.StringValue(user.Email)
	m.Active = types.BoolValue(isActive(user))
}

// passwordValidator has the rules of Litmus, which only checks them when a password changes.
type passwordValidator struct{}

func (passwordValidator) Description(context.Context) string {
	return "must have 8 to 16 characters, with a digit, a lowercase letter, an uppercase letter and one of @$!%*?_&#"
}

func (v passwordValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v passwordValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	password := req.ConfigValue.ValueString()
	valid := len(password) >= 8 && len(password) <= 16
	for _, needed := range []string{"0123456789", "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "@$!%*?_&#"} {
		valid = valid && strings.ContainsAny(password, needed)
	}
	if !valid {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid password", "It "+v.Description(ctx)+".")
	}
}
