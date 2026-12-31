package provider

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/objectvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

var (
	_ resource.Resource                   = &probeResource{}
	_ resource.ResourceWithConfigure      = &probeResource{}
	_ resource.ResourceWithValidateConfig = &probeResource{}
	_ resource.ResourceWithImportState    = &probeResource{}
)

type probeResource struct {
	client *litmus.Client
}

type probeResourceModel struct {
	ProjectID         types.String          `tfsdk:"project_id"`
	Name              types.String          `tfsdk:"name"`
	Description       types.String          `tfsdk:"description"`
	Tags              types.Set             `tfsdk:"tags"`
	Timeout           types.String          `tfsdk:"timeout"`
	Interval          types.String          `tfsdk:"interval"`
	Attempts          types.Int64           `tfsdk:"attempts"`
	Retries           types.Int64           `tfsdk:"retries"`
	PollingInterval   types.String          `tfsdk:"polling_interval"`
	InitialDelay      types.String          `tfsdk:"initial_delay"`
	EvaluationTimeout types.String          `tfsdk:"evaluation_timeout"`
	StopOnFailure     types.Bool            `tfsdk:"stop_on_failure"`
	HTTP              *httpProbeModel       `tfsdk:"http"`
	Command           *commandProbeModel    `tfsdk:"command"`
	Prometheus        *prometheusProbeModel `tfsdk:"prometheus"`
	Kubernetes        *kubernetesProbeModel `tfsdk:"kubernetes"`
}

type httpProbeModel struct {
	URL                types.String `tfsdk:"url"`
	InsecureSkipVerify types.Bool   `tfsdk:"insecure_skip_verify"`
	Method             types.String `tfsdk:"method"`
	Criteria           types.String `tfsdk:"criteria"`
	ResponseCode       types.String `tfsdk:"response_code"`
	ContentType        types.String `tfsdk:"content_type"`
	Body               types.String `tfsdk:"body"`
	BodyPath           types.String `tfsdk:"body_path"`
}

type comparatorModel struct {
	Type     types.String `tfsdk:"type"`
	Criteria types.String `tfsdk:"criteria"`
	Value    types.String `tfsdk:"value"`
}

type commandProbeModel struct {
	Command    types.String     `tfsdk:"command"`
	Comparator *comparatorModel `tfsdk:"comparator"`
	Source     types.String     `tfsdk:"source"`
}

type prometheusProbeModel struct {
	Endpoint   types.String     `tfsdk:"endpoint"`
	Query      types.String     `tfsdk:"query"`
	QueryPath  types.String     `tfsdk:"query_path"`
	Comparator *comparatorModel `tfsdk:"comparator"`
}

type kubernetesProbeModel struct {
	Group         types.String `tfsdk:"group"`
	Version       types.String `tfsdk:"version"`
	Resource      types.String `tfsdk:"resource"`
	Namespace     types.String `tfsdk:"namespace"`
	ResourceNames types.String `tfsdk:"resource_names"`
	FieldSelector types.String `tfsdk:"field_selector"`
	LabelSelector types.String `tfsdk:"label_selector"`
	Operation     types.String `tfsdk:"operation"`
}

// What the agent understands. Litmus itself accepts anything.
var (
	numberCriteria = []string{"==", "!=", ">=", "<=", ">", "<", "oneOf", "between"}
	stringCriteria = []string{"equal", "notEqual", "contains", "matches", "notMatches", "oneOf"}
)

// NewProbeResource returns the resource that manages probes.
func NewProbeResource() resource.Resource {
	return &probeResource{}
}

func (r *probeResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *probeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_probe"
}

