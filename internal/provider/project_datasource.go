package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

type projectItem struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Tags        types.Set    `tfsdk:"tags"`
}

type projectsModel struct {
	NameRegex   types.String  `tfsdk:"name_regex"`
	Tags        types.Set     `tfsdk:"tags"`
	CreatedByMe types.Bool    `tfsdk:"created_by_me"`
	Projects    []projectItem `tfsdk:"projects"`
}

func projectAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":          computedString("ID of the project."),
		"name":        computedString("Name of the project."),
		"description": computedString("Description of the project."),
		"tags":        computedTags("project"),
	}
}

func projectKey(p litmus.Project) (name, id string) { return p.Name, p.ID }

// NewProjectDataSource returns the data source that looks up a project.
func NewProjectDataSource() datasource.DataSource {
	attributes := projectAttributes()
	attributes["id"] = lookupString("ID of the project. Either this or `name` is needed.")
	attributes["name"] = lookupString("Name of the project. It only finds the projects that the account is a member of, even for admins.")
	return &dataSource[projectItem]{
		name:       "project",
		schema:     schema.Schema{Description: "Looks up a project by ID or name.", Attributes: attributes},
		validators: []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name"))},
		read: func(ctx context.Context, client *litmus.Client, model *projectItem, diags *diag.Diagnostics) {
			if id := model.ID.ValueString(); id != "" {
				project, err := client.GetProject(ctx, id)
				if err != nil {
					addReadError(ctx, client, "Project", id, err, diags)
					return
				}
				*model = newProjectItem(ctx, *project, diags)
				return
			}
			projects, err := listProjects(ctx, client, litmus.ListProjectsRequest{})
			if err != nil {
				diags.AddError("Error reading Litmus Chaos Project", "Could not list the projects: "+err.Error())
				return
			}
			project, ok := selectOne("Project", projects, projectKey, func(p litmus.Project) bool { return p.Name == model.Name.ValueString() }, diags)
			if ok {
				*model = newProjectItem(ctx, project, diags)
			}
		},
	}
}

// NewProjectsDataSource returns the data source that lists projects.
func NewProjectsDataSource() datasource.DataSource {
	return &dataSource[projectsModel]{
		name: "projects",
		schema: schema.Schema{
			Description: "Lists the projects that the account is a member of, even for admins, and that match every filter.",
			Attributes: map[string]schema.Attribute{
				"name_regex":    filterRegex("name"),
				"tags":          filterTags(),
				"created_by_me": filterBool("Only the projects that the account created, or with `false`, that others created."),
				"projects":      listOf("The projects.", projectAttributes()),
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *projectsModel, diags *diag.Diagnostics) {
			projects, err := listProjects(ctx, client, litmus.ListProjectsRequest{CreatedByMe: model.CreatedByMe.ValueBoolPointer()})
			if err != nil {
				diags.AddError("Error reading Litmus Chaos Projects", "Could not list the projects: "+err.Error())
				return
			}
			model.Projects = selectItems(projects, projectKey, func(p litmus.Project) bool {
				return matchesRegex(model.NameRegex, p.Name) && matchesTags(model.Tags, p.Tags)
			}, func(p litmus.Project) projectItem { return newProjectItem(ctx, p, diags) })
		},
	}
}

func listProjects(ctx context.Context, client *litmus.Client, request litmus.ListProjectsRequest) ([]litmus.Project, error) {
	return allPages(func(page litmus.Pagination) ([]litmus.Project, int, error) {
		request.Pagination, request.SortBy, request.Ascending = &page, litmus.ProjectSortByName, true
		list, err := client.ListProjects(ctx, request)
		if err != nil {
			return nil, 0, err
		}
		return list.Projects, list.Total, nil
	})
}

func newProjectItem(ctx context.Context, p litmus.Project, diags *diag.Diagnostics) projectItem {
	tags, d := tagSet(ctx, p.Tags)
	diags.Append(d...)
	return projectItem{ID: types.StringValue(p.ID), Name: types.StringValue(p.Name), Description: types.StringValue(p.Description), Tags: tags}
}
