package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
	ProjectID       types.String          `tfsdk:"project_id"`
	Name            types.String          `tfsdk:"name"`
	Description     types.String          `tfsdk:"description"`
	Tags            types.Set             `tfsdk:"tags"`
	Timeout         types.String          `tfsdk:"timeout"`
	Interval        types.String          `tfsdk:"interval"`
	Attempts        types.Int64           `tfsdk:"attempts"`
	PollingInterval types.String          `tfsdk:"polling_interval"`
	InitialDelay    types.String          `tfsdk:"initial_delay"`
	StopOnFailure   types.Bool            `tfsdk:"stop_on_failure"`
	HTTP            *httpProbeModel       `tfsdk:"http"`
	Command         *commandProbeModel    `tfsdk:"command"`
	Prometheus      *prometheusProbeModel `tfsdk:"prometheus"`
	Kubernetes      *kubernetesProbeModel `tfsdk:"kubernetes"`
}

type httpProbeModel struct {
	URL          types.String `tfsdk:"url"`
	Method       types.String `tfsdk:"method"`
	Criteria     types.String `tfsdk:"criteria"`
	ResponseCode types.String `tfsdk:"response_code"`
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
	Endpoint  types.String `tfsdk:"endpoint"`
	Query     types.String `tfsdk:"query"`
	QueryPath types.String `tfsdk:"query_path"`
	Criteria  types.String `tfsdk:"criteria"`
	Value     types.String `tfsdk:"value"`
}

type kubernetesProbeModel struct {
	Group         types.String `tfsdk:"group"`
	Version       types.String `tfsdk:"version"`
	Resource      types.String `tfsdk:"resource"`
	Namespace     types.String `tfsdk:"namespace"`
	FieldSelector types.String `tfsdk:"field_selector"`
	LabelSelector types.String `tfsdk:"label_selector"`
	Operation     types.String `tfsdk:"operation"`
}

