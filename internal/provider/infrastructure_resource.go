package provider

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
	"go.yaml.in/yaml/v3"
)

var (
	_ resource.Resource                = &infrastructureResource{}
	_ resource.ResourceWithConfigure   = &infrastructureResource{}
	_ resource.ResourceWithImportState = &infrastructureResource{}
)

type infrastructureResource struct {
	client *litmus.Client
}

type infrastructureResourceModel struct {
	ID                   types.String `tfsdk:"id"`
	ProjectID            types.String `tfsdk:"project_id"`
	EnvironmentID        types.String `tfsdk:"environment_id"`
	Name                 types.String `tfsdk:"name"`
	Scope                types.String `tfsdk:"scope"`
	Description          types.String `tfsdk:"description"`
	Tags                 types.Set    `tfsdk:"tags"`
	PlatformName         types.String `tfsdk:"platform_name"`
	Namespace            types.String `tfsdk:"namespace"`
	ServiceAccount       types.String `tfsdk:"service_account"`
	NamespaceExists      types.Bool   `tfsdk:"namespace_exists"`
	ServiceAccountExists types.Bool   `tfsdk:"service_account_exists"`
	SkipTLSVerify        types.Bool   `tfsdk:"skip_tls_verify"`
	NodeSelector         types.Map    `tfsdk:"node_selector"`
	Tolerations          types.List   `tfsdk:"tolerations"`
	AccessKey            types.String `tfsdk:"access_key"`
	Manifest             types.String `tfsdk:"manifest"`
}

type tolerationModel struct {
	Key      types.String `tfsdk:"key"`
	Operator types.String `tfsdk:"operator"`
	Value    types.String `tfsdk:"value"`
	Effect   types.String `tfsdk:"effect"`
	Seconds  types.Int32  `tfsdk:"toleration_seconds"`
}

// NewInfrastructureResource returns the resource that manages infrastructures.
func NewInfrastructureResource() resource.Resource {
	return &infrastructureResource{}
}

func (r *infrastructureResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *infrastructureResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_infrastructure"
}

