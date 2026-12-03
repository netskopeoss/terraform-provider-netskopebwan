package genresource

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	fwpath "github.com/hashicorp/terraform-plugin-framework/path"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"

	"github.com/netskopeoss/terraform-provider-netskopebwan/internal/tfschema"
)

// decorate adjusts a generated resource schema for the four things an OpenAPI
// document cannot express about a Terraform resource: which attributes identify
// the parent an object lives under, that an id is stable, which strings are
// really JSON documents, and how a secret is kept out of plan output and state.
func decorate(ctx context.Context, def Definition) rschema.Schema {
	schema := def.Schema(ctx)
	attributes := maps.Clone(schema.Attributes)

	if attributes == nil {
		attributes = map[string]rschema.Attribute{}
	}

	// A path placeholder other than "id" names the object this one lives under.
	// The generator only sees a path parameter and maps it as optional; it is
	// really a required reference, and pointing a resource at a different parent
	// means creating it somewhere else.
	for _, name := range parentPlaceholders(def.Create.Path, def.Read.Path, def.Update.Path, def.Delete.Path) {
		text := descriptionOf(attributes[name])
		if text == "" {
			text = "Identifier of the object this " + strings.ReplaceAll(def.Name, "_", " ") + " belongs to."
		}

		attributes[name] = rschema.StringAttribute{
			Required:            true,
			Description:         text,
			MarkdownDescription: text,
			PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
		}
	}

	attributes[idAttribute] = idAttributeSchema(attributes[idAttribute])

	attributes[OperatingTenantAttribute] = operatingTenantResourceAttribute()

	for _, path := range def.RawJSONAttributes {
		// Only a top-level attribute is given the JSON custom type: a nested one
		// would no longer match the attribute types its generated parent object
		// declares. Nested JSON documents still round-trip, they are just
		// compared as text.
		if !strings.Contains(path, ".") {
			markJSONDocument(attributes, path)
		}
	}

	for _, path := range def.Secrets {
		attributes = markSecret(attributes, path, slices.Contains(def.RequiredSecrets, path))
	}

	schema.Attributes = attributes

	return schema
}

// markSecret makes a secret sensitive and its `_wo` companion write-only, the two
// ways Terraform keeps a secret out of sight: a sensitive value is left out of
// plan output and logs but stored in state, a write-only one is sent to the
// provider and stored nowhere. `_wo_version` is what Terraform can compare instead
// of a value it never stores, so changing it is how a new secret is sent.
//
// Both forms are optional in the generated schema, since either satisfies the
// API; a secret the API requires needs exactly one of them.
func markSecret(attributes map[string]rschema.Attribute, path string, required bool) map[string]rschema.Attribute {
	segments := strings.Split(path, ".")
	parent, name := segments[:len(segments)-1], segments[len(segments)-1]
	writeOnly, version := name+tfschema.WriteOnlySuffix, name+tfschema.WriteOnlyVersionSuffix

	sibling := func(name string) fwpath.Expression {
		return fwpath.MatchRelative().AtParent().AtName(name)
	}

	attributes = updateAttribute(attributes, segments, func(attribute rschema.Attribute) rschema.Attribute {
		secret, ok := attribute.(rschema.StringAttribute)
		if !ok {
			return attribute
		}

		secret.Sensitive = true

		return secret
	})

	attributes = updateAttribute(attributes, append(slices.Clone(parent), writeOnly), func(attribute rschema.Attribute) rschema.Attribute {
		secret, ok := attribute.(rschema.StringAttribute)
		if !ok {
			return attribute
		}

		secret.WriteOnly = true
		secret.Sensitive = true
		secret.Required, secret.Optional, secret.Computed = false, true, false

		if required {
			secret.Validators = append(secret.Validators, stringvalidator.ExactlyOneOf(sibling(name)))
		} else {
			secret.Validators = append(secret.Validators, stringvalidator.ConflictsWith(sibling(name)))
		}

		return secret
	})

	// Terraform cannot hold a write-only value inside an object the provider may
	// compute, so every object on the way to one is the practitioner's alone. The
	// generator makes an object computed only because the API echoes it back, which
	// a configured object does not need.
	for depth := 1; depth <= len(parent); depth++ {
		attributes = updateAttribute(attributes, parent[:depth], configuredOnly)
	}

	return updateAttribute(attributes, append(slices.Clone(parent), version), func(attribute rschema.Attribute) rschema.Attribute {
		counter, ok := attribute.(rschema.Int64Attribute)
		if !ok {
			return attribute
		}

		counter.Required, counter.Optional, counter.Computed = false, true, false
		counter.Validators = append(counter.Validators, int64validator.AlsoRequires(sibling(writeOnly)))

		return counter
	})
}

