package provider

import (
	"context"
	"fmt"
	"math"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

type experimentItem struct {
	ID               types.String `tfsdk:"id"`
	ProjectID        types.String `tfsdk:"project_id"`
	InfrastructureID types.String `tfsdk:"infrastructure_id"`
	Name             types.String `tfsdk:"name"`
	Description      types.String `tfsdk:"description"`
	Tags             types.Set    `tfsdk:"tags"`
	Schedule         types.String `tfsdk:"schedule"`
}

type experimentsModel struct {
	ProjectID        types.String     `tfsdk:"project_id"`
	InfrastructureID types.String     `tfsdk:"infrastructure_id"`
	NameRegex        types.String     `tfsdk:"name_regex"`
	Scheduled        types.Bool       `tfsdk:"scheduled"`
	Tags             types.Set        `tfsdk:"tags"`
	Experiments      []experimentItem `tfsdk:"experiments"`
}

func experimentAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":                computedString("ID of the experiment."),
		"project_id":        computedString("ID of the project."),
		"infrastructure_id": computedString("ID of the infrastructure that runs it."),
		"name":              computedString("Name of the experiment."),
		"description":       computedString("Description of the experiment."),
		"tags":              computedTags("experiment"),
		"schedule":          computedString("Cron expression of its schedule. Null when it has none."),
	}
}

func experimentKey(e litmus.Experiment) (name, id string) { return e.Name, e.ID }

// NewExperimentDataSource returns the data source that looks up an experiment.
func NewExperimentDataSource() datasource.DataSource {
	attributes := experimentAttributes()
	attributes["project_id"] = requiredProjectID()
	attributes["id"] = lookupString("ID of the experiment. Either this or `name` is needed.")
	attributes["name"] = lookupString("Name of the experiment.")
	return &dataSource[experimentItem]{
		name:       "experiment",
		schema:     schema.Schema{Description: "Looks up an experiment of a project by ID or name.", Attributes: attributes},
		validators: []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name"))},
		read: func(ctx context.Context, client *litmus.Client, model *experimentItem, diags *diag.Diagnostics) {
			experiments, err := listExperiments(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Experiment", model.ProjectID.ValueString(), err, diags)
				return
			}
			experiment, ok := selectOne("Experiment", experiments, experimentKey, func(e litmus.Experiment) bool {
				return matchesString(model.ID, e.ID) && matchesString(model.Name, e.Name)
			}, diags)
			if ok {
				*model = newExperimentItem(ctx, model.ProjectID, experiment, diags)
			}
		},
	}
}

// NewExperimentsDataSource returns the data source that lists experiments.
func NewExperimentsDataSource() datasource.DataSource {
	return &dataSource[experimentsModel]{
		name: "experiments",
		schema: schema.Schema{
			Description: "Lists the experiments of a project that match every filter.",
			Attributes: map[string]schema.Attribute{
				"project_id":        requiredProjectID(),
				"infrastructure_id": filterString("Only the ones of the infrastructure with this ID."),
				"name_regex":        filterRegex("name"),
				"scheduled":         filterBool("Only the ones with a schedule, even if it is paused, or with `false`, without one."),
				"tags":              filterTags(),
				"experiments":       listOf("The experiments.", experimentAttributes()),
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *experimentsModel, diags *diag.Diagnostics) {
			experiments, err := listExperiments(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Experiments", model.ProjectID.ValueString(), err, diags)
				return
			}
			model.Experiments = selectItems(experiments, experimentKey, func(e litmus.Experiment) bool {
				return matchesString(model.InfrastructureID, e.Infrastructure.ID) && matchesRegex(model.NameRegex, e.Name) &&
					matchesBool(model.Scheduled, e.Schedule != "") && matchesTags(model.Tags, e.Tags)
			}, func(e litmus.Experiment) experimentItem { return newExperimentItem(ctx, model.ProjectID, e, diags) })
		},
	}
}

// listExperiments asks for all of them at once, because Litmus only returns 15 otherwise.
func listExperiments(ctx context.Context, client *litmus.Client, projectID string) ([]litmus.Experiment, error) {
	list, err := client.ListExperiments(ctx, projectID, litmus.ListExperimentsRequest{Pagination: &litmus.Pagination{Limit: math.MaxInt32}})
	if err != nil {
		return nil, err
	}
	if len(list.Experiments) != list.Total {
		return nil, fmt.Errorf("only got %d of %d experiments", len(list.Experiments), list.Total)
	}
	return list.Experiments, nil
}

func newExperimentItem(ctx context.Context, projectID types.String, e litmus.Experiment, diags *diag.Diagnostics) experimentItem {
	tags, d := tagSet(ctx, e.Tags)
	diags.Append(d...)
	return experimentItem{
		ID: types.StringValue(e.ID), ProjectID: projectID, InfrastructureID: types.StringValue(e.Infrastructure.ID), Name: types.StringValue(e.Name),
		Description: types.StringValue(e.Description), Tags: tags, Schedule: textOrNull(e.Schedule),
	}
}