func (r *infrastructureResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	notEmpty := []validator.String{stringvalidator.LengthAtLeast(1)}
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	// Litmus takes node selectors as "key1=value1,key2=value2".
	selector := regexp.MustCompile(`^[^,="]*$`)

	resp.Schema = schema.Schema{
		Description: "Registers an infrastructure: a Kubernetes cluster, or a namespace of one, where an agent runs experiments. " +
			"Litmus cannot change infrastructures, so any change replaces it, and the new agent has to be installed again. " +
			"This only registers it. Apply `manifest` to the cluster to install the agent, and delete what it created to remove " +
			"the agent, because destroying this resource leaves it in the cluster. An agent that is already there only notices " +
			"the manifest of a replacement after `kubectl rollout restart deployment subscriber event-tracker` in its namespace. " +
			"The state holds the credentials of the agent, so keep it safe.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "ID of the infrastructure.",
				Computed:      true,
				PlanModifiers: keep,
			},
			"project_id": schema.StringAttribute{
				Description:   "ID of the project it belongs to.",
				Required:      true,
				Validators:    notEmpty,
				PlanModifiers: replace,
			},
			"environment_id": schema.StringAttribute{
				Description:   "ID of the environment it belongs to.",
				Required:      true,
				Validators:    notEmpty,
				PlanModifiers: replace,
			},
			"name": schema.StringAttribute{
				Description:   "Name of the infrastructure.",
				Required:      true,
				Validators:    notEmpty,
				PlanModifiers: replace,
			},
			"scope": schema.StringAttribute{
				Description: "What the agent can act on: the whole `cluster`, or only its `namespace`. The manifest of the latter " +
					"creates neither the namespace nor the custom resource definitions of Litmus and Argo Workflows, which have to exist.",
				Required: true,
				Validators: []validator.String{stringvalidator.OneOf(
					string(litmus.InfrastructureScopeCluster), string(litmus.InfrastructureScopeNamespace),
				)},
				PlanModifiers: replace,
			},
			"description": schema.StringAttribute{
				Description:   "Description of the infrastructure. Empty by default.",
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString(""),
				PlanModifiers: replace,
			},
			"tags": schema.SetAttribute{
				Description:   "Tags of the infrastructure. None by default.",
				ElementType:   types.StringType,
				Optional:      true,
				Computed:      true,
				Default:       setdefault.StaticValue(types.SetValueMust(types.StringType, nil)),
				Validators:    []validator.Set{setvalidator.NoNullValues(), setvalidator.ValueStringsAre(notEmpty...)},
				PlanModifiers: []planmodifier.Set{setplanmodifier.RequiresReplace()},
			},
			"platform_name": schema.StringAttribute{
				Description: "Where the cluster runs, such as `AWS`. Only informative. `Others` by default, " +
					"while the web UI of Litmus uses `Kubernetes`.",
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString("Others"),
				Validators:    notEmpty,
				PlanModifiers: replace,
			},
			"namespace": schema.StringAttribute{
				Description:   "Namespace of the agent. `litmus` by default.",
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString("litmus"),
				Validators:    notEmpty,
				PlanModifiers: replace,
			},
			"service_account": schema.StringAttribute{
				Description:   "Service account of the agent. `litmus` by default.",
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString("litmus"),
				Validators:    notEmpty,
				PlanModifiers: replace,
			},
			"namespace_exists": schema.BoolAttribute{
				Description: "Whether the namespace already exists, so that the manifest does not create it. `false` by default. " +
					"With the `namespace` scope, the manifest never does.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplaceIf(
					func(ctx context.Context, req planmodifier.BoolRequest, resp *boolplanmodifier.RequiresReplaceIfFuncResponse) {
						var scope types.String
						resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("scope"), &scope)...)
						resp.RequiresReplace = scope.ValueString() != string(litmus.InfrastructureScopeNamespace)
					},
					"Replaces it, except with the namespace scope, where it changes nothing.",
					"Replaces it, except with the `namespace` scope, where it changes nothing.",
				)},
			},
			"service_account_exists": schema.BoolAttribute{
				Description:   "Whether the service account already exists, so that the manifest does not create it. `false` by default.",
				Optional:      true,
				Computed:      true,
				Default:       booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
			},
			"skip_tls_verify": schema.BoolAttribute{
				Description:   "Whether the agent accepts any certificate of Litmus. `false` by default.",
				Optional:      true,
				Computed:      true,
				Default:       booldefault.StaticBool(false),
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
			},
			"node_selector": schema.MapAttribute{
				Description:   "Labels of the nodes where the agent can run.",
				ElementType:   types.StringType,
				Optional:      true,
				PlanModifiers: []planmodifier.Map{mapplanmodifier.RequiresReplace()},
				Validators: []validator.Map{
					mapvalidator.SizeAtLeast(1),
					mapvalidator.NoNullValues(),
					mapvalidator.KeysAre(stringvalidator.LengthAtLeast(1), stringvalidator.RegexMatches(selector, "cannot have commas, equals signs or quotes")),
					mapvalidator.ValueStringsAre(stringvalidator.RegexMatches(selector, "cannot have commas, equals signs or quotes")),
				},
			},
			"tolerations": schema.ListNestedAttribute{
				Description:   "Taints of the nodes that the agent tolerates, as in the specification of a pod.",
				Optional:      true,
				Validators:    []validator.List{listvalidator.SizeAtLeast(1), listvalidator.NoNullValues()},
				PlanModifiers: []planmodifier.List{listplanmodifier.RequiresReplace()},
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"key":      schema.StringAttribute{Description: "Key of the taint.", Optional: true},
					"operator": schema.StringAttribute{Description: "How to compare the value, such as `Equal` or `Exists`.", Optional: true},
					"value":    schema.StringAttribute{Description: "Value of the taint.", Optional: true},
					"effect": schema.StringAttribute{
						Description: "Effect of the taint: `NoSchedule`, `PreferNoSchedule` or `NoExecute`.",
						Optional:    true,
						Validators:  []validator.String{stringvalidator.OneOf("NoSchedule", "PreferNoSchedule", "NoExecute")},
					},
					"toleration_seconds": schema.Int32Attribute{Description: "How long to tolerate a `NoExecute` taint.", Optional: true},
				}},
			},
			"access_key": schema.StringAttribute{
				Description: "Key of the agent when it was registered or imported, to install it without `manifest`. " +
					"Litmus gives the agent another one when it first connects, which is not stored here.",
				Computed:      true,
				Sensitive:     true,
				PlanModifiers: keep,
			},
			"manifest": schema.StringAttribute{
				Description: "YAML that installs the agent, for `kubectl apply`, from when it was registered or imported. " +
					"Do not apply it again after the agent connects: it has the first key, and the agent would not connect after its next restart. " +
					"To get a current one, remove this resource from the state and import it. " +
					"The agent connects to the address in `CHAOS_GRAPH_QL_ENDPOINT` of the Litmus server or, if that is empty, to the `host` of the provider.",
				Computed:      true,
				Sensitive:     true,
				PlanModifiers: keep,
			},
		},
	}
}

