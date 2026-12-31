package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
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
)

var (
	_ resource.Resource                = &experimentResource{}
	_ resource.ResourceWithConfigure   = &experimentResource{}
	_ resource.ResourceWithModifyPlan  = &experimentResource{}
	_ resource.ResourceWithImportState = &experimentResource{}
)

// How long to wait for the agent, which may have just been installed.
var (
	agentTimeout  = 5 * time.Minute
	agentInterval = 2 * time.Second
)

type experimentResource struct {
	client *litmus.Client
}

type experimentResourceModel struct {
	ID               types.String `tfsdk:"id"`
	ProjectID        types.String `tfsdk:"project_id"`
	InfrastructureID types.String `tfsdk:"infrastructure_id"`
	Name             types.String `tfsdk:"name"`
	Description      types.String `tfsdk:"description"`
	Tags             types.Set    `tfsdk:"tags"`
	Manifest         types.String `tfsdk:"manifest"`
	Schedule         types.String `tfsdk:"schedule"`
	ScheduleEnabled  types.Bool   `tfsdk:"schedule_enabled"`
}

// NewExperimentResource returns the resource that manages experiments.
func NewExperimentResource() resource.Resource {
	return &experimentResource{}
}

func (r *experimentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *experimentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_experiment"
}

func (r *experimentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a chaos experiment. Terraform saves it, but never runs it: run it from Litmus, or give it a schedule and enable it. " +
			"Litmus only saves experiments while the agent of the infrastructure is connected, so creating and changing them waits up to " +
			"5 minutes for it. After deleting an experiment with a schedule, Litmus leaves its `CronWorkflow` in the cluster, paused. Deleting one whose schedule is enabled needs the agent too, to pause it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the experiment.", Computed: true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				Description: "ID of the project. Changing it creates a new experiment.", Required: true,
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"infrastructure_id": schema.StringAttribute{
				Description: "ID of the infrastructure that runs it. Changing it creates a new experiment if there is a schedule.", Required: true,
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"name": schema.StringAttribute{
				Description: "Name of the experiment, which is `metadata.name` in the manifest. It is unique in the project.", Computed: true,
			},
			"description": schema.StringAttribute{
				Description: "Description of the experiment.", Optional: true, Computed: true, Default: stringdefault.StaticString(""),
			},
			"tags": schema.SetAttribute{
				Description: "Tags of the experiment.", ElementType: types.StringType, Optional: true, Computed: true,
				Default:    setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
				Validators: []validator.Set{setvalidator.NoNullValues()},
			},
			"manifest": schema.StringAttribute{
				Description: "Argo `Workflow`, or `CronWorkflow` for a schedule, in YAML or JSON. Its namespace has to be the one of the agent. " +
					"Each fault is a `ChaosEngine` in the first artifact of a template, which refers to existing probes in the annotation " +
					"`probeRef`. The label `weight` of the template is how much the fault counts for the resiliency score, `10` by default. " +
					"With a schedule, changing the kind, name or namespace creates a new experiment.",
				Required:   true,
				Validators: []validator.String{manifestValidator{}},
			},
			"schedule": schema.StringAttribute{
				Description: "Cron expression in the manifest. Null for a `Workflow`.", Computed: true,
			},
			"schedule_enabled": schema.BoolAttribute{
				Description: "Whether the schedule runs the experiment. It needs a `CronWorkflow`. False by default. A running schedule keeps its " +
					"copy of the probes: later changes to them only reach it when the experiment changes too.",
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
			},
		},
	}
}

