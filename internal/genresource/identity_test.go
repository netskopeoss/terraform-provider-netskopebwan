package genresource

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/list"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/identityschema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// testProvider serves generated resources over the plugin protocol, so a test
// goes through the framework's own handling of an operation — including the
// rules it holds an identity to, which calling a resource's methods directly
// would skip.
type testProvider struct {
	meta        *Meta
	definitions []Definition
}

func (p *testProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = p.meta.TypeName
}

func (p *testProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p *testProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ResourceData = p.meta
	resp.DataSourceData = p.meta
	resp.ListResourceData = p.meta
}

func (p *testProvider) Resources(context.Context) []func() resource.Resource {
	out := make([]func() resource.Resource, 0, len(p.definitions))

	for _, def := range p.definitions {
		out = append(out, NewResource(def))
	}

	return out
}

func (p *testProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

func (p *testProvider) ListResources(context.Context) []func() list.ListResource {
	var out []func() list.ListResource

	for _, def := range p.definitions {
		if def.List.Supported() {
			out = append(out, NewListResource(def))
		}
	}

	return out
}

// protocolServer configures a provider serving defs with meta, the way
// Terraform does before any resource operation.
func protocolServer(t *testing.T, meta *Meta, defs ...Definition) tfprotov6.ProviderServer {
	t.Helper()

	server := providerserver.NewProtocol6(&testProvider{meta: meta, definitions: defs})()
	empty := tftypes.Object{AttributeTypes: map[string]tftypes.Type{}}

	config, err := tfprotov6.NewDynamicValue(empty, tftypes.NewValue(empty, map[string]tftypes.Value{}))
	require.NoError(t, err)

	resp, err := server.ConfigureProvider(context.Background(), &tfprotov6.ConfigureProviderRequest{Config: &config})
	require.NoError(t, err)
	requireNoErrors(t, resp.Diagnostics)

	return server
}

func requireNoErrors(t *testing.T, diagnostics []*tfprotov6.Diagnostic) {
	t.Helper()

	for _, diagnostic := range diagnostics {
		require.NotEqual(t, tfprotov6.DiagnosticSeverityError, diagnostic.Severity,
			"%s: %s", diagnostic.Summary, diagnostic.Detail)
	}
}

func requireError(t *testing.T, diagnostics []*tfprotov6.Diagnostic, detail string) {
	t.Helper()

	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == tfprotov6.DiagnosticSeverityError {
			require.Contains(t, diagnostic.Summary+": "+diagnostic.Detail, detail)

			return
		}
	}

	t.Fatalf("expected an error containing %q, got %v", detail, diagnostics)
}

// identityType is the Terraform type of def's identity.
func identityType(t *testing.T, def Definition, meta *Meta) tftypes.Type {
	t.Helper()

	res, _ := newResource(t, def, meta)

	resp := &resource.IdentitySchemaResponse{}
	res.(resource.ResourceWithIdentity).IdentitySchema(context.Background(), resource.IdentitySchemaRequest{}, resp)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

	return resp.IdentitySchema.Type().TerraformType(context.Background())
}

func identityData(t *testing.T, typ tftypes.Type, members map[string]tftypes.Value) *tfprotov6.ResourceIdentityData {
	t.Helper()

	object, ok := typ.(tftypes.Object)
	require.True(t, ok)

	for name, attributeType := range object.AttributeTypes {
		if _, set := members[name]; !set {
			members[name] = tftypes.NewValue(attributeType, nil)
		}
	}

	value, err := tfprotov6.NewDynamicValue(typ, tftypes.NewValue(typ, members))
	require.NoError(t, err)

	return &tfprotov6.ResourceIdentityData{IdentityData: &value}
}

func identityMembers(t *testing.T, typ tftypes.Type, data *tfprotov6.ResourceIdentityData) map[string]string {
	t.Helper()

	require.NotNil(t, data)

	value, err := data.IdentityData.Unmarshal(typ)
	require.NoError(t, err)

	var members map[string]tftypes.Value
	require.NoError(t, value.As(&members))

	out := map[string]string{}

	for name, member := range members {
		if member.IsNull() {
			continue
		}

		var text string
		require.NoError(t, member.As(&text))
		out[name] = text
	}

	return out
}

// importThenRead runs an import and the read Terraform follows it with, and
// returns the read.
func importThenRead(t *testing.T, server tfprotov6.ProviderServer, req *tfprotov6.ImportResourceStateRequest) *tfprotov6.ReadResourceResponse {
	t.Helper()

	ctx := context.Background()

	imported, err := server.ImportResourceState(ctx, req)
	require.NoError(t, err)
	requireNoErrors(t, imported.Diagnostics)
	require.Len(t, imported.ImportedResources, 1)

	resource := imported.ImportedResources[0]

	read, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:        req.TypeName,
		CurrentState:    resource.State,
		CurrentIdentity: resource.Identity,
		Private:         resource.Private,
	})
	require.NoError(t, err)

	return read
}