// configuredOnly stops an optional nested object from also being computed.
func configuredOnly(attribute rschema.Attribute) rschema.Attribute {
	switch nested := attribute.(type) {
	case rschema.SingleNestedAttribute:
		nested.Computed = nested.Computed && !nested.Optional
		return nested
	case rschema.ListNestedAttribute:
		nested.Computed = nested.Computed && !nested.Optional
		return nested
	case rschema.MapNestedAttribute:
		nested.Computed = nested.Computed && !nested.Optional
		return nested
	case rschema.SetNestedAttribute:
		nested.Computed = nested.Computed && !nested.Optional
		return nested
	default:
		return attribute
	}
}

// updateAttribute replaces the attribute at path, rebuilding each nested object
// on the way down, since a schema holds its attributes by value. Changing a flag
// or a validator leaves an attribute's type alone, so a nested object still
// matches the type its generated parent declares for it.
func updateAttribute(attributes map[string]rschema.Attribute, path []string, change func(rschema.Attribute) rschema.Attribute) map[string]rschema.Attribute {
	attribute, ok := attributes[path[0]]
	if !ok {
		return attributes
	}

	out := maps.Clone(attributes)

	if len(path) == 1 {
		out[path[0]] = change(attribute)

		return out
	}

	switch nested := attribute.(type) {
	case rschema.SingleNestedAttribute:
		nested.Attributes = updateAttribute(nested.Attributes, path[1:], change)
		out[path[0]] = nested
	case rschema.ListNestedAttribute:
		nested.NestedObject.Attributes = updateAttribute(nested.NestedObject.Attributes, path[1:], change)
		out[path[0]] = nested
	case rschema.MapNestedAttribute:
		nested.NestedObject.Attributes = updateAttribute(nested.NestedObject.Attributes, path[1:], change)
		out[path[0]] = nested
	case rschema.SetNestedAttribute:
		nested.NestedObject.Attributes = updateAttribute(nested.NestedObject.Attributes, path[1:], change)
		out[path[0]] = nested
	}

	return out
}

// idAttributeSchema keeps the API-assigned id out of every plan: it is set once
// at create and never changes, so re-reading it as "known after apply" would add
// noise to every diff.
func idAttributeSchema(existing rschema.Attribute) rschema.Attribute {
	if attribute, ok := existing.(rschema.StringAttribute); ok {
		attribute.PlanModifiers = append(attribute.PlanModifiers, stringplanmodifier.UseStateForUnknown())

		return attribute
	}

	const text = "Identifier assigned by the API."

	return rschema.StringAttribute{
		Computed:            true,
		Description:         text,
		MarkdownDescription: text,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

func markJSONDocument(attributes map[string]rschema.Attribute, name string) {
	attribute, ok := attributes[name].(rschema.StringAttribute)
	if !ok {
		return
	}

	attribute.CustomType = jsontypes.NormalizedType{}
	attributes[name] = attribute
}

func descriptionOf(attribute rschema.Attribute) string {
	if attribute == nil {
		return ""
	}

	return attribute.GetDescription()
}

// decorateDataSource lets a data source that addresses one object find it by
// filter as well as by id. The OpenAPI document has no way to say that two
// different endpoints reach the same object, so the generated schema only knows
// about the id in the path.
func decorateDataSource(ctx context.Context, def DataSourceDefinition) dschema.Schema {
	schema := def.Schema(ctx)

	attributes := maps.Clone(schema.Attributes)
	if attributes == nil {
		attributes = map[string]dschema.Attribute{}
	}

	attributes[OperatingTenantAttribute] = operatingTenantDataSourceAttribute()

	if !def.Search.Supported() {
		// An object the API only ever lists is found by walking its collection, so
		// its id is something the configuration gives rather than something the read
		// path carries. The generated schema has it as a field of the object, which
		// is nothing a practitioner could ask by.
		if attributes[dataField] == nil && readsWholeCollection(def.Read.Path) {
			const text = "Identifier of the object to read."

			attributes[idAttribute] = dschema.StringAttribute{
				Required:            true,
				Description:         text,
				MarkdownDescription: text,
			}
		}

		schema.Attributes = attributes

		return schema
	}

	const idDescription = "Identifier of the object to read. Exactly one of `id` or `filter` is required."

	// The id stops being required, but stays computed so it is filled in when the
	// object was found by filter instead.
	attributes[idAttribute] = dschema.StringAttribute{
		Optional:            true,
		Computed:            true,
		Description:         idDescription,
		MarkdownDescription: idDescription,
		Validators: []validator.String{
			stringvalidator.ExactlyOneOf(fwpath.MatchRoot(idAttribute), fwpath.MatchRoot(filterAttribute)),
		},
	}

	const filterDescription = "Filter selecting the object to read, in the API's filter syntax, " +
		"e.g. `name: corporate`. It has to match exactly one object. " +
		"Exactly one of `id` or `filter` is required."

	attributes[filterAttribute] = dschema.StringAttribute{
		Optional:            true,
		Description:         filterDescription,
		MarkdownDescription: filterDescription,
	}

	schema.Attributes = attributes

	return schema
}