func (r *probeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	notEmpty := []validator.String{stringvalidator.LengthAtLeast(1)}
	optional := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Description: description, Optional: true, Validators: notEmpty}
	}
	required := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Description: description, Required: true, Validators: notEmpty}
	}
	optionalDuration := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Description: description, Optional: true, Validators: []validator.String{durationValidator{}}}
	}
	requiredDuration := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Description: description, Required: true, Validators: []validator.String{durationValidator{}}}
	}
	comparator := schema.SingleNestedAttribute{
		Description: "What to compare the result with.",
		Required:    true,
		Attributes: map[string]schema.Attribute{
			"type": schema.StringAttribute{
				Description: "Type of the result: `string`, `int` or `float`.",
				Required:    true,
				Validators:  []validator.String{stringvalidator.OneOf("string", "int", "float")},
			},
			"criteria": schema.StringAttribute{
				Description: "For numbers, one of `" + strings.Join(numberCriteria, "`, `") + "`. For strings, one of `" + strings.Join(stringCriteria, "`, `") + "`.",
				Required:    true,
			},
			"value": schema.StringAttribute{Description: "Expected value.", Required: true},
		},
	}
	kind := func(description string, attributes map[string]schema.Attribute, validators ...validator.Object) schema.SingleNestedAttribute {
		return schema.SingleNestedAttribute{
			Description: description,
			Optional:    true,
			Attributes:  attributes,
			Validators:  validators,
			PlanModifiers: []planmodifier.Object{objectplanmodifier.RequiresReplaceIf(
				func(_ context.Context, req planmodifier.ObjectRequest, resp *objectplanmodifier.RequiresReplaceIfFuncResponse) {
					resp.RequiresReplace = req.StateValue.IsNull() != req.PlanValue.IsNull()
				},
				"Changing the type of the probe creates a new one.", "Changing the type of the probe creates a new one.",
			)},
		}
	}

	resp.Schema = schema.Schema{
		Description: "Manages a probe of a project, which checks a hypothesis about the system while a fault runs. " +
			"It needs exactly one of `http`, `command`, `prometheus` and `kubernetes`. Changing which one creates a new probe.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{
				Description:   "ID of the project it belongs to. Changing it creates a new probe.",
				Required:      true,
				Validators:    notEmpty,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Description:   "Name of the probe, which identifies it in the project. Changing it creates a new probe.",
				Required:      true,
				Validators:    notEmpty,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"description": schema.StringAttribute{
				Description: "Description of the probe. Empty by default.",
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
			},
			"tags": schema.SetAttribute{
				Description: "Tags of the probe. None by default.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, nil)),
				Validators:  []validator.Set{setvalidator.NoNullValues(), setvalidator.ValueStringsAre(notEmpty...)},
			},
			"timeout":            requiredDuration("How long each check can take, such as `5s`."),
			"interval":           requiredDuration("Time between attempts, such as `2s`."),
			"polling_interval":   optionalDuration("Time between checks in the continuous modes, such as `1s`."),
			"initial_delay":      optionalDuration("Time to wait before the first check, such as `10s`. Litmus does not support it with `kubernetes`."),
			"evaluation_timeout": optionalDuration("How long to evaluate the probe for, such as `1m`."),
			"attempts": schema.Int64Attribute{
				Description: "How many times to try before the check fails.",
				Optional:    true,
				Validators:  []validator.Int64{int64validator.Between(1, 1<<31-1)},
			},
			"retries": schema.Int64Attribute{
				Description: "How many times to repeat a failed check.",
				Optional:    true,
				Validators:  []validator.Int64{int64validator.Between(1, 1<<31-1)},
			},
			"stop_on_failure": schema.BoolAttribute{
				Description: "Whether to stop the experiment when the probe fails. `false` by default.",
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
			},
			"http": kind("Checks the status of the response of a URL.", map[string]schema.Attribute{
				"url": required("URL to request."),
				"insecure_skip_verify": schema.BoolAttribute{
					Description: "Whether to accept any TLS certificate. `false` by default.",
					Optional:    true,
					Computed:    true,
					Default:     booldefault.StaticBool(false),
				},
				"method": schema.StringAttribute{
					Description: "Either `GET` or `POST`.",
					Required:    true,
					Validators:  []validator.String{stringvalidator.OneOf("GET", "POST")},
				},
				"criteria": schema.StringAttribute{
					Description: "How to compare the status: one of `" + strings.Join(numberCriteria, "`, `") + "`.",
					Required:    true,
					Validators:  []validator.String{stringvalidator.OneOfCaseInsensitive(numberCriteria...)},
				},
				"response_code": required("Expected status, such as `200`."),
				"content_type":  optional("Content type of a `POST`. Litmus does not tell it, so changes made outside Terraform go unnoticed."),
				"body":          optional("Body of a `POST`. Litmus does not tell it, so changes made outside Terraform go unnoticed."),
				"body_path":     optional("File with the body of a `POST`, instead of `body`. Litmus does not tell it, so changes made outside Terraform go unnoticed."),
			}, objectvalidator.ExactlyOneOf(
				path.MatchRoot("http"), path.MatchRoot("command"), path.MatchRoot("prometheus"), path.MatchRoot("kubernetes"),
			)),
			"command": kind("Checks the output of a shell command.", map[string]schema.Attribute{
				"command":    required("Command to run."),
				"comparator": comparator,
				"source": schema.StringAttribute{
					Description: "JSON object that describes the pod to run the command in, such as `jsonencode({ image = \"busybox\" })`. " +
						"Without it, the command runs in the pod of the fault.",
					Optional:   true,
					Validators: []validator.String{jsonObjectValidator{}},
				},
			}),
			"prometheus": kind("Checks the result of a Prometheus query. It needs either `query` or `query_path`.", map[string]schema.Attribute{
				"endpoint": required("URL of Prometheus."),
				"query": schema.StringAttribute{
					Description: "Query to run.",
					Optional:    true,
					Validators: append([]validator.String{stringvalidator.ExactlyOneOf(
						path.MatchRelative().AtParent().AtName("query"), path.MatchRelative().AtParent().AtName("query_path"),
					)}, notEmpty...),
				},
				"query_path": optional("File with the query."),
				"comparator": comparator,
			}),
			"kubernetes": kind("Checks, creates or deletes Kubernetes resources.", map[string]schema.Attribute{
				"group":          optional("API group of the resource, such as `apps`. Leave it out for the core one."),
				"version":        required("API version of the resource, such as `v1`."),
				"resource":       required("Plural name of the kind of resource, such as `deployments`."),
				"namespace":      optional("Namespace of the resource."),
				"resource_names": optional("Names of the resources, separated by commas."),
				"field_selector": optional("Field selector of the resources."),
				"label_selector": optional("Label selector of the resources."),
				"operation": schema.StringAttribute{
					Description: "One of `present`, `absent`, `create` and `delete`.",
					Required:    true,
					Validators:  []validator.String{stringvalidator.OneOf("present", "absent", "create", "delete")},
				},
			}),
		},
	}
}

