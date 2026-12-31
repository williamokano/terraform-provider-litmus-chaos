package provider

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
	"golang.org/x/crypto/ssh"
)

var (
	_ resource.Resource                   = &hubResource{}
	_ resource.ResourceWithConfigure      = &hubResource{}
	_ resource.ResourceWithValidateConfig = &hubResource{}
	_ resource.ResourceWithImportState    = &hubResource{}
)

type hubResource struct {
	client *litmus.Client
}

type hubResourceModel struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	Name        types.String `tfsdk:"name"`
	URL         types.String `tfsdk:"url"`
	Branch      types.String `tfsdk:"branch"`
	Description types.String `tfsdk:"description"`
	Tags        types.Set    `tfsdk:"tags"`
	AuthType    types.String `tfsdk:"auth_type"`
	Username    types.String `tfsdk:"username"`
	// The credentials are always null, except in the configuration.
	Password           types.String `tfsdk:"password_wo"`
	Token              types.String `tfsdk:"token_wo"`
	SSHPrivateKey      types.String `tfsdk:"ssh_private_key_wo"`
	CredentialsVersion types.Int64  `tfsdk:"credentials_wo_version"`
	Available          types.Bool   `tfsdk:"available"`
}

// hubCredentials are the attributes that each way to log in needs. No other can have them.
var hubCredentials = map[litmus.GitAuthType][]string{
	litmus.GitAuthTypeNone:  nil,
	litmus.GitAuthTypeBasic: {"username", "password_wo"},
	litmus.GitAuthTypeToken: {"token_wo"},
	litmus.GitAuthTypeSSH:   {"ssh_private_key_wo"},
}

// NewHubResource returns the resource that manages hubs.
func NewHubResource() resource.Resource {
	return &hubResource{}
}

func (r *hubResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *hubResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_hub"
}

func (r *hubResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	notEmpty := []validator.String{stringvalidator.LengthAtLeast(1)}
	const secret = " It is not stored in the state, so changing it only has an effect together with `credentials_wo_version`."

	resp.Schema = schema.Schema{
		Description: "Manages a ChaosHub of a project: a git repository with faults and experiments. " +
			"Hubs from a zip file are not supported, and the default hub of Litmus cannot be changed.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "ID of the hub.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				Description:   "ID of the project it belongs to. Changing it creates a new hub.",
				Required:      true,
				Validators:    notEmpty,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Description: "Name of the hub. It has to be unique in the project.",
				Required:    true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile(`^[^/]+$`), "must not be empty or have slashes, because Litmus uses it as a folder"),
					stringvalidator.NoneOf(".", ".."),
				},
			},
			"url": schema.StringAttribute{
				Description: "URL of the git repository.",
				Required:    true,
				Validators:  notEmpty,
			},
			"branch": schema.StringAttribute{
				Description: "Branch of the repository. Litmus also takes a tag, but then it cannot update the hub.",
				Required:    true,
				Validators:  notEmpty,
			},
			"description": schema.StringAttribute{
				Description: "Description of the hub. Empty by default.",
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
			},
			"tags": schema.SetAttribute{
				Description: "Tags of the hub. None by default.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, nil)),
				Validators:  []validator.Set{setvalidator.NoNullValues(), setvalidator.ValueStringsAre(notEmpty...)},
			},
			"auth_type": schema.StringAttribute{
				Description: "How Litmus logs in to the repository: `NONE`, the default, for public ones, `BASIC` with `username` and " +
					"`password_wo`, `TOKEN` with `token_wo`, or `SSH` with `ssh_private_key_wo`.",
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(string(litmus.GitAuthTypeNone)),
				Validators: []validator.String{stringvalidator.OneOf(
					string(litmus.GitAuthTypeNone), string(litmus.GitAuthTypeBasic),
					string(litmus.GitAuthTypeToken), string(litmus.GitAuthTypeSSH),
				)},
			},
			"username": schema.StringAttribute{
				Description: "Username for the repository. Litmus does not tell it, so changes made outside Terraform go unnoticed.",
				Optional:    true,
				Validators:  notEmpty,
			},
			"password_wo": schema.StringAttribute{
				Description: "Password for the repository." + secret,
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Validators:  notEmpty,
			},
			"token_wo": schema.StringAttribute{
				Description: "Access token for the repository." + secret,
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Validators:  notEmpty,
			},
			"ssh_private_key_wo": schema.StringAttribute{
				Description: "Private SSH key for the repository, without a passphrase." + secret,
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Validators:  []validator.String{sshKeyValidator{}},
			},
			"credentials_wo_version": schema.Int64Attribute{
				Description: "Change it, for example to the next number, to send a new password, token or key to Litmus.",
				Optional:    true,
			},
			"available": schema.BoolAttribute{
				Description: "Whether Litmus has a copy of the repository. Without one, applying makes Litmus fetch it again.",
				Computed:    true,
				Default:     booldefault.StaticBool(true),
			},
		},
	}
}