// ModifyPlan fills in what comes from the manifest, and tells whether a change needs a new
// experiment.
func (r *experimentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan experimentResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state *experimentResourceModel
	if !req.State.Raw.IsNull() {
		state = &experimentResourceModel{}
		resp.Diagnostics.Append(req.State.Get(ctx, state)...)
	}
	if plan.Manifest.IsUnknown() {
		plan.Name, plan.Schedule = types.StringUnknown(), types.StringUnknown()
		if state != nil && !state.Schedule.IsNull() && !plan.InfrastructureID.Equal(state.InfrastructureID) {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root("infrastructure_id"))
		}
		resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
		return
	}
	if state != nil {
		fromLitmus, diags := req.Private.GetKey(ctx, manifestFromLitmus)
		resp.Diagnostics.Append(diags...)
		if isSameManifest(state.Manifest.ValueString(), plan.Manifest.ValueString(), string(fromLitmus) == "true") {
			plan.Manifest = state.Manifest
		}
	}
	manifest, err := parseManifest(plan.Manifest.ValueString())
	if err != nil {
		return // the validator reported it
	}
	plan.setFrom(manifest)
	if plan.ScheduleEnabled.ValueBool() && !manifest.isScheduled() {
		resp.Diagnostics.AddAttributeError(path.Root("schedule_enabled"), "No schedule to enable",
			"Only a CronWorkflow has a schedule, and the manifest is a Workflow.")
	}
	if state != nil {
		resp.RequiresReplace = append(resp.RequiresReplace, needsNew(*state, plan)...)
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// needsNew returns the attributes whose change needs a new experiment. After changing them,
// Litmus would lose sight of the previous schedule in the cluster, which would run forever.
// Deleting the experiment pauses it.
func needsNew(state, plan experimentResourceModel) path.Paths {
	before, errBefore := parseManifest(state.Manifest.ValueString())
	after, errAfter := parseManifest(plan.Manifest.ValueString())
	if errBefore != nil || errAfter != nil || !before.isScheduled() && !after.isScheduled() {
		return nil
	}
	var changed path.Paths
	if before.target() != after.target() {
		changed = append(changed, path.Root("manifest"))
	}
	if !plan.InfrastructureID.Equal(state.InfrastructureID) {
		changed = append(changed, path.Root("infrastructure_id"))
	}
	return changed
}

// Keys of the private state. The manifest in the state is the one of the configuration, so
// changes in Litmus are found by comparing with what Litmus had after saving it.
const (
	savedManifest      = "manifest"
	manifestFromLitmus = "manifest_from_litmus" // whether the one in the state is from Litmus
	// Litmus saves whether the schedule is enabled before it tells the agent. This is true
	// from then until the agent has certainly received it.
	scheduleUnconfirmed = "schedule_unconfirmed"
)

type privateState interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

func (r *experimentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan experimentResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	spec, ok := r.prepare(ctx, &plan, &resp.Diagnostics)
	if !ok {
		return
	}

	id, err := r.client.CreateExperiment(ctx, plan.ProjectID.ValueString(), spec)
	if err != nil {
		detail := "Could not create the experiment: " + err.Error()
		if strings.Contains(err.Error(), "should be unique") {
			detail += "\n\nIf that experiment is yours, for example because a previous apply was interrupted, use `terraform import`."
		}
		resp.Diagnostics.AddError("Error creating Litmus Chaos Experiment", detail)
		return
	}
	plan.ID = types.StringValue(id)
	r.finish(ctx, plan, false, resp.Private, func(m experimentResourceModel) diag.Diagnostics { return resp.State.Set(ctx, &m) }, &resp.Diagnostics)
}

func (r *experimentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state experimentResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	experiment, err := r.find(ctx, state)
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos Experiment", "Could not read the experiment: "+err.Error())
		return
	}
	if experiment == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	manifest, enabled, err := readManifest(experiment.Manifest)
	if err != nil {
		resp.Diagnostics.AddError("Error reading Litmus Chaos Experiment", "Litmus has a manifest that is not valid: "+err.Error())
		return
	}

	saved, diags := req.Private.GetKey(ctx, savedManifest)
	resp.Diagnostics.Append(diags...)
	if !isSavedManifest(saved, manifest) {
		state.Manifest = types.StringValue(manifest)
		resp.Diagnostics.Append(remember(ctx, resp.Private, manifest, true)...)
	}
	state.ScheduleEnabled = types.BoolValue(enabled)
	pending, diags := req.Private.GetKey(ctx, scheduleUnconfirmed)
	resp.Diagnostics.Append(diags...)
	if string(pending) == "true" {
		state.ScheduleEnabled = types.BoolNull() // so that the next plan sends it again
	}
	state.InfrastructureID = types.StringValue(experiment.Infrastructure.ID)
	state.Name = types.StringValue(experiment.Name)
	state.Schedule = textOrNull(experiment.Schedule)
	state.Description = types.StringValue(experiment.Description)
	tags, diags := tagSet(ctx, experiment.Tags)
	resp.Diagnostics.Append(diags...)
	state.Tags = tags
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *experimentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state experimentResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only possible when the manifest was not known while planning.
	if len(needsNew(state, plan)) > 0 {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Experiment",
			"The manifest turned out to need a new experiment, which was not known when planning. Run Terraform again to replace it.")
		return
	}
	spec, ok := r.prepare(ctx, &plan, &resp.Diagnostics)
	if !ok {
		return
	}

	// This pauses the schedule, and can fail after Litmus has saved that.
	resp.Diagnostics.Append(setFlag(ctx, resp.Private, scheduleUnconfirmed, !plan.Schedule.IsNull())...)
	if err := r.client.UpdateExperiment(ctx, plan.ProjectID.ValueString(), plan.ID.ValueString(), spec); err != nil {
		resp.Diagnostics.AddError("Error updating Litmus Chaos Experiment", "Could not update the experiment: "+err.Error())
		return
	}
	fromLitmus, diags := req.Private.GetKey(ctx, manifestFromLitmus)
	resp.Diagnostics.Append(diags...)
	kept := string(fromLitmus) == "true" && plan.Manifest.Equal(state.Manifest)
	r.finish(ctx, plan, kept, resp.Private, func(m experimentResourceModel) diag.Diagnostics { return resp.State.Set(ctx, &m) }, &resp.Diagnostics)
}