// ValidateConfig checks the attributes that depend on others.
func (r *probeResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	get := func(p path.Path) types.String {
		var value types.String
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, p, &value)...)
		return value
	}
	isSet := func(value types.String) bool { return !value.IsNull() && !value.IsUnknown() }

	http := path.Root("http")
	if get(http.AtName("method")).ValueString() == "GET" {
		for _, name := range []string{"content_type", "body", "body_path"} {
			if isSet(get(http.AtName(name))) {
				resp.Diagnostics.AddAttributeError(http.AtName(name), "Unexpected "+name, "It has no use when `method` is \"GET\".")
			}
		}
	}
	if isSet(get(http.AtName("body"))) && isSet(get(http.AtName("body_path"))) {
		resp.Diagnostics.AddAttributeError(http.AtName("body_path"), "Unexpected body_path", "Use either `body` or `body_path`.")
	}

	for _, kind := range []string{"command", "prometheus"} {
		comparator := path.Root(kind).AtName("comparator")
		kind, criteria := get(comparator.AtName("type")), get(comparator.AtName("criteria"))
		if !isSet(kind) || !isSet(criteria) {
			continue
		}
		allowed := numberCriteria
		if kind.ValueString() == "string" {
			allowed = stringCriteria
		}
		if !containsFold(allowed, criteria.ValueString()) {
			resp.Diagnostics.AddAttributeError(comparator.AtName("criteria"), "Invalid criteria",
				"With the type \""+kind.ValueString()+"\" it has to be one of: "+strings.Join(allowed, ", ")+".")
		}
	}

	var kubernetes types.Object
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("kubernetes"), &kubernetes)...)
	if !kubernetes.IsNull() && !kubernetes.IsUnknown() && isSet(get(path.Root("initial_delay"))) {
		resp.Diagnostics.AddAttributeError(path.Root("initial_delay"), "Unexpected initial_delay", "Litmus does not support it with `kubernetes`.")
	}
}

func containsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(item, value) {
			return true
		}
	}
	return false
}

func (r *probeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan probeResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	spec := plan.spec(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	probe, err := r.client.CreateProbe(ctx, plan.ProjectID.ValueString(), spec)
	if err != nil {
		detail := "Could not create the probe: " + err.Error()
		if strings.Contains(err.Error(), "probe already exists") {
			detail += "\n\nIf that probe is yours, for example because a previous apply was interrupted, use `terraform import`."
		}
		resp.Diagnostics.AddError("Error creating Litmus Chaos Probe", detail)
		return
	}
	plan.checkSource(probe, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *probeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state probeResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	probe, err := r.find(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos Probe", "Could not read the probe: "+err.Error())
		return
	}
	if probe == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	resp.Diagnostics.Append(state.set(ctx, probe)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *probeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan probeResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	spec := plan.spec(ctx, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.UpdateProbe(ctx, plan.ProjectID.ValueString(), spec); err != nil {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Probe", "Could not update the probe: "+err.Error())
		return
	}
	if probe, err := r.find(ctx, plan); err == nil && probe != nil {
		plan.checkSource(probe, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *probeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state probeResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.DeleteProbe(ctx, state.ProjectID.ValueString(), state.Name.ValueString()); err != nil {
		if probe, findErr := r.find(ctx, state); findErr == nil && probe == nil {
			return
		}
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Probe", "Could not delete the probe: "+err.Error())
	}
}

// ImportState takes the ID of the project and the name of the probe, separated by a slash.
func (r *probeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, name, _ := strings.Cut(req.ID, "/")
	if projectID == "" || name == "" {
		resp.Diagnostics.AddError("Invalid ID to import a Litmus Chaos Probe", "Expected \"project_id/probe_name\", got \""+req.ID+"\".")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}

// find returns a probe, or nil if it certainly does not exist, or its project does not.
//
// It lists them because the error of GetProbe for a missing probe can also mean that
// something else is missing.
func (r *probeResource) find(ctx context.Context, m probeResourceModel) (*litmus.Probe, error) {
	probes, err := r.client.ListProbes(ctx, m.ProjectID.ValueString(), litmus.ListProbesRequest{Names: []string{m.Name.ValueString()}})
	if err != nil {
		if isProjectGone(ctx, r.client, m.ProjectID.ValueString()) {
			return nil, nil
		}
		return nil, err
	}
	for _, probe := range probes {
		if probe.Name == m.Name.ValueString() {
			return &probe, nil
		}
	}
	return nil, nil
}

func (m *probeResourceModel) spec(ctx context.Context, diags *diag.Diagnostics) litmus.ProbeSpec {
	spec := litmus.ProbeSpec{Name: m.Name.ValueString(), Description: m.Description.ValueString()}
	diags.Append(m.Tags.ElementsAs(ctx, &spec.Tags, false)...)
	settings := litmus.ProbeSettings{
		Timeout:           m.Timeout.ValueString(),
		Interval:          m.Interval.ValueString(),
		Attempts:          int(m.Attempts.ValueInt64()),
		Retries:           int(m.Retries.ValueInt64()),
		PollingInterval:   m.PollingInterval.ValueString(),
		InitialDelay:      m.InitialDelay.ValueString(),
		EvaluationTimeout: m.EvaluationTimeout.ValueString(),
		StopOnFailure:     m.StopOnFailure.ValueBool(),
	}
	switch {
	case m.HTTP != nil:
		probe := litmus.HTTPProbe{ProbeSettings: settings, URL: m.HTTP.URL.ValueString(), InsecureSkipVerify: m.HTTP.InsecureSkipVerify.ValueBool()}
		if m.HTTP.Method.ValueString() == "GET" {
			probe.Method.Get = &litmus.HTTPGet{Criteria: m.HTTP.Criteria.ValueString(), ResponseCode: m.HTTP.ResponseCode.ValueString()}
		} else {
			probe.Method.Post = &litmus.HTTPPost{
				Criteria: m.HTTP.Criteria.ValueString(), ResponseCode: m.HTTP.ResponseCode.ValueString(),
				ContentType: m.HTTP.ContentType.ValueString(), Body: m.HTTP.Body.ValueString(), BodyPath: m.HTTP.BodyPath.ValueString(),
			}
		}
		spec.HTTP = &probe
	case m.Command != nil:
		spec.Command = &litmus.CommandProbe{
			ProbeSettings: settings, Command: m.Command.Command.ValueString(),
			Comparator: m.Command.Comparator.value(), Source: m.Command.Source.ValueString(),
		}
	case m.Prometheus != nil:
		spec.Prometheus = &litmus.PrometheusProbe{
			ProbeSettings: settings, Endpoint: m.Prometheus.Endpoint.ValueString(), Query: m.Prometheus.Query.ValueString(),
			QueryPath: m.Prometheus.QueryPath.ValueString(), Comparator: m.Prometheus.Comparator.value(),
		}
	case m.Kubernetes != nil:
		k := m.Kubernetes
		spec.Kubernetes = &litmus.KubernetesProbe{
			ProbeSettings: settings, Group: k.Group.ValueString(), Version: k.Version.ValueString(), Resource: k.Resource.ValueString(),
			Namespace: k.Namespace.ValueString(), ResourceNames: k.ResourceNames.ValueString(), FieldSelector: k.FieldSelector.ValueString(),
			LabelSelector: k.LabelSelector.ValueString(), Operation: k.Operation.ValueString(),
		}
	}
	return spec
}

func (m *probeResourceModel) set(ctx context.Context, probe *litmus.Probe) diag.Diagnostics {
	var diags diag.Diagnostics
	m.Description = types.StringValue(probe.Description)
	m.Tags, diags = tagSet(ctx, probe.Tags)

	previous := *m
	m.HTTP, m.Command, m.Prometheus, m.Kubernetes = nil, nil, nil, nil
	var settings litmus.ProbeSettings
	switch {
	case probe.HTTP != nil:
		settings = probe.HTTP.ProbeSettings
		m.HTTP = &httpProbeModel{
			URL: types.StringValue(probe.HTTP.URL), InsecureSkipVerify: types.BoolValue(probe.HTTP.InsecureSkipVerify),
		}
		if get := probe.HTTP.Method.Get; get != nil {
			m.HTTP.Method = types.StringValue("GET")
			m.HTTP.Criteria, m.HTTP.ResponseCode = types.StringValue(get.Criteria), types.StringValue(get.ResponseCode)
		} else if post := probe.HTTP.Method.Post; post != nil {
			m.HTTP.Method = types.StringValue("POST")
			m.HTTP.Criteria, m.HTTP.ResponseCode = types.StringValue(post.Criteria), types.StringValue(post.ResponseCode)
			// Litmus does not return the rest.
			if previous.HTTP != nil {
				m.HTTP.ContentType, m.HTTP.Body, m.HTTP.BodyPath = previous.HTTP.ContentType, previous.HTTP.Body, previous.HTTP.BodyPath
			}
		}
	case probe.Command != nil:
		settings = probe.Command.ProbeSettings
		m.Command = &commandProbeModel{
			Command: types.StringValue(probe.Command.Command), Comparator: newComparatorModel(probe.Command.Comparator),
			Source: textOrNull(probe.Command.Source),
		}
		if previous.Command != nil && isSameJSON(previous.Command.Source.ValueString(), probe.Command.Source) {
			m.Command.Source = previous.Command.Source
		}
	case probe.Prometheus != nil:
		settings = probe.Prometheus.ProbeSettings
		m.Prometheus = &prometheusProbeModel{
			Endpoint: types.StringValue(probe.Prometheus.Endpoint), Query: textOrNull(probe.Prometheus.Query),
			QueryPath: textOrNull(probe.Prometheus.QueryPath), Comparator: newComparatorModel(probe.Prometheus.Comparator),
		}
	case probe.Kubernetes != nil:
		k := probe.Kubernetes
		settings = k.ProbeSettings
		m.Kubernetes = &kubernetesProbeModel{
			Group: textOrNull(k.Group), Version: types.StringValue(k.Version), Resource: types.StringValue(k.Resource),
			Namespace: textOrNull(k.Namespace), ResourceNames: textOrNull(k.ResourceNames), FieldSelector: textOrNull(k.FieldSelector),
			LabelSelector: textOrNull(k.LabelSelector), Operation: types.StringValue(k.Operation),
		}
	default:
		diags.AddError("Error reading Litmus Chaos Probe", "Litmus returned a probe of an unknown type: \""+string(probe.Type)+"\".")
		return diags
	}

	m.Timeout = types.StringValue(settings.Timeout)
	m.Interval = types.StringValue(settings.Interval)
	m.Attempts = numberOrNull(settings.Attempts)
	m.Retries = numberOrNull(settings.Retries)
	m.PollingInterval = textOrNull(settings.PollingInterval)
	m.InitialDelay = textOrNull(settings.InitialDelay)
	m.EvaluationTimeout = textOrNull(settings.EvaluationTimeout)
	m.StopOnFailure = types.BoolValue(settings.StopOnFailure)
	return diags
}

// checkSource warns about the parts of the source that Litmus ignores without an error.
func (m *probeResourceModel) checkSource(probe *litmus.Probe, diags *diag.Diagnostics) {
	if m.Command == nil || probe.Command == nil || isSameJSON(m.Command.Source.ValueString(), probe.Command.Source) {
		return
	}
	diags.AddAttributeWarning(path.Root("command").AtName("source"), "Litmus ignored part of the source",
		"Check the names of its fields, or Terraform will plan to change it every time. Litmus kept: "+probe.Command.Source)
}

func (m *comparatorModel) value() litmus.Comparator {
	return litmus.Comparator{Type: m.Type.ValueString(), Criteria: m.Criteria.ValueString(), Value: m.Value.ValueString()}
}

func newComparatorModel(c litmus.Comparator) *comparatorModel {
	return &comparatorModel{Type: types.StringValue(c.Type), Criteria: types.StringValue(c.Criteria), Value: types.StringValue(c.Value)}
}

// textOrNull is for optional attributes, which Litmus returns empty when they are not set.
func textOrNull(value string) types.String {
	if value == "" {
		return types.StringNull()
	}
	return types.StringValue(value)
}

func numberOrNull(value int) types.Int64 {
	if value == 0 {
		return types.Int64Null()
	}
	return types.Int64Value(int64(value))
}

// isSameJSON compares two JSON values without the empty ones, which Litmus drops.
func isSameJSON(a, b string) bool {
	if a == b {
		return true
	}
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(withoutEmpty(x), withoutEmpty(y))
}

// withoutEmpty returns nil for an empty value.
func withoutEmpty(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if v[key] = withoutEmpty(item); v[key] == nil {
				delete(v, key)
			}
		}
		if len(v) == 0 {
			return nil
		}
	case []any:
		if len(v) == 0 {
			return nil
		}
		for i := range v {
			v[i] = withoutEmpty(v[i])
		}
	case bool, float64, string:
		if reflect.ValueOf(v).IsZero() {
			return nil
		}
	}
	return value
}

type durationValidator struct{}

func (durationValidator) Description(context.Context) string {
	return "must be a duration with a unit, such as 500ms, 5s or 1m"
}

func (v durationValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v durationValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if duration, err := time.ParseDuration(req.ConfigValue.ValueString()); err != nil || duration < 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid duration", "It "+v.Description(ctx)+", got: "+req.ConfigValue.String())
	}
}

type jsonObjectValidator struct{}

func (jsonObjectValidator) Description(context.Context) string { return "must be a JSON object" }

func (v jsonObjectValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v jsonObjectValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(req.ConfigValue.ValueString()), &object); err != nil || object == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid JSON", "It "+v.Description(ctx)+".")
	}
}
