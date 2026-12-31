package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

type probeItem struct {
	ProjectID   types.String `tfsdk:"project_id"`
	Name        types.String `tfsdk:"name"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
	Tags        types.Set    `tfsdk:"tags"`
}

type probesModel struct {
	ProjectID types.String `tfsdk:"project_id"`
	NameRegex types.String `tfsdk:"name_regex"`
	Type      types.String `tfsdk:"type"`
	Tags      types.Set    `tfsdk:"tags"`
	Probes    []probeItem  `tfsdk:"probes"`
}

func probeAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"project_id":  computedString("ID of the project."),
		"name":        computedString("Name of the probe, which identifies it in the project."),
		"type":        computedString("One of `http`, `command`, `prometheus` and `kubernetes`, like the attributes of the resource."),
		"description": computedString("Description of the probe."),
		"tags":        computedTags("probe"),
	}
}

func probeKey(p litmus.Probe) (name, id string) { return p.Name, p.Name }

// probeType returns the name that the resource uses for the type of a probe.
func probeType(p litmus.Probe) string {
	switch p.Type {
	case litmus.ProbeTypeHTTP:
		return "http"
	case litmus.ProbeTypeCommand:
		return "command"
	case litmus.ProbeTypePrometheus:
		return "prometheus"
	case litmus.ProbeTypeKubernetes:
		return "kubernetes"
	}
	return string(p.Type)
}

// NewProbeDataSource returns the data source that looks up a probe.
func NewProbeDataSource() datasource.DataSource {
	attributes := probeAttributes()
	attributes["project_id"] = requiredProjectID()
	attributes["name"] = schema.StringAttribute{
		Description: "Name of the probe.", Required: true, Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
	}
	return &dataSource[probeItem]{
		name:   "probe",
		schema: schema.Schema{Description: "Looks up a probe of a project by name.", Attributes: attributes},
		read: func(ctx context.Context, client *litmus.Client, model *probeItem, diags *diag.Diagnostics) {
			probes, err := client.ListProbes(ctx, model.ProjectID.ValueString(), litmus.ListProbesRequest{Names: []string{model.Name.ValueString()}})
			if err != nil {
				addReadError(ctx, client, "Probe", model.ProjectID.ValueString(), err, diags)
				return
			}
			probe, ok := selectOne("Probe", probes, probeKey, func(p litmus.Probe) bool { return matchesString(model.Name, p.Name) }, diags)
			if ok {
				*model = newProbeItem(ctx, model.ProjectID, probe, diags)
			}
		},
	}
}

// NewProbesDataSource returns the data source that lists probes.
func NewProbesDataSource() datasource.DataSource {
	return &dataSource[probesModel]{
		name: "probes",
		schema: schema.Schema{
			Description: "Lists the probes of a project that match every filter.",
			Attributes: map[string]schema.Attribute{
				"project_id": requiredProjectID(),
				"name_regex": filterRegex("name"),
				"type": filterString("Only the ones of this type: `http`, `command`, `prometheus` or `kubernetes`.",
					"http", "command", "prometheus", "kubernetes"),
				"tags":   filterTags(),
				"probes": listOf("The probes.", probeAttributes()),
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *probesModel, diags *diag.Diagnostics) {
			probes, err := client.ListProbes(ctx, model.ProjectID.ValueString(), litmus.ListProbesRequest{})
			if err != nil {
				addReadError(ctx, client, "Probes", model.ProjectID.ValueString(), err, diags)
				return
			}
			model.Probes = selectItems(probes, probeKey, func(p litmus.Probe) bool {
				return matchesRegex(model.NameRegex, p.Name) && matchesString(model.Type, probeType(p)) && matchesTags(model.Tags, p.Tags)
			}, func(p litmus.Probe) probeItem { return newProbeItem(ctx, model.ProjectID, p, diags) })
		},
	}
}

func newProbeItem(ctx context.Context, projectID types.String, p litmus.Probe, diags *diag.Diagnostics) probeItem {
	tags, d := tagSet(ctx, p.Tags)
	diags.Append(d...)
	return probeItem{
		ProjectID: projectID, Name: types.StringValue(p.Name), Type: types.StringValue(probeType(p)),
		Description: types.StringValue(p.Description), Tags: tags,
	}
}
