package genresource

import (
	"context"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/list"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// listedThings is a thing whose collection can be listed and filtered.
func listedThings() Definition {
	def := thingDefinition()
	def.List = Operation{Method: http.MethodGet, Path: "/things"}
	def.ListFilter = true

	return def
}

func listedNested() Definition {
	def := nestedDefinition()
	def.List = Operation{Method: http.MethodGet, Path: "/groups/{group_id}/nested"}

	return def
}

// listConfigType is the type of def's `list` block configuration.
func listConfigType(t *testing.T, def Definition) tftypes.Type {
	t.Helper()

	source := NewListResource(def)()

	resp := &list.ListResourceSchemaResponse{}
	source.ListResourceConfigSchema(context.Background(), list.ListResourceSchemaRequest{}, resp)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

	return resp.Schema.Type().TerraformType(context.Background())
}

// listed is one result of a query, decoded.
type listed struct {
	name     string
	identity map[string]string
	state    map[string]tftypes.Value
	diags    []*tfprotov6.Diagnostic
}

// query runs a `list` block against server and collects what it streams back.
func query(t *testing.T, server tfprotov6.ProviderServer, meta *Meta, def Definition, config map[string]tftypes.Value, include bool, limit int64) []listed {
	t.Helper()

	ctx := context.Background()
	configType := listConfigType(t, def)

	for name, attributeType := range configType.(tftypes.Object).AttributeTypes {
		if _, set := config[name]; !set {
			config[name] = tftypes.NewValue(attributeType, nil)
		}
	}

	encoded, err := tfprotov6.NewDynamicValue(configType, tftypes.NewValue(configType, config))
	require.NoError(t, err)

	typeName := meta.TypeName + "_" + def.Name

	lister, ok := server.(tfprotov6.ProviderServerWithListResource)
	require.True(t, ok, "the provider server does not serve list resources")

	stream, err := lister.ListResource(ctx, &tfprotov6.ListResourceRequest{
		TypeName:        typeName,
		Config:          &encoded,
		IncludeResource: include,
		Limit:           limit,
	})
	require.NoError(t, err)

	idType := identityType(t, def, meta)
	_, schema := newResource(t, def, meta)
	stateType := schema.Type().TerraformType(ctx)

	var out []listed

	for result := range stream.Results {
		entry := listed{name: result.DisplayName, diags: result.Diagnostics}

		if result.Identity != nil {
			entry.identity = identityMembers(t, idType, result.Identity)
		}

		if result.Resource != nil {
			value, err := result.Resource.Unmarshal(stateType)
			require.NoError(t, err)

			if !value.IsNull() {
				require.NoError(t, value.As(&entry.state))
			}
		}

		out = append(out, entry)
	}

	return out
}

func stringOf(t *testing.T, value tftypes.Value) string {
	t.Helper()

	var text string
	require.NoError(t, value.As(&text))

	return text
}

// TestListFindsEveryObjectAcrossPages is `terraform query` in the ordinary case:
// every page is walked, every object comes back with the identity an import of
// it would have, named the way the API names it, and with its state when asked.
func TestListFindsEveryObjectAcrossPages(t *testing.T) {
	api, meta := newAPI(t)

	gomock.InOrder(
		api.EXPECT().
			Do(gomock.Any(), request(http.MethodGet, "/things").withQuery("")).
			Return(page("cursor-1", true, object("thing-1", "first")), nil),
		api.EXPECT().
			Do(gomock.Any(), request(http.MethodGet, "/things").withQuery("after=cursor-1")).
			Return(page("", false, object("thing-2", "second")), nil),
	)

	server := protocolServer(t, meta, listedThings())

	results := query(t, server, meta, listedThings(), map[string]tftypes.Value{}, true, 0)

	require.Len(t, results, 2)

	for i, want := range []struct{ id, name string }{{"thing-1", "first"}, {"thing-2", "second"}} {
		requireNoErrors(t, results[i].diags)
		require.Equal(t, want.name, results[i].name)
		require.Equal(t, map[string]string{"id": want.id}, results[i].identity)
		require.Equal(t, want.name, stringOf(t, results[i].state["name"]), "the state is the object as a read maps it")
	}
}

// TestListWithoutResourcesSendsIdentitiesOnly covers the default query, which
// asks for identities and leaves the state out.
func TestListWithoutResourcesSendsIdentitiesOnly(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things")).
		Return(page("", false, object("thing-1", "first")), nil)

	server := protocolServer(t, meta, listedThings())

	results := query(t, server, meta, listedThings(), map[string]tftypes.Value{}, false, 0)

	require.Len(t, results, 1)
	requireNoErrors(t, results[0].diags)
	require.Equal(t, map[string]string{"id": "thing-1"}, results[0].identity)
	require.Nil(t, results[0].state)
}

// TestListStopsAtTheLimit pins that a limit saves requests as well as results:
// the second page is never asked for, and the strict mock would fail the test
// if it were.
func TestListStopsAtTheLimit(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things")).
		Return(page("cursor-1", true, object("thing-1", "first"), object("thing-2", "second")), nil)

	server := protocolServer(t, meta, listedThings())

	results := query(t, server, meta, listedThings(), map[string]tftypes.Value{}, false, 1)

	require.Len(t, results, 1)
	require.Equal(t, "first", results[0].name)
}

func TestListPassesTheFilterOn(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things").withQuery("filter=name+eq+%22first%22")).
		Return(page("", false, object("thing-1", "first")), nil)

	server := protocolServer(t, meta, listedThings())

	results := query(t, server, meta, listedThings(), map[string]tftypes.Value{
		filterAttribute: tftypes.NewValue(tftypes.String, `name eq "first"`),
	}, false, 0)

	require.Len(t, results, 1)
}

// TestListOfANestedObjectNeedsItsParent covers an object that lives under
// another: the `list` block names the parent, and every object listed carries
// it in its identity, because importing it needs both.
func TestListOfANestedObjectNeedsItsParent(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/groups/group-1/nested")).
		Return(page("", false, object("nested-1", "first")), nil)

	configType := listConfigType(t, listedNested())
	require.Contains(t, configType.(tftypes.Object).AttributeTypes, "group_id")
	require.NotContains(t, configType.(tftypes.Object).AttributeTypes, filterAttribute,
		"a collection the API does not filter takes no filter")

	server := protocolServer(t, meta, listedNested())

	results := query(t, server, meta, listedNested(), map[string]tftypes.Value{
		"group_id": tftypes.NewValue(tftypes.String, "group-1"),
	}, true, 0)

	require.Len(t, results, 1)
	requireNoErrors(t, results[0].diags)
	require.Equal(t, map[string]string{"group_id": "group-1", "id": "nested-1"}, results[0].identity)
	require.Equal(t, "group-1", stringOf(t, results[0].state["group_id"]))
}

// TestListReachesTheOperatingTenant lists another tenant's objects, and records
// the tenant in what it finds, so importing them reads them where they are.
func TestListReachesTheOperatingTenant(t *testing.T) {
	_, tenant, meta := newTenantAPI(t)

	tenant.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things").withQuery("")).
		Return(page("", false, object("thing-1", "first")), nil)

	server := protocolServer(t, meta, listedThings())

	results := query(t, server, meta, listedThings(), map[string]tftypes.Value{
		OperatingTenantAttribute: tftypes.NewValue(tftypes.String, "42"),
	}, true, 0)

	require.Len(t, results, 1)
	require.Equal(t, map[string]string{"id": "thing-1", OperatingTenantAttribute: "42"}, results[0].identity)
	require.Equal(t, "42", stringOf(t, results[0].state[OperatingTenantAttribute]))
}

// TestListKeepsToItsOwnKind covers an endpoint serving several kinds of object:
// a tag resource lists tags of its kind, and the others are left to theirs.
func TestListKeepsToItsOwnKind(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things")).
		Return(page("", false,
			object("thing-1", "mine", map[string]any{"type": "wanlink"}),
			object("thing-2", "theirs", map[string]any{"type": "overlay"}),
		), nil)

	def := listedThings()
	def.Variant = &Variant{Name: "wanlink", Discriminator: "type", Value: "wanlink"}

	server := protocolServer(t, meta, def)

	results := query(t, server, meta, def, map[string]tftypes.Value{}, false, 0)

	require.Len(t, results, 1)
	require.Equal(t, "mine", results[0].name)
}

// TestListReportsAnObjectWithoutAnID covers an element nothing could import: it
// is reported, not listed, and does not stop the rest.
func TestListReportsAnObjectWithoutAnID(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things")).
		Return(page("", false, map[string]any{"name": "anonymous"}, object("thing-1", "first")), nil)

	server := protocolServer(t, meta, listedThings())

	results := query(t, server, meta, listedThings(), map[string]tftypes.Value{}, false, 0)

	require.Len(t, results, 2)
	require.Equal(t, tfprotov6.DiagnosticSeverityWarning, results[0].diags[0].Severity)
	require.Nil(t, results[0].identity)
	require.Equal(t, map[string]string{"id": "thing-1"}, results[1].identity)
}

// TestListOfARawObjectNeedsTheOptIn expects no API call, which the strict mock
// enforces: an opaque object is not listed any more than it is managed until
// the practitioner has opted in.
func TestListOfARawObjectNeedsTheOptIn(t *testing.T) {
	_, meta := newAPI(t)

	def := gatedDefinition()
	def.List = Operation{Method: http.MethodGet, Path: "/things"}

	server := protocolServer(t, meta, def)

	results := query(t, server, meta, def, map[string]tftypes.Value{}, false, 0)

	require.Len(t, results, 1)
	requireError(t, results[0].diags, "enable_raw_thing")
}

func TestListReportsAFailedRead(t *testing.T) {
	api, meta := newAPI(t)

	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/things")).
		Return(nil, apiError(http.StatusInternalServerError, "down"))

	server := protocolServer(t, meta, listedThings())

	results := query(t, server, meta, listedThings(), map[string]tftypes.Value{}, false, 0)

	require.Len(t, results, 1)
	requireError(t, results[0].diags, "Could not list thing")
}
