package genresource

import (
	"context"
	"fmt"
	"iter"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/list"
	listschema "github.com/hashicorp/terraform-plugin-framework/list/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/netskopeoss/terraform-provider-netskopebwan/internal/bwanclient"
	"github.com/netskopeoss/terraform-provider-netskopebwan/internal/tfschema"
)

// A list resource answers `terraform query` (Terraform 1.14 and later): given a
// `list` block naming a resource type, it finds the objects of that type that
// already exist, and Terraform writes an import block — and, asked to, the
// configuration — for each. It is how a tenant built by hand comes under
// Terraform without its objects' ids being looked up one by one.
//
// Every resource whose collection the API serves has one, under the resource's
// own type name, which is how Terraform pairs them. Like the resource it is
// derived rather than written: the collection is Definition.List, which tfgen
// works out from the read path, and each object it finds is mapped into state
// by the resource's own model, exactly as the read after an import maps it.
//
// What a `list` block can say is what narrows that collection: the parent it
// lives under, for an object nested in another; `filter`, where the API filters
// the collection; and operating_tenant_id, undocumented here as everywhere, to
// list another tenant's objects.

// NewListResource returns the factory the provider registers for def's list
// resource. It is only called for a definition with a List operation.
func NewListResource(def Definition) func() list.ListResource {
	return func() list.ListResource {
		return &genericListResource{resource: &genericResource{def: def}}
	}
}

var (
	_ list.ListResource              = (*genericListResource)(nil)
	_ list.ListResourceWithConfigure = (*genericListResource)(nil)
)

// genericListResource lists the objects of one resource type. It holds the
// resource it lists for, whose model, identity and gate it uses: an object
// found by listing has to come out exactly as one found by import.
type genericListResource struct {
	resource *genericResource
}

func (l *genericListResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	l.resource.Metadata(ctx, req, resp)
}

func (l *genericListResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	l.resource.Configure(ctx, req, resp)
}

func (l *genericListResource) ListResourceConfigSchema(ctx context.Context, _ list.ListResourceSchemaRequest, resp *list.ListResourceSchemaResponse) {
	l.resource.prepare(ctx)

	resp.Schema = l.configSchema()
}

// configSchema is what a `list` block's `config` takes.
func (l *genericListResource) configSchema() listschema.Schema {
	def := l.resource.def
	attributes := map[string]listschema.Attribute{}

	for _, name := range parentPlaceholders(def.List.Path) {
		text := descriptionOf(l.resource.schema.Attributes[name])

		attributes[name] = listschema.StringAttribute{
			Required:            true,
			Description:         text,
			MarkdownDescription: text,
		}
	}

	if def.ListFilter {
		const text = "Filter narrowing the objects listed, in the API's filter syntax, e.g. `name: corporate`."

		attributes[filterAttribute] = listschema.StringAttribute{
			Optional:            true,
			Description:         text,
			MarkdownDescription: text,
		}
	}

	attributes[OperatingTenantAttribute] = listschema.StringAttribute{
		Optional:            true,
		Description:         operatingTenantDescription,
		MarkdownDescription: operatingTenantDescription,
	}

	text := fmt.Sprintf(
		"Finds the %s objects that already exist, so `terraform query` can write an import block — "+
			"and, with `-generate-config-out`, the configuration — for each.",
		strings.ReplaceAll(def.Name, "_", " "),
	)

	return listschema.Schema{Attributes: attributes, Description: text, MarkdownDescription: text}
}

// List walks the collection a page at a time and stops as soon as Terraform has
// as many results as it asked for, so a query with a limit reads no more of a
// large collection than it needs.
func (l *genericListResource) List(ctx context.Context, req list.ListRequest, stream *list.ListResultsStream) {
	r := l.resource
	r.prepare(ctx)

	var diags diag.Diagnostics

	if !r.ready(&diags) {
		stream.Results = list.ListResultsStreamDiagnostics(diags)

		return
	}

	config := req.Config.Raw

	requestPath, err := resolvePath(r.def.List.Path, config)
	if err != nil {
		diags.AddError("Incomplete configuration", fmt.Sprintf("Cannot build the request path for %s: %s.", r.def.Name, err))
		stream.Results = list.ListResultsStreamDiagnostics(diags)

		return
	}

	query := url.Values{}

	if r.def.ListFilter {
		filter, err := optionalString(config, filterAttribute)
		if err != nil {
			diags.AddError("Invalid configuration", fmt.Sprintf("Cannot read the filter for %s: %s.", r.def.Name, err))
			stream.Results = list.ListResultsStreamDiagnostics(diags)

			return
		}

		if filter != "" {
			query.Set(filterAttribute, filter)
		}
	}

	client, clientDiags := r.meta.clientFor(config)
	diags.Append(clientDiags...)

	if diags.HasError() {
		stream.Results = list.ListResultsStreamDiagnostics(diags)

		return
	}

	stream.Results = l.results(ctx, req, client, requestPath, query)
}

