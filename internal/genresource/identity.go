package genresource

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// A resource's identity is what it takes to address one of its objects, as an
// object rather than a string: the placeholders of the path it lives under,
// ending with its own id — IdentityAttributes, the same list the import ID is
// joined from — and the operating tenant it is managed in.
//
// Terraform stores it in state beside the object and accepts it in an import
// block (`identity = { group_id = "…", id = "…" }`, Terraform 1.12 and later),
// which spares a practitioner remembering the order and separator of a string
// ID. It is also what list resources answer with, and what `terraform query`
// writes import blocks from.
//
// It is derived from state, never fetched: every attribute in it is either
// assigned at create and never changed (id) or forces replacement when changed
// (a parent, the tenant). That is the property the framework holds an identity
// to — it refuses one that changes during a read or update — and it is why no
// API response is consulted to build it.
//
// The tenant belongs in it because an identity has to name one object across
// every instance of the provider, and the same id in two tenants is two objects.
// It is optional for import and, being the same undocumented attribute, is left
// out of the documented identity schema by tools/tfdocs.

// identityNames lists the identity's attributes in a stable order: the documented
// ones as the import ID orders them, then the tenant.
func (d Definition) identityNames() []string {
	return append(d.IdentityAttributes(), OperatingTenantAttribute)
}

// IdentitySchema implements resource.ResourceWithIdentity.
func (r *genericResource) IdentitySchema(ctx context.Context, _ resource.IdentitySchemaRequest, resp *resource.IdentitySchemaResponse) {
	r.prepare(ctx)

	resp.IdentitySchema = r.identitySchema
}

func identitySchemaFor(def Definition, schema map[string]string) identityschema.Schema {
	attributes := map[string]identityschema.Attribute{}

	for _, name := range def.IdentityAttributes() {
		attributes[name] = identityschema.StringAttribute{
			RequiredForImport: true,
			Description:       schema[name],
		}
	}

	attributes[OperatingTenantAttribute] = identityschema.StringAttribute{
		OptionalForImport: true,
		Description:       operatingTenantDescription,
	}

	return identityschema.Schema{Attributes: attributes}
}

// setIdentity records the identity of the object state describes. A response
// built without one — by a caller that is not the framework, or for a resource
// the framework was not told has an identity — is left alone.
func (r *genericResource) setIdentity(ctx context.Context, identity *tfsdk.ResourceIdentity, state tftypes.Value) diag.Diagnostics {
	var diags diag.Diagnostics

	if identity == nil {
		return diags
	}

	value, err := r.identityOf(ctx, state)
	if err != nil {
		diags.AddError("Unexpected state", fmt.Sprintf("Cannot build the identity of the %s: %s.", r.def.Name, err))

		return diags
	}

	identity.Raw = value

	return diags
}

// identityOf lifts the identity's attributes out of a state value. They are
// attributes of the resource as well, of the same type, so each is copied as it
// stands: an unset tenant stays null rather than becoming an empty string, which
// would be a different identity from the one the next read derives.
func (r *genericResource) identityOf(ctx context.Context, state tftypes.Value) (tftypes.Value, error) {
	identityType := r.identitySchema.Type().TerraformType(ctx)

	var members map[string]tftypes.Value
	if err := state.As(&members); err != nil {
		return tftypes.Value{}, err
	}

	out := map[string]tftypes.Value{}

	for _, name := range r.def.identityNames() {
		member, ok := members[name]
		if !ok {
			return tftypes.Value{}, fmt.Errorf("the state has no %s", name)
		}

		out[name] = member
	}

	return tftypes.NewValue(identityType, out), nil
}

// importIdentity fills in the state of an import made with an identity rather
// than a string ID. The framework has already copied the identity into the
// response; what is left is putting its attributes where the read that follows
// looks for them.
func (r *genericResource) importIdentity(ctx context.Context, identity *tfsdk.ResourceIdentity, resp *resource.ImportStateResponse) {
	for _, name := range r.def.identityNames() {
		var value *string

		resp.Diagnostics.Append(identity.GetAttribute(ctx, path.Root(name), &value)...)

		if resp.Diagnostics.HasError() {
			return
		}

		if value == nil || *value == "" {
			if name == OperatingTenantAttribute {
				continue
			}

			resp.Diagnostics.AddAttributeError(
				path.Root(name),
				"Invalid import identity",
				fmt.Sprintf("The identity of a %s needs %s.", r.def.Name, name),
			)

			return
		}

		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(name), *value)...)
	}
}