// What the agent understands, with these exact letters. Litmus itself accepts anything.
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
	requiredDuration := func(description string, shortest time.Duration) schema.StringAttribute {
		return schema.StringAttribute{Description: description, Required: true, Validators: []validator.String{durationValidator{shortest}}}
	}
	const list = " `oneOf` and `between` take several, separated by commas without spaces, and the others cannot have commas. For example, `"
	numbers := "one of `" + strings.Join(numberCriteria, "`, `") + "`."
	comparator := schema.SingleNestedAttribute{
		Description: "What to compare the output with.",
		Required:    true,
		Attributes: map[string]schema.Attribute{
			"type": schema.StringAttribute{
				Description: "Type of the output: `string`, `int` or `float`.",
				Required:    true,
				Validators:  []validator.String{stringvalidator.OneOf("string", "int", "float")},
			},
			"criteria": schema.StringAttribute{
				Description: "For numbers, " + numbers + " For strings, one of `" + strings.Join(stringCriteria, "`, `") + "`.",
				Required:    true,
			},
			"value": schema.StringAttribute{Description: "Expected value." + list + "1,2` with `oneOf`.", Required: true},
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
			"It needs exactly one of `http`, `command`, `prometheus` and `kubernetes`. Changing which one creates a new probe. " +
			"The settings that Litmus accepts but does not pass to its agent are not supported.",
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
			"timeout":          requiredDuration("How long each check can take, such as `5s`.", time.Millisecond),
			"interval":         requiredDuration("Time between attempts, such as `2s`.", 0),
			"polling_interval": optionalDuration("Time between checks in the continuous modes, such as `1s`."),
			"initial_delay":    optionalDuration("Time to wait before the first check, such as `10s`. Only for `command` and `prometheus`."),
			"attempts": schema.Int64Attribute{
				Description: "How many times to try before the check fails.",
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
				"method": schema.StringAttribute{
					Description: "Only `GET`, the default. Litmus does not pass the body of a `POST` to its agent, so those always fail.",
					Optional:    true,
					Computed:    true,
					Default:     stringdefault.StaticString("GET"),
					Validators:  []validator.String{stringvalidator.OneOf("GET")},
				},
				"criteria": schema.StringAttribute{
					Description: "How to compare the status: " + numbers,
					Required:    true,
					Validators:  []validator.String{stringvalidator.OneOf(numberCriteria...)},
				},
				"response_code": schema.StringAttribute{
					Description: "Expected status, such as `200`." + list + "200,201` with `oneOf`.",
					Required:    true,
					Validators: []validator.String{stringvalidator.RegexMatches(
						regexp.MustCompile(`^\d{3}(,\d{3})*$`), "must be a status, or several separated by commas without spaces",
					)},
				},
			}, objectvalidator.ExactlyOneOf(
				path.MatchRoot("http"), path.MatchRoot("command"), path.MatchRoot("prometheus"), path.MatchRoot("kubernetes"),
			)),
			"command": kind("Checks the output of a shell command.", map[string]schema.Attribute{
				"command":    required("Command to run."),
				"comparator": comparator,
				"source": schema.StringAttribute{
					Description: "JSON object that describes the pod to run the command in, such as `jsonencode({ image = \"busybox\" })`. It needs an `image`. " +
						"Without it, the command runs in the pod of the fault.",
					Optional:   true,
					Validators: []validator.String{sourceValidator{}},
				},
			}),
			"prometheus": kind("Checks the result of a Prometheus query. It needs either `query` or `query_path`.", map[string]schema.Attribute{
				"endpoint": required("URL of Prometheus."),
				"query": schema.StringAttribute{
					Description: "Query to run. The agent runs it in a shell between double quotes, so use single quotes in it, such as " +
						"`up{job='api'}`. The shell also replaces `$1` and takes one of two backslashes: in a quoted string of Terraform, " +
						"write `\\\\$1` for `$1`.",
					Optional: true,
					Validators: []validator.String{
						stringvalidator.ExactlyOneOf(
							path.MatchRelative().AtParent().AtName("query"), path.MatchRelative().AtParent().AtName("query_path"),
						),
						stringvalidator.RegexMatches(regexp.MustCompile("^[^\"`]+$"), "must not be empty or have double quotes or backquotes, which the shell of the agent takes. Use single quotes"),
						shellVariableValidator{},
					},
				},
				"query_path": optional("File with the query, in the pod of the fault."),
				"criteria": schema.StringAttribute{
					Description: "How to compare the result, which is always a number: " + numbers,
					Required:    true,
					Validators:  []validator.String{stringvalidator.OneOf(numberCriteria...)},
				},
				"value": required("Expected value." + list + "0.5,1` with `between`."),
			}),
			"kubernetes": kind("Checks or deletes the Kubernetes resources that match the selectors.", map[string]schema.Attribute{
				"group":          optional("API group of the resource, such as `apps`. Leave it out for the core one."),
				"version":        required("API version of the resource, such as `v1`."),
				"resource":       required("Plural name of the kind of resource, such as `deployments`."),
				"namespace":      optional("Namespace of the resource."),
				"field_selector": optional("Field selector of the resources. `metadata.name=x` selects one by its name."),
				"label_selector": optional("Label selector of the resources."),
				"operation": schema.StringAttribute{
					Description: "One of `present`, `absent` and `delete`, which deletes every match and needs a selector. " +
						"It also needs `namespace`, except for resources without one.",
					Required:   true,
					Validators: []validator.String{stringvalidator.OneOf("present", "absent", "delete")},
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

	comparator := path.Root("command").AtName("comparator")
	kind, criteria := get(comparator.AtName("type")), get(comparator.AtName("criteria"))
	if isSet(kind) && isSet(criteria) {
		allowed := numberCriteria
		if kind.ValueString() == "string" {
			allowed = stringCriteria
		}
		if !slices.Contains(allowed, criteria.ValueString()) {
			resp.Diagnostics.AddAttributeError(comparator.AtName("criteria"), "Invalid criteria",
				"With the type \""+kind.ValueString()+"\" it has to be one of: "+strings.Join(allowed, ", ")+".")
		}
	}

	for _, expected := range []struct {
		parent path.Path
		kind   types.String
		value  string
	}{
		{comparator, kind, "value"},
		{path.Root("http"), types.StringValue("int"), "response_code"},
		{path.Root("prometheus"), types.StringValue("float"), "value"},
	} {
		criteria, value := get(expected.parent.AtName("criteria")), get(expected.parent.AtName(expected.value))
		if !isSet(expected.kind) || !isSet(criteria) || !isSet(value) {
			continue
		}
		if err := checkExpected(expected.kind.ValueString(), criteria.ValueString(), value.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(expected.parent.AtName(expected.value), "Invalid "+expected.value, "It "+err.Error()+".")
		}
	}

	kubernetes := path.Root("kubernetes")
	if get(kubernetes.AtName("operation")).ValueString() == "delete" &&
		get(kubernetes.AtName("field_selector")).IsNull() && get(kubernetes.AtName("label_selector")).IsNull() {
		resp.Diagnostics.AddAttributeError(kubernetes.AtName("operation"), "Missing selector",
			"Without `field_selector` or `label_selector`, it would delete every resource of that kind.")
	}

	if isSet(get(path.Root("initial_delay"))) {
		for _, name := range []string{"http", "kubernetes"} {
			var block types.Object
			resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), &block)...)
			if !block.IsNull() && !block.IsUnknown() {
				resp.Diagnostics.AddAttributeError(path.Root("initial_delay"), "Unexpected initial_delay",
					"Litmus does not pass it to the agent with `"+name+"`.")
			}
		}
	}
}