// results streams one result per object of this resource's kind in the
// collection.
func (l *genericListResource) results(ctx context.Context, req list.ListRequest, client bwanclient.API, requestPath string, query url.Values) iter.Seq[list.ListResult] {
	r := l.resource

	return func(push func(list.ListResult) bool) {
		var sent int64

		err := walk(ctx, client, requestPath, query, func(item any) bool {
			// One endpoint can serve several kinds of object; a tag resource lists
			// tags of its own kind and no other.
			if !r.def.Variant.Matches(item) {
				return true
			}

			result, ok := l.result(ctx, req, item)
			if ok {
				sent++
			}

			if !push(result) {
				return false
			}

			return req.Limit <= 0 || sent < req.Limit
		})
		if err != nil {
			var diags diag.Diagnostics
			diags.AddError("Could not list "+r.def.Name, err.Error())
			push(list.ListResult{Diagnostics: diags})
		}
	}
}

// result maps one element of the collection into the result Terraform imports
// from, and reports whether it is one: an element without an id cannot be
// addressed, so it is reported rather than listed.
func (l *genericListResource) result(ctx context.Context, req list.ListRequest, item any) (list.ListResult, bool) {
	r := l.resource
	element, _ := item.(map[string]any)

	id, _ := element[idAttribute].(string)
	if id == "" {
		var diags diag.Diagnostics
		diags.AddWarning(
			"Object without an id",
			fmt.Sprintf("%s listed a %s with no id, which cannot be imported; it is left out.", r.def.List.Path, r.def.Name),
		)

		return list.ListResult{Diagnostics: diags}, false
	}

	result := req.NewListResult(ctx)
	result.DisplayName = displayName(element, id)

	// What the read after an import would start from: the object's identity and
	// nothing else. The identity is taken from it, and the resource's state is
	// the element applied over it, the way that read applies a response.
	stub, err := l.stub(ctx, req.Config.Raw, id)
	if err != nil {
		result.Diagnostics.AddError("Unexpected configuration", fmt.Sprintf("Cannot address the %s %q: %s.", r.def.Name, id, err))

		return result, true
	}

	result.Diagnostics.Append(r.setIdentity(ctx, result.Identity, stub)...)

	if req.IncludeResource && !result.Diagnostics.HasError() {
		state, diags := r.apply(tfschema.AfterRead, element, stub)
		result.Diagnostics.Append(diags...)

		if !diags.HasError() {
			result.Resource.Raw = state
		}
	}

	return result, true
}

// stub builds the state of the object with the given id that the `list` block's
// configuration addresses: its id, the parent it was listed under and the tenant
// it was listed in, with every other attribute null.
func (l *genericListResource) stub(ctx context.Context, config tftypes.Value, id string) (tftypes.Value, error) {
	r := l.resource

	var configured map[string]tftypes.Value
	if err := config.As(&configured); err != nil {
		return tftypes.Value{}, err
	}

	stateType, ok := r.schema.Type().TerraformType(ctx).(tftypes.Object)
	if !ok {
		return tftypes.Value{}, fmt.Errorf("the %s schema is not an object", r.def.Name)
	}

	members := make(map[string]tftypes.Value, len(stateType.AttributeTypes))

	for name, attributeType := range stateType.AttributeTypes {
		members[name] = tftypes.NewValue(attributeType, nil)
	}

	members[idAttribute] = tftypes.NewValue(tftypes.String, id)

	for _, name := range append(parentPlaceholders(r.def.List.Path), OperatingTenantAttribute) {
		if value, ok := configured[name]; ok {
			members[name] = value
		}
	}

	return tftypes.NewValue(stateType, members), nil
}

// displayName is what `terraform query` shows for an object: its name where it
// has one, its id otherwise.
func displayName(element map[string]any, id string) string {
	for _, field := range []string{"name", "display_name"} {
		if name, ok := element[field].(string); ok && strings.TrimSpace(name) != "" {
			return name
		}
	}

	return id
}

// walk visits every element of a collection, a page at a time, until visit
// returns false. Unlike fetchAll it does not hold the collection: a list
// resource hands each object on as it is found, and may be told to stop.
func walk(ctx context.Context, client bwanclient.API, path string, query url.Values, visit func(any) bool) error {
	return walkPages(ctx, client, path, query, func(page collection) bool {
		for _, item := range page.Data {
			if !visit(item) {
				return false
			}
		}

		return true
	})
}
