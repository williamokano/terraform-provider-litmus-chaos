package provider

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

// dataSource is a data source with the model M. All of them read the configuration, ask
// Litmus and fill the model, so they only differ in these fields.
type dataSource[M any] struct {
	name       string
	schema     schema.Schema
	validators []datasource.ConfigValidator
	read       func(ctx context.Context, client *litmus.Client, model *M, diags *diag.Diagnostics)
	client     *litmus.Client
}

func (d *dataSource[M]) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *dataSource[M]) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.name
}

func (d *dataSource[M]) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = d.schema
}

func (d *dataSource[M]) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return d.validators
}

func (d *dataSource[M]) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var model M
	resp.Diagnostics.Append(req.Config.Get(ctx, &model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d.read(ctx, d.client, &model, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// The attributes that several data sources have.

func computedString(description string) schema.StringAttribute {
	return schema.StringAttribute{Description: description, Computed: true}
}

func computedBool(description string) schema.BoolAttribute {
	return schema.BoolAttribute{Description: description, Computed: true}
}

func computedTags(what string) schema.SetAttribute {
	return schema.SetAttribute{Description: "Tags of the " + what + ".", ElementType: types.StringType, Computed: true}
}

// lookupString is an attribute to look up one item by, which is filled in when another is used.
func lookupString(description string) schema.StringAttribute {
	return schema.StringAttribute{
		Description: description, Optional: true, Computed: true, Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
	}
}

func filterString(description string, allowed ...string) schema.StringAttribute {
	attribute := schema.StringAttribute{
		Description: description, Optional: true, Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
	}
	if len(allowed) > 0 {
		attribute.Validators = []validator.String{stringvalidator.OneOf(allowed...)}
	}
	return attribute
}

func filterBool(description string) schema.BoolAttribute {
	return schema.BoolAttribute{Description: description, Optional: true}
}

func filterRegex(what string) schema.StringAttribute {
	return schema.StringAttribute{
		Description: "Only the ones whose " + what + " matches this regular expression. It is case-sensitive unless it starts with `(?i)`, and " +
			"matches any part unless it has `^` and `$`.",
		Optional:   true,
		Validators: []validator.String{regexValidator{}},
	}
}

func filterTags() schema.SetAttribute {
	return schema.SetAttribute{
		Description: "Only the ones that have all of these tags.", ElementType: types.StringType, Optional: true,
		Validators: []validator.Set{setvalidator.NoNullValues()},
	}
}

func requiredProjectID() schema.StringAttribute {
	return schema.StringAttribute{
		Description: "ID of the project.", Required: true, Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
	}
}

func listOf(description string, attributes map[string]schema.Attribute) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Description: description + " Sorted by name.", Computed: true, NestedObject: schema.NestedAttributeObject{Attributes: attributes},
	}
}

type regexValidator struct{}

func (regexValidator) Description(context.Context) string { return "must be a regular expression" }

func (v regexValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v regexValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if _, err := regexp.Compile(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid regular expression", "It "+v.Description(ctx)+": "+err.Error())
	}
}

// The filters. One that is not set matches everything.

func matchesRegex(filter types.String, value string) bool {
	matched, err := regexp.MatchString(filter.ValueString(), value)
	return filter.IsNull() || err == nil && matched // validated
}

func matchesString(filter types.String, value string) bool {
	return filter.IsNull() || filter.ValueString() == value
}

func matchesBool(filter types.Bool, value bool) bool {
	return filter.IsNull() || filter.ValueBool() == value
}

func matchesTags(filter types.Set, tags []string) bool {
	for _, element := range filter.Elements() {
		if tag, ok := element.(types.String); !ok || !slices.Contains(tags, tag.ValueString()) {
			return false
		}
	}
	return true
}

// selectItems returns the models of the items that match, sorted by name, because the order
// of Litmus changes when they are updated. It is never nil, which would be null.
func selectItems[T, M any](items []T, key func(T) (name, id string), match func(T) bool, convert func(T) M) []M {
	items = slices.Clone(items)
	slices.SortFunc(items, func(a, b T) int {
		aName, aID := key(a)
		bName, bID := key(b)
		return cmp.Or(cmp.Compare(aName, bName), cmp.Compare(aID, bID))
	})
	models := []M{}
	for _, item := range items {
		if match(item) {
			models = append(models, convert(item))
		}
	}
	return models
}

// selectOne returns the only item that matches. Otherwise, it adds an error.
func selectOne[T any](what string, items []T, key func(T) (name, id string), match func(T) bool, diags *diag.Diagnostics) (T, bool) {
	var found T
	var ids []string
	for _, item := range items {
		if match(item) {
			found = item
			_, id := key(item)
			ids = append(ids, id)
		}
	}
	switch len(ids) {
	case 1:
		return found, true
	case 0:
		diags.AddError("Litmus Chaos "+what+" not found", "None matches the configuration, or the account cannot see it.")
	default:
		slices.Sort(ids)
		diags.AddError("Several Litmus Chaos "+what+"s found",
			fmt.Sprintf("%d of them have that name. Use one of these IDs instead: %s.", len(ids), strings.Join(ids, ", ")))
	}
	return found, false
}

// allPages calls list with every page until it has the total number of items.
func allPages[T any](list func(page litmus.Pagination) (items []T, total int, err error)) ([]T, error) {
	const limit = 50 // the most that Litmus accepts for projects
	var all []T
	for page := 0; ; page++ {
		items, total, err := list(litmus.Pagination{Page: page, Limit: limit})
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) == 0 || len(all) >= total {
			return all, nil
		}
	}
}

// addReadError explains why something of a project could not be read.
func addReadError(ctx context.Context, client *litmus.Client, what, projectID string, err error, diags *diag.Diagnostics) {
	detail := "Could not read it: " + err.Error()
	if isProjectGone(ctx, client, projectID) {
		detail = "There is no project with ID \"" + projectID + "\"."
	}
	diags.AddError("Error reading Litmus Chaos "+what, detail)
}
