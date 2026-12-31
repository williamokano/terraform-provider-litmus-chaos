package provider

import (
	"cmp"
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

type infrastructureItem struct {
	ID             types.String `tfsdk:"id"`
	ProjectID      types.String `tfsdk:"project_id"`
	EnvironmentID  types.String `tfsdk:"environment_id"`
	Name           types.String `tfsdk:"name"`
	Description    types.String `tfsdk:"description"`
	Tags           types.Set    `tfsdk:"tags"`
	PlatformName   types.String `tfsdk:"platform_name"`
	Scope          types.String `tfsdk:"scope"`
	Namespace      types.String `tfsdk:"namespace"`
	ServiceAccount types.String `tfsdk:"service_account"`
	Active         types.Bool   `tfsdk:"active"`
	AgentVersion   types.String `tfsdk:"agent_version"`
}

type infrastructuresModel struct {
	ProjectID       types.String         `tfsdk:"project_id"`
	EnvironmentID   types.String         `tfsdk:"environment_id"`
	NameRegex       types.String         `tfsdk:"name_regex"`
	Scope           types.String         `tfsdk:"scope"`
	PlatformName    types.String         `tfsdk:"platform_name"`
	Active          types.Bool           `tfsdk:"active"`
	Tags            types.Set            `tfsdk:"tags"`
	Infrastructures []infrastructureItem `tfsdk:"infrastructures"`
}

func infrastructureAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":              computedString("ID of the infrastructure."),
		"project_id":      computedString("ID of the project."),
		"environment_id":  computedString("ID of its environment."),
		"name":            computedString("Name of the infrastructure."),
		"description":     computedString("Description of the infrastructure."),
		"tags":            computedTags("infrastructure"),
		"platform_name":   computedString("Where the cluster runs."),
		"scope":           computedString("What the agent can reach: `cluster` or `namespace`."),
		"namespace":       computedString("Namespace of the agent."),
		"service_account": computedString("Service account of the agent."),
		"active":          computedBool("Whether the agent is connected."),
		"agent_version":   computedString("Version of the agent. Null until it connects for the first time."),
	}
}

func infrastructureKey(i litmus.Infrastructure) (name, id string) { return i.Name, i.ID }

// NewInfrastructureDataSource returns the data source that looks up an infrastructure.
func NewInfrastructureDataSource() datasource.DataSource {
	attributes := infrastructureAttributes()
	attributes["project_id"] = requiredProjectID()
	attributes["id"] = lookupString("ID of the infrastructure. Either this or `name` is needed.")
	attributes["name"] = lookupString("Name of the infrastructure. It is an error if several have it.")
	return &dataSource[infrastructureItem]{
		name: "infrastructure",
		schema: schema.Schema{
			Description: "Looks up an infrastructure of a project by ID or name. It has no credentials: to get the manifest of one that Terraform does not manage, import it.",
			Attributes:  attributes,
		},
		validators: []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name"))},
		read: func(ctx context.Context, client *litmus.Client, model *infrastructureItem, diags *diag.Diagnostics) {
			list, err := client.ListInfrastructures(ctx, model.ProjectID.ValueString(), litmus.ListInfrastructuresRequest{})
			if err != nil {
				addReadError(ctx, client, "Infrastructure", model.ProjectID.ValueString(), err, diags)
				return
			}
			infrastructure, ok := selectOne("Infrastructure", list.Infrastructures, infrastructureKey, func(i litmus.Infrastructure) bool {
				return matchesString(model.ID, i.ID) && matchesString(model.Name, i.Name)
			}, diags)
			if ok {
				*model = newInfrastructureItem(ctx, model.ProjectID, infrastructure, diags)
			}
		},
	}
}

// NewInfrastructuresDataSource returns the data source that lists infrastructures.
func NewInfrastructuresDataSource() datasource.DataSource {
	return &dataSource[infrastructuresModel]{
		name: "infrastructures",
		schema: schema.Schema{
			Description: "Lists the infrastructures of a project that match every filter.",
			Attributes: map[string]schema.Attribute{
				"project_id":     requiredProjectID(),
				"environment_id": filterString("Only the ones in the environment with this ID."),
				"name_regex":     filterRegex("name"),
				"scope": filterString("Only the ones with this scope, `cluster` or `namespace`.",
					string(litmus.InfrastructureScopeCluster), string(litmus.InfrastructureScopeNamespace)),
				"platform_name":   filterString("Only the ones on this platform, such as `AWS`."),
				"active":          filterBool("Only the ones whose agent is connected, or with `false`, is not."),
				"tags":            filterTags(),
				"infrastructures": listOf("The infrastructures.", infrastructureAttributes()),
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *infrastructuresModel, diags *diag.Diagnostics) {
			list, err := client.ListInfrastructures(ctx, model.ProjectID.ValueString(), litmus.ListInfrastructuresRequest{})
			if err != nil {
				addReadError(ctx, client, "Infrastructures", model.ProjectID.ValueString(), err, diags)
				return
			}
			model.Infrastructures = selectItems(list.Infrastructures, infrastructureKey, func(i litmus.Infrastructure) bool {
				return matchesString(model.EnvironmentID, i.EnvironmentID) && matchesRegex(model.NameRegex, i.Name) &&
					matchesString(model.Scope, string(i.Scope)) && matchesString(model.PlatformName, i.PlatformName) &&
					matchesBool(model.Active, i.IsActive) && matchesTags(model.Tags, i.Tags)
			}, func(i litmus.Infrastructure) infrastructureItem {
				return newInfrastructureItem(ctx, model.ProjectID, i, diags)
			})
		},
	}
}

func newInfrastructureItem(ctx context.Context, projectID types.String, i litmus.Infrastructure, diags *diag.Diagnostics) infrastructureItem {
	tags, d := tagSet(ctx, i.Tags)
	diags.Append(d...)
	text := types.StringValue
	return infrastructureItem{
		ID: text(i.ID), ProjectID: projectID, EnvironmentID: text(i.EnvironmentID), Name: text(i.Name), Description: text(i.Description), Tags: tags,
		PlatformName: text(i.PlatformName), Scope: text(string(i.Scope)),
		// Litmus uses these when they are empty.
		Namespace: text(cmp.Or(i.Namespace, "litmus")), ServiceAccount: text(cmp.Or(i.ServiceAccount, "litmus")),
		Active: types.BoolValue(i.IsActive), AgentVersion: textOrNull(i.Version),
	}
}