// ValidateConfig checks that the credentials are the ones for the type.
func (r *hubResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config hubResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.AuthType.IsUnknown() {
		return
	}
	authType := config.auth().Type
	needed, ok := hubCredentials[authType]
	if !ok {
		return // its validator explains it
	}
	for name, value := range map[string]types.String{
		"username": config.Username, "password_wo": config.Password, "token_wo": config.Token, "ssh_private_key_wo": config.SSHPrivateKey,
	} {
		isNeeded := false
		for _, n := range needed {
			isNeeded = isNeeded || n == name
		}
		switch {
		case value.IsUnknown() || isNeeded != value.IsNull():
		case isNeeded:
			resp.Diagnostics.AddAttributeError(path.Root(name), "Missing "+name, "It is needed when `auth_type` is \""+string(authType)+"\".")
		default:
			resp.Diagnostics.AddAttributeError(path.Root(name), "Unexpected "+name, "It has no use when `auth_type` is \""+string(authType)+"\".")
		}
	}
}

func (r *hubResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config hubResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	spec := plan.spec(ctx, config, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	id, err := r.client.CreateHub(ctx, plan.ProjectID.ValueString(), spec)
	if err != nil {
		detail := "Could not create the hub: " + err.Error()
		if strings.Contains(err.Error(), "name already exists") {
			detail += "\n\nIf that hub is yours, for example because a previous apply was interrupted, use `terraform import`."
		}
		resp.Diagnostics.AddError("Error creating Litmus Chaos Hub", detail)
		return
	}

	// Litmus reports success when it cannot clone the repository. With an error, Terraform
	// marks the hub as tainted, and the next apply replaces it.
	plan.ID = types.StringValue(id)
	broken, err := r.check(ctx, plan)
	if err != nil {
		resp.Diagnostics.AddWarning("Could not check the Litmus Chaos Hub",
			"Litmus saved the hub, but may not have a copy of the repository. The next plan will tell. "+err.Error())
	}
	if broken != nil {
		plan.Available = types.BoolValue(false)
		resp.Diagnostics.AddError("Error creating Litmus Chaos Hub", "Litmus saved the hub, but it does not work: "+broken.Error())
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// check returns why a hub does not work, or nil if it does. It fails when it cannot tell.
func (r *hubResource) check(ctx context.Context, m hubResourceModel) (broken, err error) {
	hub, err := r.find(ctx, m)
	if err != nil {
		return nil, err
	}
	if hub == nil {
		return errors.New("it was deleted outside Terraform"), nil
	}
	if hub.IsAvailable {
		return nil, nil
	}
	// This tries again, and unlike the creation, it tells what went wrong.
	if err := r.client.SyncHub(ctx, m.ProjectID.ValueString(), m.ID.ValueString()); err != nil {
		return err, nil
	}
	hub, err = r.find(ctx, m)
	if err == nil && (hub == nil || !hub.IsAvailable) {
		broken = errors.New("there is no copy of the repository in Litmus")
	}
	return broken, err
}

func (r *hubResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state hubResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	hub, err := r.find(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos Hub", "Could not read the hub: "+err.Error())
		return
	}
	if hub == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	if hub.IsDefault || hub.Branch == "" { // hubs from a zip file have no branch
		resp.Diagnostics.AddError("Unsupported Litmus Chaos Hub",
			"The hub \""+hub.Name+"\" is not in a git repository, or is the default one, which cannot be changed.")
		return
	}

	resp.Diagnostics.Append(state.set(ctx, hub)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *hubResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, config hubResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	spec := plan.spec(ctx, config, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	if !plan.Name.Equal(state.Name) {
		// Litmus only checks this when it creates hubs, and would mix the files of both.
		hubs, err := r.client.ListHubs(ctx, plan.ProjectID.ValueString(), litmus.ListHubsRequest{})
		if err != nil {
			resp.Diagnostics.AddError("Error updating Litmus Chaos Hub", "Could not check that the name is free: "+err.Error())
			return
		}
		for _, hub := range hubs {
			if hub.Name == spec.Name && hub.ID != plan.ID.ValueString() {
				resp.Diagnostics.AddAttributeError(path.Root("name"), "Error updating Litmus Chaos Hub",
					"The project has another hub with the name \""+hub.Name+"\".")
				return
			}
		}
	}

	err := r.client.UpdateHub(ctx, plan.ProjectID.ValueString(), plan.ID.ValueString(), spec)
	if err == nil {
		var checkErr error
		if err, checkErr = r.check(ctx, plan); checkErr != nil {
			resp.Diagnostics.AddWarning("Could not check the Litmus Chaos Hub",
				"Litmus updated the hub, but may not have a copy of the repository. The next plan will tell. "+checkErr.Error())
		}
	}
	if err != nil {
		// Terraform keeps the previous state, so the next apply tries again.
		resp.Diagnostics.AddError("Error updating Litmus Chaos Hub",
			"Could not update the hub: "+err.Error()+"\n\nThe hub may not work until it is updated successfully. If its branch is a tag, use a branch, because Litmus cannot update it.")
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *hubResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state hubResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.DeleteHub(ctx, state.ProjectID.ValueString(), state.ID.ValueString()); err != nil {
		if hub, findErr := r.find(ctx, state); findErr == nil && hub == nil {
			return
		}
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Hub", "Could not delete the hub: "+err.Error())
	}
}

// ImportState takes the IDs of the project and the hub, separated by a slash.
func (r *hubResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, id, _ := strings.Cut(req.ID, "/")
	if projectID == "" || id == "" {
		resp.Diagnostics.AddError("Invalid ID to import a Litmus Chaos Hub", "Expected \"project_id/hub_id\", got \""+req.ID+"\".")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// find returns a hub, or nil if it certainly does not exist, or its project does not.
func (r *hubResource) find(ctx context.Context, m hubResourceModel) (*litmus.Hub, error) {
	hubs, err := r.client.ListHubs(ctx, m.ProjectID.ValueString(), litmus.ListHubsRequest{IDs: []string{m.ID.ValueString()}})
	if err != nil {
		if isProjectGone(ctx, r.client, m.ProjectID.ValueString()) {
			return nil, nil
		}
		return nil, err
	}
	for _, hub := range hubs {
		if hub.ID == m.ID.ValueString() {
			return &hub, nil
		}
	}
	return nil, nil
}

// auth returns the credentials, which only the configuration has.
func (m *hubResourceModel) auth() litmus.GitAuth {
	auth := litmus.GitAuth{
		Type: litmus.GitAuthTypeNone, Token: m.Token.ValueString(), Username: m.Username.ValueString(),
		Password: m.Password.ValueString(), SSHPrivateKey: m.SSHPrivateKey.ValueString(),
	}
	if !m.AuthType.IsNull() {
		auth.Type = litmus.GitAuthType(m.AuthType.ValueString())
	}
	return auth
}

func (m *hubResourceModel) spec(ctx context.Context, config hubResourceModel, diags *diag.Diagnostics) litmus.HubSpec {
	spec := litmus.HubSpec{
		Name:        m.Name.ValueString(),
		Description: m.Description.ValueString(),
		URL:         m.URL.ValueString(),
		Branch:      m.Branch.ValueString(),
		GitAuth:     config.auth(),
	}
	diags.Append(m.Tags.ElementsAs(ctx, &spec.Tags, false)...)
	return spec
}

func (m *hubResourceModel) set(ctx context.Context, hub *litmus.Hub) diag.Diagnostics {
	var diags diag.Diagnostics
	m.Name = types.StringValue(hub.Name)
	m.URL = types.StringValue(hub.URL)
	m.Branch = types.StringValue(hub.Branch)
	m.Description = types.StringValue(hub.Description)
	m.AuthType = types.StringValue(string(hub.AuthType))
	m.Available = types.BoolValue(hub.IsAvailable)
	m.Tags, diags = tagSet(ctx, hub.Tags)
	return diags
}

// sshKeyValidator refuses the keys that Litmus cannot read, because it would keep using its
// copy of the repository without saying so.
type sshKeyValidator struct{}

func (sshKeyValidator) Description(context.Context) string {
	return "must be a private SSH key without a passphrase"
}

func (v sshKeyValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v sshKeyValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := ssh.ParsePrivateKey([]byte(req.ConfigValue.ValueString())); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid SSH key", "It "+v.Description(ctx)+": "+err.Error())
	}
}
