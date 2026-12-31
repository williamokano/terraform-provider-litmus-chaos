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

type environmentItem struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	Name        types.String `tfsdk:"name"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
	Tags        types.Set    `tfsdk:"tags"`
}

type environmentsModel struct {
	ProjectID    types.String      `tfsdk:"project_id"`
	NameRegex    types.String      `tfsdk:"name_regex"`
	Type         types.String      `tfsdk:"type"`
	Tags         types.Set         `tfsdk:"tags"`
	Environments []environmentItem `tfsdk:"environments"`
}

func environmentAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":          computedString("ID of the environment."),
		"project_id":  computedString("ID of the project."),
		"name":        computedString("Name of the environment."),
		"type":        computedString("Either `PROD` or `NON_PROD`."),
		"description": computedString("Description of the environment."),
		"tags":        computedTags("environment"),
	}
}

func environmentKey(e litmus.Environment) (name, id string) { return e.Name, e.ID }

// NewEnvironmentDataSource returns the data source that looks up an environment.
func NewEnvironmentDataSource() datasource.DataSource {
	attributes := environmentAttributes()
	attributes["project_id"] = requiredProjectID()
	attributes["id"] = lookupString("ID of the environment. Either this or `name` is needed.")
	attributes["name"] = lookupString("Name of the environment. It is an error if several have it.")
	return &dataSource[environmentItem]{
		name:       "environment",
		schema:     schema.Schema{Description: "Looks up an environment of a project by ID or name.", Attributes: attributes},
		validators: []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name"))},
		read: func(ctx context.Context, client *litmus.Client, model *environmentItem, diags *diag.Diagnostics) {
			environments, err := listEnvironments(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Environment", model.ProjectID.ValueString(), err, diags)
				return
			}
			environment, ok := selectOne("Environment", environments, environmentKey, func(e litmus.Environment) bool {
				return matchesString(model.ID, e.ID) && matchesString(model.Name, e.Name)
			}, diags)
			if ok {
				*model = newEnvironmentItem(ctx, model.ProjectID, environment, diags)
			}
		},
	}
}

// NewEnvironmentsDataSource returns the data source that lists environments.
func NewEnvironmentsDataSource() datasource.DataSource {
	return &dataSource[environmentsModel]{
		name: "environments",
		schema: schema.Schema{
			Description: "Lists the environments of a project that match every filter.",
			Attributes: map[string]schema.Attribute{
				"project_id": requiredProjectID(),
				"name_regex": filterRegex("name"),
				"type": filterString("Only the ones of this type, `PROD` or `NON_PROD`.",
					string(litmus.EnvironmentTypeProd), string(litmus.EnvironmentTypeNonProd)),
				"tags":         filterTags(),
				"environments": listOf("The environments.", environmentAttributes()),
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *environmentsModel, diags *diag.Diagnostics) {
			environments, err := listEnvironments(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Environments", model.ProjectID.ValueString(), err, diags)
				return
			}
			model.Environments = selectItems(environments, environmentKey, func(e litmus.Environment) bool {
				return matchesRegex(model.NameRegex, e.Name) && matchesString(model.Type, string(e.Type)) && matchesTags(model.Tags, e.Tags)
			}, func(e litmus.Environment) environmentItem { return newEnvironmentItem(ctx, model.ProjectID, e, diags) })
		},
	}
}

// listEnvironments asks for all of them at once, because Litmus only returns 15 otherwise.
func listEnvironments(ctx context.Context, client *litmus.Client, projectID string) ([]litmus.Environment, error) {
	list, err := client.ListEnvironments(ctx, projectID, litmus.ListEnvironmentsRequest{Pagination: &litmus.Pagination{Limit: math.MaxInt32}})
	if err != nil {
		return nil, err
	}
	if len(list.Environments) != list.Total {
		return nil, fmt.Errorf("only got %d of %d environments", len(list.Environments), list.Total)
	}
	return list.Environments, nil
}

func newEnvironmentItem(ctx context.Context, projectID types.String, e litmus.Environment, diags *diag.Diagnostics) environmentItem {
	tags, d := tagSet(ctx, e.Tags)
	diags.Append(d...)
	return environmentItem{
		ID: types.StringValue(e.ID), ProjectID: projectID, Name: types.StringValue(e.Name), Type: types.StringValue(string(e.Type)),
		Description: types.StringValue(e.Description), Tags: tags,
	}
}