func (r *experimentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state experimentResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.pauseForever(ctx, state, resp.Private, &resp.Diagnostics); err != nil {
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Experiment",
			"The experiment was not deleted, because its schedule may keep running it in the cluster: "+err.Error()+
				"\n\nTry again when that is solved. If the cluster does not exist anymore, or after deleting the CronWorkflow \""+
				state.Name.ValueString()+"\" from it, delete the experiment in Litmus and run Terraform again.")
		return
	}
	if err := r.client.DeleteExperiment(ctx, state.ProjectID.ValueString(), state.ID.ValueString()); err != nil {
		if experiment, findErr := r.find(ctx, state); findErr == nil && experiment == nil {
			return
		}
		resp.Diagnostics.AddError("Error deleting Litmus Chaos Experiment", "Could not delete the experiment: "+err.Error())
	}
}

// pauseForever makes sure that the schedule of an experiment does not run anymore, because
// nothing can pause it after deleting the experiment.
func (r *experimentResource) pauseForever(ctx context.Context, state experimentResourceModel, private privateState, diags *diag.Diagnostics) error {
	experiment, err := r.find(ctx, state)
	if err != nil || experiment == nil || experiment.Schedule == "" {
		return err
	}
	_, enabled, err := readManifest(experiment.Manifest)
	if err != nil {
		return err
	}
	if !enabled && state.ScheduleEnabled.Equal(types.BoolValue(false)) {
		return nil
	}
	projectID, infrastructureID := state.ProjectID.ValueString(), experiment.Infrastructure.ID
	if _, err := r.client.GetInfrastructure(ctx, projectID, infrastructureID); errors.Is(err, litmus.ErrNotFound) {
		diags.AddWarning("The schedule may still be running", "The infrastructure of the experiment was deleted, so Litmus cannot pause the CronWorkflow \""+
			experiment.Name+"\". If it is still in the cluster, delete it there, or it will keep running the experiment.")
		return nil
	}
	if _, err := r.waitForAgent(ctx, projectID, infrastructureID, true); err != nil {
		return err
	}

	// Litmus saves the pause before it tells the agent, so trying again has to repeat it.
	diags.Append(setFlag(ctx, private, scheduleUnconfirmed, true)...)
	if err := r.client.SetExperimentScheduleEnabled(ctx, projectID, state.ID.ValueString(), false); err != nil {
		// That fails if a probe of the experiment was deleted, and saving it does not.
		if saveErr := r.savePaused(ctx, state, experiment); saveErr != nil {
			return errors.Join(err, saveErr)
		}
	}
	return r.askAgent(ctx, infrastructureID)
}

func (r *experimentResource) savePaused(ctx context.Context, state experimentResourceModel, experiment *litmus.Experiment) error {
	manifest, err := parseManifest(experiment.Manifest)
	if err != nil {
		return err
	}
	at[map[string]any](manifest, "spec")["suspend"] = true
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	return r.client.UpdateExperiment(ctx, state.ProjectID.ValueString(), state.ID.ValueString(), litmus.ExperimentSpec{
		InfrastructureID: experiment.Infrastructure.ID, Description: experiment.Description, Tags: experiment.Tags, Manifest: string(raw),
	})
}

