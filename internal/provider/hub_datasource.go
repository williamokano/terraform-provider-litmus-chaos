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

type hubItem struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	Name        types.String `tfsdk:"name"`
	URL         types.String `tfsdk:"url"`
	Branch      types.String `tfsdk:"branch"`
	Description types.String `tfsdk:"description"`
	Tags        types.Set    `tfsdk:"tags"`
	AuthType    types.String `tfsdk:"auth_type"`
	Default     types.Bool   `tfsdk:"default"`
	Available   types.Bool   `tfsdk:"available"`
	Faults      types.Int64  `tfsdk:"faults"`
	Experiments types.Int64  `tfsdk:"experiments"`
}

type hubsModel struct {
	ProjectID types.String `tfsdk:"project_id"`
	NameRegex types.String `tfsdk:"name_regex"`
	Tags      types.Set    `tfsdk:"tags"`
	Available types.Bool   `tfsdk:"available"`
	Default   types.Bool   `tfsdk:"default"`
	Hubs      []hubItem    `tfsdk:"hubs"`
}

func hubAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":          computedString("ID of the hub."),
		"project_id":  computedString("ID of the project."),
		"name":        computedString("Name of the hub."),
		"url":         computedString("URL of the git repository or zip file."),
		"branch":      computedString("Branch of the repository. Null for zip files."),
		"description": computedString("Description of the hub."),
		"tags":        computedTags("hub"),
		"auth_type":   computedString("How Litmus logs in to the repository: `NONE`, `BASIC`, `TOKEN` or `SSH`."),
		"default":     computedBool("Whether it is the hub that comes with Litmus."),
		"available":   computedBool("Whether Litmus has a copy of the repository. Always `false` for zip files, even when they work."),
		"faults":      schema.Int64Attribute{Description: "How many faults it has. Also 0 when Litmus cannot read them.", Computed: true},
		"experiments": schema.Int64Attribute{Description: "How many experiments it has. Also 0 when Litmus cannot read them.", Computed: true},
	}
}

func hubKey(h litmus.Hub) (name, id string) { return h.Name, h.ID }

// NewHubDataSource returns the data source that looks up a hub.
func NewHubDataSource() datasource.DataSource {
	attributes := hubAttributes()
	attributes["project_id"] = requiredProjectID()
	attributes["id"] = lookupString("ID of the hub. Either this or `name` is needed.")
	attributes["name"] = lookupString("Name of the hub. The default one is `Litmus ChaosHub`.")
	return &dataSource[hubItem]{
		name:       "hub",
		schema:     schema.Schema{Description: "Looks up a hub of a project by ID or name, even the default one.", Attributes: attributes},
		validators: []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name"))},
		read: func(ctx context.Context, client *litmus.Client, model *hubItem, diags *diag.Diagnostics) {
			hubs, err := listHubs(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Hub", model.ProjectID.ValueString(), err, diags)
				return
			}
			hub, ok := selectOne("Hub", hubs, hubKey, func(h litmus.Hub) bool {
				return matchesString(model.ID, h.ID) && matchesString(model.Name, h.Name)
			}, diags)
			if ok {
				*model = newHubItem(ctx, model.ProjectID, hub, diags)
			}
		},
	}
}

// NewHubsDataSource returns the data source that lists hubs.
func NewHubsDataSource() datasource.DataSource {
	return &dataSource[hubsModel]{
		name: "hubs",
		schema: schema.Schema{
			Description: "Lists the hubs of a project that match every filter, with the default one.",
			Attributes: map[string]schema.Attribute{
				"project_id": requiredProjectID(),
				"name_regex": filterRegex("name"),
				"tags":       filterTags(),
				"available":  filterBool("Only the ones whose repository Litmus has a copy of, or with `false`, has not."),
				"default":    filterBool("Only the hub that comes with Litmus, or with `false`, only the others."),
				"hubs":       listOf("The hubs.", hubAttributes()),
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *hubsModel, diags *diag.Diagnostics) {
			hubs, err := listHubs(ctx, client, model.ProjectID.ValueString())
			if err != nil {
				addReadError(ctx, client, "Hubs", model.ProjectID.ValueString(), err, diags)
				return
			}
			model.Hubs = selectItems(hubs, hubKey, func(h litmus.Hub) bool {
				return matchesRegex(model.NameRegex, h.Name) && matchesTags(model.Tags, h.Tags) &&
					matchesBool(model.Available, h.IsAvailable) && matchesBool(model.Default, h.IsDefault)
			}, func(h litmus.Hub) hubItem { return newHubItem(ctx, model.ProjectID, h, diags) })
		},
	}
}

// listHubs checks the project first, because Litmus lists the default hub even for projects
// that do not exist.
func listHubs(ctx context.Context, client *litmus.Client, projectID string) ([]litmus.Hub, error) {
	if _, err := client.GetProjectRole(ctx, projectID); err != nil {
		return nil, err
	}
	return client.ListHubs(ctx, projectID, litmus.ListHubsRequest{})
}

func newHubItem(ctx context.Context, projectID types.String, h litmus.Hub, diags *diag.Diagnostics) hubItem {
	tags, d := tagSet(ctx, h.Tags)
	diags.Append(d...)
	return hubItem{
		ID: types.StringValue(h.ID), ProjectID: projectID, Name: types.StringValue(h.Name), URL: types.StringValue(h.URL),
		Branch: textOrNull(h.Branch), Description: types.StringValue(h.Description), Tags: tags,
		AuthType: types.StringValue(string(cmp.Or(h.AuthType, litmus.GitAuthTypeNone))), // the default hub has none
		Default:  types.BoolValue(h.IsDefault), Available: types.BoolValue(h.IsAvailable),
		Faults: types.Int64Value(int64(h.Faults)), Experiments: types.Int64Value(int64(h.Experiments)),
	}
}