func TestIdentityIsTheImportIDAsAnObject(t *testing.T) {
	_, meta := newAPI(t)

	res, _ := newResource(t, nestedDefinition(), meta)

	resp := &resource.IdentitySchemaResponse{}
	res.(resource.ResourceWithIdentity).IdentitySchema(context.Background(), resource.IdentitySchemaRequest{}, resp)

	require.Len(t, resp.IdentitySchema.Attributes, 3)

	for _, name := range []string{"group_id", "id"} {
		attribute, ok := resp.IdentitySchema.Attributes[name].(identityschema.StringAttribute)
		require.True(t, ok, name)
		require.True(t, attribute.RequiredForImport, name)
	}

	tenant, ok := resp.IdentitySchema.Attributes[OperatingTenantAttribute].(identityschema.StringAttribute)
	require.True(t, ok)
	require.True(t, tenant.OptionalForImport, "the provider's own tenant is what almost every import means")
	require.False(t, tenant.RequiredForImport)
}

// TestImportByIdentityReadsTheObject is an import block with `identity`: the
// object it names is read, and the identity comes back as it was given.
func TestImportByIdentityReadsTheObject(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/groups/group-1/nested")).
		Return(page("", false, object("nested-1", "first")), nil)

	server := protocolServer(t, meta, nestedDefinition())
	typ := identityType(t, nestedDefinition(), meta)

	read := importThenRead(t, server, &tfprotov6.ImportResourceStateRequest{
		TypeName: "bwan_nested",
		Identity: identityData(t, typ, map[string]tftypes.Value{
			"group_id": tftypes.NewValue(tftypes.String, "group-1"),
			"id":       tftypes.NewValue(tftypes.String, "nested-1"),
		}),
	})

	requireNoErrors(t, read.Diagnostics)
	require.Equal(t, map[string]string{"group_id": "group-1", "id": "nested-1"}, identityMembers(t, typ, read.NewIdentity))
}

// TestImportByIdentityReachesTheOperatingTenant is the identity's answer to the
// "tid-" prefix of a string ID.
func TestImportByIdentityReachesTheOperatingTenant(t *testing.T) {
	_, tenant, meta := newTenantAPI(t)

	tenant.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things/thing-1")).
		Return(json.RawMessage(`{"id": "thing-1", "name": "first"}`), nil)

	server := protocolServer(t, meta, thingDefinition())
	typ := identityType(t, thingDefinition(), meta)

	read := importThenRead(t, server, &tfprotov6.ImportResourceStateRequest{
		TypeName: "bwan_thing",
		Identity: identityData(t, typ, map[string]tftypes.Value{
			"id":                     tftypes.NewValue(tftypes.String, "thing-1"),
			OperatingTenantAttribute: tftypes.NewValue(tftypes.String, "42"),
		}),
	})

	requireNoErrors(t, read.Diagnostics)
	require.Equal(t, map[string]string{"id": "thing-1", OperatingTenantAttribute: "42"}, identityMembers(t, typ, read.NewIdentity))
}

// TestImportByIDRecordsTheIdentity covers the string form: the identity it
// leaves is the one an import block with `identity` would have given.
func TestImportByIDRecordsTheIdentity(t *testing.T) {
	_, tenant, meta := newTenantAPI(t)

	tenant.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things/thing-1")).
		Return(json.RawMessage(`{"id": "thing-1", "name": "first"}`), nil)

	server := protocolServer(t, meta, thingDefinition())
	typ := identityType(t, thingDefinition(), meta)

	read := importThenRead(t, server, &tfprotov6.ImportResourceStateRequest{
		TypeName: "bwan_thing",
		ID:       "tid-42/thing-1",
	})

	requireNoErrors(t, read.Diagnostics)
	require.Equal(t, map[string]string{"id": "thing-1", OperatingTenantAttribute: "42"}, identityMembers(t, typ, read.NewIdentity))
}

func TestImportByIdentityNeedsEveryRequiredAttribute(t *testing.T) {
	_, meta := newAPI(t)

	server := protocolServer(t, meta, nestedDefinition())
	typ := identityType(t, nestedDefinition(), meta)

	resp, err := server.ImportResourceState(context.Background(), &tfprotov6.ImportResourceStateRequest{
		TypeName: "bwan_nested",
		Identity: identityData(t, typ, map[string]tftypes.Value{
			"id": tftypes.NewValue(tftypes.String, "nested-1"),
		}),
	})
	require.NoError(t, err)
	requireError(t, resp.Diagnostics, "needs group_id")
}