// ImportState takes the IDs of the project and the experiment, separated by a slash.
func (r *experimentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, id, _ := strings.Cut(req.ID, "/")
	if projectID == "" || id == "" {
		resp.Diagnostics.AddError("Invalid ID to import a Litmus Chaos Experiment", "Expected \"project_id/experiment_id\", got \""+req.ID+"\".")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// find returns an experiment, or nil if it certainly does not exist, or its project does not.
func (r *experimentResource) find(ctx context.Context, m experimentResourceModel) (*litmus.Experiment, error) {
	experiment, err := r.client.GetExperiment(ctx, m.ProjectID.ValueString(), m.ID.ValueString())
	// ErrNotFound can also mean that something else is missing.
	if err != nil && (strings.Contains(err.Error(), "no matching experiments") || isProjectGone(ctx, r.client, m.ProjectID.ValueString())) {
		return nil, nil
	}
	return experiment, err
}

// prepare checks what Litmus does not, waits for the agent and returns the request.
func (r *experimentResource) prepare(ctx context.Context, plan *experimentResourceModel, diags *diag.Diagnostics) (spec litmus.ExperimentSpec, ok bool) {
	if diags.HasError() {
		return spec, false
	}
	manifest, err := parseManifest(plan.Manifest.ValueString())
	var probes []string
	if err == nil {
		probes, err = manifest.check()
	}
	if err != nil {
		diags.AddAttributeError(path.Root("manifest"), "Invalid manifest", "Litmus could not use this manifest: "+err.Error()+".")
		return spec, false
	}
	plan.setFrom(manifest)
	if plan.ScheduleEnabled.ValueBool() && !manifest.isScheduled() {
		diags.AddAttributeError(path.Root("schedule_enabled"), "No schedule to enable", "Only a CronWorkflow has a schedule, and the manifest is a Workflow.")
		return spec, false
	}
	if err := r.checkProbes(ctx, plan.ProjectID.ValueString(), probes); err != nil {
		diags.AddAttributeError(path.Root("manifest"), "Error saving Litmus Chaos Experiment", err.Error())
		return spec, false
	}
	infrastructure, err := r.waitForAgent(ctx, plan.ProjectID.ValueString(), plan.InfrastructureID.ValueString(), manifest.isScheduled())
	if err != nil {
		diags.AddAttributeError(path.Root("infrastructure_id"), "Error saving Litmus Chaos Experiment", err.Error())
		return spec, false
	}
	if want, got := cmp.Or(infrastructure.Namespace, "litmus"), manifest.namespace(); got != want {
		diags.AddAttributeError(path.Root("manifest"), "Error saving Litmus Chaos Experiment",
			fmt.Sprintf("The namespace of the manifest is %q, and the agent only runs experiments in its own, %q.", got, want))
		return spec, false
	}

	spec = litmus.ExperimentSpec{InfrastructureID: plan.InfrastructureID.ValueString(), Description: plan.Description.ValueString()}
	diags.Append(plan.Tags.ElementsAs(ctx, &spec.Tags, false)...)
	if spec.Manifest, err = manifest.request(); err != nil {
		diags.AddAttributeError(path.Root("manifest"), "Invalid manifest", err.Error())
	}
	return spec, !diags.HasError()
}

// checkProbes looks for the probes of the faults. Litmus only does when it runs them.
func (r *experimentResource) checkProbes(ctx context.Context, projectID string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	probes, err := r.client.ListProbes(ctx, projectID, litmus.ListProbesRequest{Names: names})
	if err != nil {
		return fmt.Errorf("could not check the probes of the manifest: %w", err)
	}
	exists := map[string]bool{}
	for _, probe := range probes {
		exists[probe.Name] = true
	}
	for _, name := range names {
		if !exists[name] {
			return fmt.Errorf("the project has no probe %q, which the manifest uses. If Terraform manages it, use its name attribute "+
				"in the manifest or depends_on, so that it is created before", name)
		}
	}
	return nil
}

// waitForAgent returns the infrastructure when its agent is connected. Litmus may believe
// that it is for a while after losing it. With confirm, the agent has to answer.
func (r *experimentResource) waitForAgent(ctx context.Context, projectID, id string, confirm bool) (*litmus.Infrastructure, error) {
	for start := time.Now(); ; {
		infrastructure, err := r.client.GetInfrastructure(ctx, projectID, id)
		if err != nil {
			return nil, fmt.Errorf("could not check the infrastructure: %w", err)
		}
		connected := infrastructure.IsActive
		if connected && confirm {
			if err := r.askAgent(ctx, id); errors.Is(err, litmus.ErrNotConnected) ||
				errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil { // only the question timed out
				connected = false
			} else if err != nil {
				return nil, err
			}
		}
		if connected {
			return infrastructure, nil
		}
		if time.Since(start) >= agentTimeout {
			return nil, fmt.Errorf("the agent of the infrastructure %q did not connect in %s, and Litmus needs it for this. "+
				"Apply the manifest of the infrastructure to the cluster, and look at the logs of the deployment subscriber", infrastructure.Name, agentTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(agentInterval):
		}
	}
}

// askAgent fails unless the agent answers. It answers in order, so by then it has done
// everything that Litmus sent before.
func (r *experimentResource) askAgent(ctx context.Context, infrastructureID string) error {
	if _, err := r.client.ListNamespaces(ctx, infrastructureID); err != nil {
		return fmt.Errorf("could not confirm that the agent is connected: %w", err)
	}
	return nil
}

// setSchedule starts or pauses the schedule in the cluster.
func (r *experimentResource) setSchedule(ctx context.Context, m experimentResourceModel, enabled bool) error {
	projectID, id := m.ProjectID.ValueString(), m.ID.ValueString()
	// This only creates a schedule that is not in the cluster, still paused.
	if enabled {
		if _, err := r.client.RunExperiment(ctx, projectID, id); err != nil {
			return err
		}
	}
	// This only changes one that is. When pausing, it can be one that was left behind.
	if err := r.client.SetExperimentScheduleEnabled(ctx, projectID, id, enabled); err != nil {
		return err
	}
	return r.askAgent(ctx, m.InfrastructureID.ValueString())
}

// finish saves the state of an experiment that Litmus has just saved, and starts or pauses
// its schedule. The state is saved before, in case that fails.
func (r *experimentResource) finish(
	ctx context.Context, plan experimentResourceModel, fromLitmus bool, private privateState,
	save func(experimentResourceModel) diag.Diagnostics, diags *diag.Diagnostics,
) {
	scheduled := !plan.Schedule.IsNull()
	unconfirmed := plan
	if scheduled {
		unconfirmed.ScheduleEnabled = types.BoolNull()
	}
	diags.Append(save(unconfirmed)...)
	diags.Append(setFlag(ctx, private, scheduleUnconfirmed, scheduled)...)

	experiment, err := r.client.GetExperiment(ctx, plan.ProjectID.ValueString(), plan.ID.ValueString())
	var manifest string
	if err == nil {
		manifest, _, err = readManifest(experiment.Manifest)
	}
	if err != nil {
		diags.AddError("Error reading Litmus Chaos Experiment", "The experiment was saved, but could not be read: "+err.Error())
		return
	}
	diags.Append(remember(ctx, private, manifest, fromLitmus)...)
	if ignored := ignoredFields(plan.Manifest.ValueString(), experiment.Manifest); len(ignored) > 0 {
		diags.AddAttributeWarning(path.Root("manifest"), "Litmus ignored a part of the manifest",
			"It does not know these fields, which may be misspelled or in the wrong place: "+strings.Join(ignored, ", ")+".")
	}

	if !scheduled {
		return
	}
	if err := r.setSchedule(ctx, plan, plan.ScheduleEnabled.ValueBool()); err != nil {
		diags.AddError("Error scheduling Litmus Chaos Experiment",
			"The experiment was saved, but its schedule may not be as configured in the cluster. Run Terraform again to fix it: "+err.Error())
		return
	}
	diags.Append(setFlag(ctx, private, scheduleUnconfirmed, false)...)
	diags.Append(save(plan)...)
}

// remember keeps the manifest that Litmus has.
func remember(ctx context.Context, private privateState, manifest string, fromLitmus bool) diag.Diagnostics {
	raw, err := json.Marshal(manifest)
	if err != nil {
		return diag.Diagnostics{diag.NewErrorDiagnostic("Error saving the manifest", err.Error())}
	}
	diags := private.SetKey(ctx, savedManifest, raw)
	diags.Append(setFlag(ctx, private, manifestFromLitmus, fromLitmus)...)
	return diags
}

func setFlag(ctx context.Context, private privateState, key string, value bool) diag.Diagnostics {
	return private.SetKey(ctx, key, []byte(strconv.FormatBool(value)))
}

func isSavedManifest(saved []byte, manifest string) bool {
	var text string
	return json.Unmarshal(saved, &text) == nil && text == manifest
}

func (m *experimentResourceModel) setFrom(manifest experimentManifest) {
	m.Name, m.Schedule = types.StringValue(manifest.name()), types.StringNull()
	if manifest.isScheduled() {
		m.Schedule = types.StringValue(manifest.schedule())
	}
}