// checkExpected refuses the values that the agent does not understand. It splits them all by
// commas, whatever the criteria, and takes what it cannot read for zero or an empty text. Some
// probes would then always pass.
func checkExpected(kind, criteria, value string) error {
	values := strings.Split(value, ",")
	switch {
	case criteria == "oneOf" && len(values) < 2:
		return errors.New("needs at least two values separated by commas with oneOf")
	case criteria == "between" && len(values) != 2:
		return errors.New("needs two values separated by a comma with between")
	case criteria != "oneOf" && criteria != "between" && len(values) > 1:
		return errors.New("cannot have commas with " + criteria)
	}
	switch criteria {
	case "contains", "matches", "notMatches":
		if value == "" {
			return errors.New("cannot be empty with " + criteria)
		}
		if _, err := regexp.Compile(value); err != nil && criteria != "contains" {
			return errors.New("has to be a valid regular expression: " + err.Error())
		}
	}
	for _, v := range values {
		var err error
		switch kind {
		case "int":
			_, err = strconv.Atoi(v)
		case "float":
			_, err = strconv.ParseFloat(v, 64)
		}
		if err != nil {
			return fmt.Errorf("has to be of type %s, without spaces, and %q is not", kind, v)
		}
	}
	return nil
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
	if plan.Command != nil {
		probe, err := r.find(ctx, plan)
		if err == nil && probe != nil {
			plan.checkSource(probe, &resp.Diagnostics)
		} else if err != nil {
			resp.Diagnostics.AddAttributeWarning(path.Root("command").AtName("source"), "Could not check the source",
				"The probe was updated, but Litmus may have ignored part of its source: "+err.Error())
		}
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
		Timeout:         m.Timeout.ValueString(),
		Interval:        m.Interval.ValueString(),
		Attempts:        int(m.Attempts.ValueInt64()),
		PollingInterval: m.PollingInterval.ValueString(),
		InitialDelay:    m.InitialDelay.ValueString(),
		StopOnFailure:   m.StopOnFailure.ValueBool(),
	}
	switch {
	case m.HTTP != nil:
		spec.HTTP = &litmus.HTTPProbe{ProbeSettings: settings, URL: m.HTTP.URL.ValueString(), Method: litmus.HTTPMethod{
			Get: &litmus.HTTPGet{Criteria: m.HTTP.Criteria.ValueString(), ResponseCode: m.HTTP.ResponseCode.ValueString()},
		}}
	case m.Command != nil:
		spec.Command = &litmus.CommandProbe{
			ProbeSettings: settings, Command: m.Command.Command.ValueString(),
			Comparator: m.Command.Comparator.value(), Source: m.Command.Source.ValueString(),
		}
	case m.Prometheus != nil:
		spec.Prometheus = &litmus.PrometheusProbe{
			ProbeSettings: settings, Endpoint: m.Prometheus.Endpoint.ValueString(), Query: m.Prometheus.Query.ValueString(),
			QueryPath: m.Prometheus.QueryPath.ValueString(),
			// The agent ignores the type.
			Comparator: litmus.Comparator{Type: "float", Criteria: m.Prometheus.Criteria.ValueString(), Value: m.Prometheus.Value.ValueString()},
		}
	case m.Kubernetes != nil:
		k := m.Kubernetes
		spec.Kubernetes = &litmus.KubernetesProbe{
			ProbeSettings: settings, Group: k.Group.ValueString(), Version: k.Version.ValueString(), Resource: k.Resource.ValueString(),
			Namespace: k.Namespace.ValueString(), FieldSelector: k.FieldSelector.ValueString(),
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
		m.HTTP = &httpProbeModel{URL: types.StringValue(probe.HTTP.URL)}
		if get := probe.HTTP.Method.Get; get != nil {
			m.HTTP.Method = types.StringValue("GET")
			m.HTTP.Criteria, m.HTTP.ResponseCode = types.StringValue(get.Criteria), types.StringValue(get.ResponseCode)
		} else if post := probe.HTTP.Method.Post; post != nil {
			m.HTTP.Method = types.StringValue("POST") // the next plan changes it
			m.HTTP.Criteria, m.HTTP.ResponseCode = types.StringValue(post.Criteria), types.StringValue(post.ResponseCode)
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
			QueryPath: textOrNull(probe.Prometheus.QueryPath), Criteria: types.StringValue(probe.Prometheus.Comparator.Criteria),
			Value: types.StringValue(probe.Prometheus.Comparator.Value),
		}
	case probe.Kubernetes != nil:
		k := probe.Kubernetes
		settings = k.ProbeSettings
		m.Kubernetes = &kubernetesProbeModel{
			Group: textOrNull(k.Group), Version: types.StringValue(k.Version), Resource: types.StringValue(k.Resource),
			Namespace: textOrNull(k.Namespace), FieldSelector: textOrNull(k.FieldSelector),
			LabelSelector: textOrNull(k.LabelSelector), Operation: types.StringValue(k.Operation),
		}
	default:
		diags.AddError("Error reading Litmus Chaos Probe", "Litmus returned a probe of an unknown type: \""+string(probe.Type)+"\".")
		return diags
	}

	// Litmus has these, but the agent does not get them, or does not use them.
	var ignored []string
	if probe.HTTP != nil && probe.HTTP.InsecureSkipVerify {
		ignored = append(ignored, "skipping TLS verification")
	}
	if probe.Kubernetes != nil && probe.Kubernetes.ResourceNames != "" {
		ignored = append(ignored, "the names of the resources")
	}
	if settings.EvaluationTimeout != "" {
		ignored = append(ignored, "the evaluation timeout")
	}
	if settings.Attempts != 0 && settings.Retries != 0 {
		ignored = append(ignored, "the retries")
	}
	if len(ignored) > 0 {
		diags.AddWarning("The Litmus Chaos Probe has settings without effect",
			"The probe \""+probe.Name+"\" sets "+strings.Join(ignored, ", ")+", which the agent of Litmus ignores. "+
				"Terraform does not manage them, and removes them the next time it updates the probe.")
	}

	m.Timeout = types.StringValue(settings.Timeout)
	m.Interval = types.StringValue(settings.Interval)
	m.Attempts = numberOrNull(cmp.Or(settings.Attempts, settings.Retries)) // as the agent does
	m.PollingInterval = textOrNull(settings.PollingInterval)
	m.InitialDelay = textOrNull(settings.InitialDelay)
	m.StopOnFailure = types.BoolValue(settings.StopOnFailure)
	return diags
}

// checkSource warns about the parts of the source that Litmus ignores without an error. It
// does not show values, which can be secrets.
func (m *probeResourceModel) checkSource(probe *litmus.Probe, diags *diag.Diagnostics) {
	if m.Command == nil || probe.Command == nil || isSameJSON(m.Command.Source.ValueString(), probe.Command.Source) {
		return
	}
	var sent, kept map[string]any
	_ = json.Unmarshal([]byte(m.Command.Source.ValueString()), &sent) // validated
	_ = json.Unmarshal([]byte(probe.Command.Source), &kept)
	var fields []string
	for name, value := range sent {
		if !reflect.DeepEqual(withoutEmpty(value), withoutEmpty(kept[name])) {
			fields = append(fields, name)
		}
	}
	slices.Sort(fields)
	diags.AddAttributeWarning(path.Root("command").AtName("source"), "Litmus ignored part of the source",
		"It did not keep all of: "+strings.Join(fields, ", ")+". Check the names of the fields, or Terraform will plan to change it every time.")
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

type durationValidator struct{ min time.Duration }

func (v durationValidator) Description(context.Context) string {
	return "must be a duration of at least " + v.min.String() + " with a unit, such as 500ms, 5s or 1m"
}

func (v durationValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v durationValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if duration, err := time.ParseDuration(req.ConfigValue.ValueString()); err != nil || duration < v.min {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid duration", "It "+v.Description(ctx)+", got: "+req.ConfigValue.String())
	}
}

type sourceValidator struct{}

func (sourceValidator) Description(context.Context) string {
	return "must be a JSON object with an image"
}

func (v sourceValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v sourceValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var source struct {
		Image string `json:"image"`
	}
	if json.Unmarshal([]byte(req.ConfigValue.ValueString()), &source) != nil || source.Image == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid source", "It "+v.Description(ctx)+".")
	}
}

// shellVariable matches what a shell replaces between double quotes.
var shellVariable = regexp.MustCompile(`(^|[^\\])(\\\\)*\$[\w{(\[@*#?$!-]`)

type shellVariableValidator struct{}

func (shellVariableValidator) Description(context.Context) string {
	return "must not have $ before a name or number, which the shell of the agent replaces. In a quoted string of Terraform, write \\\\$ instead"
}

func (v shellVariableValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v shellVariableValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if shellVariable.MatchString(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid query", "It "+v.Description(ctx)+".")
	}
}