// TestRefreshOfStateFromBeforeIdentities covers every object already in state on
// upgrade: it has no identity, and gains one on its first refresh — including
// when that refresh finds it gone, which the framework would otherwise refuse.
func TestRefreshOfStateFromBeforeIdentities(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things/thing-1")).
		Return(json.RawMessage(`{"id": "thing-1", "name": "first"}`), nil)
	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things/gone")).
		Return(nil, apiError(http.StatusNotFound, "gone"))

	server := protocolServer(t, meta, thingDefinition())
	_, schema := newResource(t, thingDefinition(), meta)
	typ := identityType(t, thingDefinition(), meta)

	for id, exists := range map[string]bool{"thing-1": true, "gone": false} {
		state, err := tfprotov6.NewDynamicValue(schema.Type().TerraformType(context.Background()), objectValue(t, schema, map[string]tftypes.Value{
			"id":   tftypes.NewValue(tftypes.String, id),
			"name": tftypes.NewValue(tftypes.String, "first"),
		}))
		require.NoError(t, err)

		read, err := server.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{
			TypeName:     "bwan_thing",
			CurrentState: &state,
		})
		require.NoError(t, err)
		requireNoErrors(t, read.Diagnostics)

		if exists {
			require.Equal(t, map[string]string{"id": id}, identityMembers(t, typ, read.NewIdentity))
		}
	}
}

// TestRefreshKeepsTheIdentity is the framework's rule that an identity, once
// stored, does not change: a refresh with one has to hand back the same.
func TestRefreshKeepsTheIdentity(t *testing.T) {
	_, tenant, meta := newTenantAPI(t)

	tenant.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things/thing-1")).
		Return(json.RawMessage(`{"id": "thing-1", "name": "renamed"}`), nil)

	server := protocolServer(t, meta, thingDefinition())
	_, schema := newResource(t, thingDefinition(), meta)
	typ := identityType(t, thingDefinition(), meta)

	state, err := tfprotov6.NewDynamicValue(schema.Type().TerraformType(context.Background()), objectValue(t, schema, map[string]tftypes.Value{
		"id":                     tftypes.NewValue(tftypes.String, "thing-1"),
		"name":                   tftypes.NewValue(tftypes.String, "first"),
		OperatingTenantAttribute: tftypes.NewValue(tftypes.String, "42"),
	}))
	require.NoError(t, err)

	read, err := server.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{
		TypeName:     "bwan_thing",
		CurrentState: &state,
		CurrentIdentity: identityData(t, typ, map[string]tftypes.Value{
			"id":                     tftypes.NewValue(tftypes.String, "thing-1"),
			OperatingTenantAttribute: tftypes.NewValue(tftypes.String, "42"),
		}),
	})
	require.NoError(t, err)
	requireNoErrors(t, read.Diagnostics)
}

// TestCreateAndUpdateRecordTheIdentity covers the two operations that write
// state from a response: the identity is the object's, as the state has it.
func TestCreateAndUpdateRecordTheIdentity(t *testing.T) {
	_, tenant, meta := newTenantAPI(t)

	tenant.EXPECT().
		Do(gomock.Any(), request(http.MethodPost, "/things").withBody(`{"name": "first"}`)).
		Return(json.RawMessage(`{"id": "thing-1", "name": "first"}`), nil)
	tenant.EXPECT().
		Do(gomock.Any(), request(http.MethodPatch, "/things/thing-1").withBody(`{"name": "renamed"}`)).
		Return(json.RawMessage(`{"id": "thing-1", "name": "renamed"}`), nil)

	res, schema := newResource(t, thingDefinition(), meta)
	typ := identityType(t, thingDefinition(), meta)
	identitySchema := &resource.IdentitySchemaResponse{}
	res.(resource.ResourceWithIdentity).IdentitySchema(context.Background(), resource.IdentitySchemaRequest{}, identitySchema)

	nullIdentity := func() *tfsdk.ResourceIdentity {
		return &tfsdk.ResourceIdentity{Schema: identitySchema.IdentitySchema, Raw: tftypes.NewValue(typ, nil)}
	}

	plan := objectValue(t, schema, map[string]tftypes.Value{
		"id":                     tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
		"name":                   tftypes.NewValue(tftypes.String, "first"),
		OperatingTenantAttribute: tftypes.NewValue(tftypes.String, "42"),
	})

	created := &resource.CreateResponse{State: tfsdk.State{Schema: schema, Raw: nullValue(t, schema)}, Identity: nullIdentity()}
	res.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan{Schema: schema, Raw: plan}}, created)
	require.False(t, created.Diagnostics.HasError(), "%v", created.Diagnostics)
	require.Equal(t, "thing-1", attributeString(t, created.Identity.Raw, "id"))
	require.Equal(t, "42", attributeString(t, created.Identity.Raw, OperatingTenantAttribute))

	renamed := objectValue(t, schema, map[string]tftypes.Value{
		"id":                     tftypes.NewValue(tftypes.String, "thing-1"),
		"name":                   tftypes.NewValue(tftypes.String, "renamed"),
		OperatingTenantAttribute: tftypes.NewValue(tftypes.String, "42"),
	})

	updated := &resource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: created.State.Raw}, Identity: created.Identity}
	res.Update(context.Background(), resource.UpdateRequest{
		Plan:     tfsdk.Plan{Schema: schema, Raw: renamed},
		State:    tfsdk.State{Schema: schema, Raw: created.State.Raw},
		Identity: created.Identity,
	}, updated)
	require.False(t, updated.Diagnostics.HasError(), "%v", updated.Diagnostics)
	require.True(t, updated.Identity.Raw.Equal(created.Identity.Raw), "an update does not move the object")
}