func (r *infrastructureResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan infrastructureResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	request := litmus.RegisterInfrastructureRequest{
		Name:                 plan.Name.ValueString(),
		EnvironmentID:        plan.EnvironmentID.ValueString(),
		Scope:                litmus.InfrastructureScope(plan.Scope.ValueString()),
		Description:          plan.Description.ValueString(),
		PlatformName:         plan.PlatformName.ValueString(),
		Namespace:            plan.Namespace.ValueString(),
		NamespaceExists:      plan.NamespaceExists.ValueBool(),
		ServiceAccount:       plan.ServiceAccount.ValueString(),
		ServiceAccountExists: plan.ServiceAccountExists.ValueBool(),
		SkipTLSVerify:        plan.SkipTLSVerify.ValueBool(),
	}
	resp.Diagnostics.Append(plan.Tags.ElementsAs(ctx, &request.Tags, false)...)
	labels := map[string]string{}
	resp.Diagnostics.Append(plan.NodeSelector.ElementsAs(ctx, &labels, false)...)
	var tolerations []tolerationModel
	resp.Diagnostics.Append(plan.Tolerations.ElementsAs(ctx, &tolerations, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	request.NodeSelector = nodeSelector(labels)
	for _, t := range tolerations {
		toleration := litmus.Toleration{
			Key: t.Key.ValueString(), Operator: t.Operator.ValueString(), Value: t.Value.ValueString(), Effect: t.Effect.ValueString(),
		}
		if !t.Seconds.IsNull() {
			toleration.Seconds = new(int(t.Seconds.ValueInt32()))
		}
		request.Tolerations = append(request.Tolerations, toleration)
	}

	registration, err := r.client.RegisterInfrastructure(ctx, plan.ProjectID.ValueString(), request)
	if err != nil {
		detail := "Could not register the infrastructure: " + err.Error()
		// Any other error may come after it was saved. Names are not unique, so there is no
		// way to tell which one it would be.
		if !strings.Contains(err.Error(), "Invalid EnvironmentID") && !strings.Contains(err.Error(), "permission_denied") {
			detail += "\n\nLitmus may have registered it anyway. If so, delete it there, or import it."
		}
		resp.Diagnostics.AddError("Error creating Litmus Chaos Infrastructure", detail)
		return
	}

	plan.ID = types.StringValue(registration.ID)
	plan.setManifest(registration.Manifest)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *infrastructureResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state infrastructureResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	const summary = "Error reading Litmus Chaos Infrastructure"
	infrastructure, err := r.find(ctx, state)
	if err != nil && r.isLeftBehind(ctx, state, &resp.Diagnostics) {
		err = nil
	}
	if err != nil {
		resp.Diagnostics.AddError(summary, "Could not read the infrastructure: "+err.Error())
		return
	}
	if infrastructure == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	state.EnvironmentID = types.StringValue(infrastructure.EnvironmentID)
	state.Name = types.StringValue(infrastructure.Name)
	state.Scope = types.StringValue(string(infrastructure.Scope))
	state.Description = types.StringValue(infrastructure.Description)
	state.PlatformName = types.StringValue(infrastructure.PlatformName)
	state.Namespace = types.StringValue(cmp.Or(infrastructure.Namespace, "litmus")) // the default of Litmus
	state.ServiceAccount = types.StringValue(cmp.Or(infrastructure.ServiceAccount, "litmus"))
	tags, diags := tagSet(ctx, infrastructure.Tags)
	resp.Diagnostics.Append(diags...)
	state.Tags = tags
	// The manifest changes when the agent connects, so only an import reads it.
	if state.Manifest.IsNull() {
		manifest, err := r.client.GetInfrastructureManifest(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(summary, "Could not read the manifest: "+err.Error())
			return
		}
		state.setManifest(manifest)
		resp.Diagnostics.Append(state.setSettings(ctx, manifest)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only saves whether the namespace exists, when that changes nothing in Litmus. Any
// other change replaces the infrastructure.
func (r *infrastructureResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var exists types.Bool
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("namespace_exists"), &exists)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("namespace_exists"), exists)...)
}

func (r *infrastructureResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state infrastructureResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.DeleteInfrastructure(ctx, state.ProjectID.ValueString(), state.ID.ValueString()); err != nil {
		if infrastructure, findErr := r.find(ctx, state); findErr == nil && infrastructure == nil {
			return
		}
		if r.isLeftBehind(ctx, state, &resp.Diagnostics) {
			return
		}
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Infrastructure", "Could not delete the infrastructure: "+err.Error())
	}
}

// ImportState takes the IDs of the project and the infrastructure, separated by a slash.
func (r *infrastructureResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, id, _ := strings.Cut(req.ID, "/")
	if projectID == "" || id == "" {
		resp.Diagnostics.AddError(
			"Invalid ID to import a Litmus Chaos Infrastructure",
			"Expected \"project_id/infrastructure_id\", got \""+req.ID+"\".",
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// find returns the infrastructure, or nil if it certainly does not exist. As with
// environments, only the list tells for sure.
func (r *infrastructureResource) find(ctx context.Context, m infrastructureResourceModel) (*litmus.Infrastructure, error) {
	list, err := r.client.ListInfrastructures(ctx, m.ProjectID.ValueString(), litmus.ListInfrastructuresRequest{IDs: []string{m.ID.ValueString()}})
	if err != nil {
		return nil, err
	}
	for _, infrastructure := range list.Infrastructures {
		if infrastructure.ID == m.ID.ValueString() {
			return &infrastructure, nil
		}
	}
	return nil, nil
}

// isLeftBehind reports whether the project of an infrastructure does not exist. Nobody can
// reach the infrastructure then, so all there is left is to warn about its agent.
func (r *infrastructureResource) isLeftBehind(ctx context.Context, state infrastructureResourceModel, diags *diag.Diagnostics) bool {
	if !isProjectGone(ctx, r.client, state.ProjectID.ValueString()) {
		return false
	}
	diags.AddWarning(
		"Litmus Chaos Project does not exist",
		"There is no project with ID \""+state.ProjectID.ValueString()+"\", so its infrastructure with ID \""+state.ID.ValueString()+
			"\" is out of reach. If its agent was installed in a cluster, it is still there.",
	)
	return true
}

var accessKey = regexp.MustCompile(`(?m)^\s*ACCESS_KEY: "?([^"\s]+)`)

// setManifest also takes the access key out of the manifest, the only place that has it.
func (m *infrastructureResourceModel) setManifest(manifest string) {
	m.Manifest = types.StringValue(manifest)
	m.AccessKey = types.StringNull()
	if match := accessKey.FindStringSubmatch(manifest); match != nil {
		m.AccessKey = types.StringValue(match[1])
	}
}

// setSettings takes from the manifest the settings that Litmus does not tell otherwise.
func (m *infrastructureResourceModel) setSettings(ctx context.Context, manifest string) diag.Diagnostics {
	var diags diag.Diagnostics
	type podSpec struct {
		NodeSelector map[string]string `yaml:"nodeSelector"`
		Tolerations  []struct {
			Key      string `yaml:"key"`
			Operator string `yaml:"operator"`
			Value    string `yaml:"value"`
			Effect   string `yaml:"effect"`
			Seconds  *int32 `yaml:"tolerationSeconds"`
		} `yaml:"tolerations"`
	}
	var (
		agent            *podSpec
		skipTLSVerify    string
		createsNamespace bool
		serviceAccounts  int
	)
	decoder := yaml.NewDecoder(strings.NewReader(manifest))
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		var object struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if err == nil {
			err = document.Decode(&object)
		}
		switch object.Kind + "/" + object.Metadata.Name {
		case "Namespace/" + m.Namespace.ValueString():
			createsNamespace = true
		case "ServiceAccount/" + m.ServiceAccount.ValueString():
			serviceAccounts++
		case "ConfigMap/subscriber-config":
			var config struct {
				Data struct {
					SkipTLSVerify string `yaml:"SKIP_SSL_VERIFY"`
				} `yaml:"data"`
			}
			err = document.Decode(&config)
			skipTLSVerify = config.Data.SkipTLSVerify
		case "Deployment/subscriber":
			var deployment struct {
				Spec struct {
					Template struct {
						Spec podSpec `yaml:"spec"`
					} `yaml:"template"`
				} `yaml:"spec"`
			}
			err = document.Decode(&deployment)
			agent = &deployment.Spec.Template.Spec
		}
		if err != nil {
			diags.AddError("Error reading Litmus Chaos Infrastructure", "Could not understand the manifest: "+err.Error())
			return diags
		}
	}
	if agent == nil || skipTLSVerify == "" {
		diags.AddError("Error reading Litmus Chaos Infrastructure", "The manifest does not have the settings of the agent.")
		return diags
	}

	// With the namespace scope the manifest never creates it, so there is no way to tell.
	m.NamespaceExists = types.BoolValue(!createsNamespace && m.Scope.ValueString() == string(litmus.InfrastructureScopeCluster))
	// Manifests always have these two, besides the one of the agent.
	if name := m.ServiceAccount.ValueString(); name == "litmus-admin" || name == "argo-chaos" {
		serviceAccounts--
	}
	m.ServiceAccountExists = types.BoolValue(serviceAccounts == 0)
	m.SkipTLSVerify = types.BoolValue(skipTLSVerify == "true")
	if len(agent.NodeSelector) > 0 {
		var d diag.Diagnostics
		m.NodeSelector, d = types.MapValueFrom(ctx, types.StringType, agent.NodeSelector)
		diags.Append(d...)
	}
	if len(agent.Tolerations) > 0 {
		text := func(value string) types.String {
			if value == "" {
				return types.StringNull()
			}
			return types.StringValue(value)
		}
		var tolerations []tolerationModel
		for _, t := range agent.Tolerations {
			tolerations = append(tolerations, tolerationModel{
				Key: text(t.Key), Operator: text(t.Operator), Value: text(t.Value), Effect: text(t.Effect), Seconds: types.Int32PointerValue(t.Seconds),
			})
		}
		var d diag.Diagnostics
		m.Tolerations, d = types.ListValueFrom(ctx, m.Tolerations.ElementType(ctx), tolerations)
		diags.Append(d...)
	}
	return diags
}

// nodeSelector joins labels the way that Litmus wants them.
func nodeSelector(labels map[string]string) string {
	pairs := make([]string, 0, len(labels))
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		pairs = append(pairs, key+"="+labels[key])
	}
	return strings.Join(pairs, ",")
}
