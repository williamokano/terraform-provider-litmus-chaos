package provider

import (
	"cmp"
	"context"
	"errors"
	"fmt"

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
	attributes["name"] = lookupString("Name of the project. It only finds the projects that the account is a member of, even for admins. Projects with a deactivated owner are only found by ID.")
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
			Description: "Lists the projects that the account is a member of, even for admins, and that match every filter. " +
				"Litmus leaves out projects with a deactivated owner.",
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

// listProjects returns every project that the account can list. An incomplete list is an
// error, because it would look like the missing projects were deleted.
func listProjects(ctx context.Context, client *litmus.Client, request litmus.ListProjectsRequest) ([]litmus.Project, error) {
	// Projects that are created or deleted meanwhile move the others between pages.
	for range 3 {
		projects, complete, err := listProjectPages(ctx, client, request)
		if err != nil {
			return nil, err
		}
		if !complete {
			continue
		}
		if len(projects) == 0 {
			// Litmus also says that there are none when its database fails. Asking for a
			// project that cannot exist tells whether the database answers.
			if _, err := client.GetProjectRole(ctx, "none"); !errors.Is(err, litmus.ErrNotFound) {
				return nil, fmt.Errorf("the list is empty, but Litmus may have failed to read it: %w", cmp.Or(err, errors.New("unexpected answer")))
			}
		}
		return projects, nil
	}
	return nil, errors.New("the list was incomplete three times, because Litmus failed to read a part of it or the projects kept changing: try again")
}

// listProjectPages reads every page, and reports whether they fit together.
func listProjectPages(ctx context.Context, client *litmus.Client, request litmus.ListProjectsRequest) ([]litmus.Project, bool, error) {
	var projects []litmus.Project
	seen := map[string]bool{}
	total := 0
	request.SortBy, request.Ascending = litmus.ProjectSortByName, true
	for page := 0; ; page++ {
		request.Pagination = &litmus.Pagination{Page: page, Limit: 50} // the most that Litmus accepts
		list, err := client.ListProjects(ctx, request)
		if err != nil {
			return nil, false, err
		}
		for _, project := range list.Projects {
			if seen[project.ID] {
				return nil, false, nil
			}
			seen[project.ID] = true
		}
		projects = append(projects, list.Projects...)
		if page == 0 {
			total = list.Total
		}
		switch {
		case list.Total != total:
			return nil, false, nil
		case len(projects) == total:
			return projects, true, nil
		case len(list.Projects) == 0:
			return nil, false, nil
		}
	}
}

func newProjectItem(ctx context.Context, p litmus.Project, diags *diag.Diagnostics) projectItem {
	tags, d := tagSet(ctx, p.Tags)
	diags.Append(d...)
	return projectItem{ID: types.StringValue(p.ID), Name: types.StringValue(p.Name), Description: types.StringValue(p.Description), Tags: tags}
}
