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

type userItem struct {
	ID       types.String `tfsdk:"id"`
	Username types.String `tfsdk:"username"`
	Role     types.String `tfsdk:"role"`
	Name     types.String `tfsdk:"name"`
	Email    types.String `tfsdk:"email"`
	Active   types.Bool   `tfsdk:"active"`
}

type usersModel struct {
	UsernameRegex types.String `tfsdk:"username_regex"`
	Role          types.String `tfsdk:"role"`
	Active        types.Bool   `tfsdk:"active"`
	Users         []userItem   `tfsdk:"users"`
}

func userAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":       computedString("ID of the user."),
		"username": computedString("Username."),
		"role":     computedString("Role of the user in the control plane: `admin` or `user`."),
		"name":     computedString("Display name of the user."),
		"email":    computedString("Email of the user. Null when the user has none."),
		"active":   computedBool("Whether the user can log in, which deactivated ones cannot."),
	}
}

// NewUserDataSource returns the data source that looks up a user.
func NewUserDataSource() datasource.DataSource {
	attributes := userAttributes()
	attributes["id"] = lookupString("ID of the user. Either this or `username` is needed.")
	attributes["username"] = lookupString("Username to look up.")
	return &dataSource[userItem]{
		name: "user",
		schema: schema.Schema{
			Description: "Looks up a user by username or ID. Admins can look up anyone; other users, only themselves.",
			Attributes:  attributes,
		},
		validators: []datasource.ConfigValidator{datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("username"))},
		read: func(ctx context.Context, client *litmus.Client, model *userItem, diags *diag.Diagnostics) {
			var user *litmus.User
			var err error
			what := "username " + model.Username.ValueString()
			if id := model.ID.ValueString(); id != "" {
				what = "ID " + id
				user, err = client.GetUser(ctx, id)
			} else {
				user, err = client.FindUserByUsername(ctx, model.Username.ValueString())
			}
			if err != nil {
				diags.AddError("Error reading Litmus Chaos User", "Could not read Litmus Chaos User with "+what+": "+err.Error())
				return
			}
			*model = newUserItem(*user)
		},
	}
}

// NewUsersDataSource returns the data source that lists users.
func NewUsersDataSource() datasource.DataSource {
	return &dataSource[usersModel]{
		name: "users",
		schema: schema.Schema{
			Description: "Lists the users of the control plane that match every filter, including the deactivated ones. Only admins can.",
			Attributes: map[string]schema.Attribute{
				"username_regex": filterRegex("username"),
				"role":           filterString("Only the ones with this role, `admin` or `user`.", string(litmus.RoleAdmin), string(litmus.RoleUser)),
				"active":         filterBool("Only the ones who can log in, or with `false`, only the deactivated ones."),
				"users": schema.ListNestedAttribute{
					Description: "The users, sorted by username.", Computed: true,
					NestedObject: schema.NestedAttributeObject{Attributes: userAttributes()},
				},
			},
		},
		read: func(ctx context.Context, client *litmus.Client, model *usersModel, diags *diag.Diagnostics) {
			users, err := client.ListUsers(ctx)
			if err != nil {
				diags.AddError("Error reading Litmus Chaos Users", "Could not list the users: "+err.Error())
				return
			}
			model.Users = selectItems(users, func(u litmus.User) (name, id string) { return u.Username, u.ID }, func(u litmus.User) bool {
				return matchesRegex(model.UsernameRegex, u.Username) && matchesString(model.Role, string(u.Role)) && matchesBool(model.Active, isActive(&u))
			}, newUserItem)
		},
	}
}

func newUserItem(u litmus.User) userItem {
	return userItem{
		ID: types.StringValue(u.ID), Username: types.StringValue(u.Username), Role: types.StringValue(string(u.Role)),
		Name: types.StringValue(u.Name), Email: textOrNull(u.Email), Active: types.BoolValue(isActive(&u)),
	}
}
