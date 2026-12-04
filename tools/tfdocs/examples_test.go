package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/require"

	"github.com/netskopeoss/terraform-provider-netskopebwan/internal/genresource"
	"github.com/netskopeoss/terraform-provider-netskopebwan/internal/provider"
	"github.com/netskopeoss/terraform-provider-netskopebwan/internal/registry"
)

func thingDefinition(schema rschema.Schema) genresource.Definition {
	return genresource.Definition{
		Name:   "thing",
		Schema: func(context.Context) rschema.Schema { return schema },
		Create: genresource.Operation{Method: "POST", Path: "/things"},
		Read:   genresource.Operation{Method: "GET", Path: "/things/{id}"},
		Update: genresource.Operation{Method: "PATCH", Path: "/things/{id}"},
		Delete: genresource.Operation{Method: "DELETE", Path: "/things/{id}"},
	}
}

// TestResourceExampleSetsWhatTheObjectNeeds covers the whole of what a generated
// example is: the required arguments, at the values the schema allows, aligned the
// way terraform fmt would align them.
func TestResourceExampleSetsWhatTheObjectNeeds(t *testing.T) {
	ctx := context.Background()

	definition := thingDefinition(rschema.Schema{
		Attributes: map[string]rschema.Attribute{
			"name":     rschema.StringAttribute{Required: true},
			"kind":     rschema.StringAttribute{Required: true, Validators: []validator.String{stringvalidator.OneOf("first", "second")}},
			"enabled":  rschema.BoolAttribute{Required: true},
			"servers":  rschema.ListAttribute{Required: true, ElementType: types.StringType},
			"optional": rschema.StringAttribute{Optional: true},
			"computed": rschema.StringAttribute{Computed: true},
			"nested": rschema.SingleNestedAttribute{
				Required: true,
				Attributes: map[string]rschema.Attribute{
					"port":  rschema.Int64Attribute{Required: true},
					"extra": rschema.StringAttribute{Optional: true},
				},
			},
		},
	})

	schema, err := resourceSchema(ctx, definition)
	require.NoError(t, err)

	example := resourceExample(ctx, "netskopebwan_thing", definition, schema)

	require.Equal(t, `resource "netskopebwan_thing" "example" {
  enabled = false
  kind    = "first"
  name    = "example"
  nested = {
    port = 1
  }
  servers = ["<server>"]
}
`, example)

	// An optional argument is a guess, and a computed one cannot be set at all.
	require.NotContains(t, example, "optional")
	require.NotContains(t, example, "computed")
}

// TestResourceExampleSaysWhatTheObjectCosts covers the two things about a resource
// a practitioner wants to know before writing any of it.
func TestResourceExampleSaysWhatTheObjectCosts(t *testing.T) {
	ctx := context.Background()

	schema := rschema.Schema{Attributes: map[string]rschema.Attribute{
		"config_raw": rschema.StringAttribute{Required: true},
	}}

	definition := thingDefinition(schema)
	definition.RawFeature = "thing"
	definition.RawJSONAttributes = []string{"config_raw"}
	definition.Update = genresource.Operation{}

	prepared, err := resourceSchema(ctx, definition)
	require.NoError(t, err)

	example := resourceExample(ctx, "netskopebwan_thing_raw", definition, prepared)

	require.Contains(t, example, "off until enable_raw_thing is set")
	require.Contains(t, example, "cannot update one of these, so any change replaces it")

	// An opaque document is written with jsonencode rather than an escaped string.
	require.Contains(t, example, "config_raw = jsonencode({})")
}

func TestImportExampleTakesTheParentAndTheID(t *testing.T) {
	nested := genresource.Definition{
		Name:   "nested",
		Create: genresource.Operation{Method: "POST", Path: "/parents/{parent_id}/nested"},
		Read:   genresource.Operation{Method: "GET", Path: "/parents/{parent_id}/nested/{id}"},
	}

	example := importExample("netskopebwan_nested", nested)

	require.Contains(t, example, "parent_id, id")
	require.Contains(t, example, "terraform import netskopebwan_nested.example <parent_id>/<id>")

	// Nothing to explain where the id is the whole of it.
	plain := importExample("netskopebwan_thing", thingDefinition(rschema.Schema{}))
	require.Equal(t, "terraform import netskopebwan_thing.example <id>\n", plain)
}

// TestImportBlockSaysWhatTheCommandSays keeps the two forms on a page in step:
// both are rendered from the identity the runtime parses, so they cannot ask
// for different IDs.
func TestImportBlockSaysWhatTheCommandSays(t *testing.T) {
	nested := genresource.Definition{
		Name:   "nested",
		Create: genresource.Operation{Method: "POST", Path: "/parents/{parent_id}/nested"},
		Read:   genresource.Operation{Method: "GET", Path: "/parents/{parent_id}/nested/{id}"},
	}

	block := importBlockExample("netskopebwan_nested", nested)

	require.Contains(t, block, "parent_id, id")
	require.Contains(t, block, "import {\n  to = netskopebwan_nested.example\n  id = \"<parent_id>/<id>\"\n}\n")

	plain := importBlockExample("netskopebwan_thing", thingDefinition(rschema.Schema{}))
	require.Equal(t, "import {\n  to = netskopebwan_thing.example\n  id = \"<id>\"\n}\n", plain)
}

// TestImportIdentityNamesWhatTheIDJoins checks the identity example has one
// argument per part of the string ID, aligned the way terraform fmt aligns them.
func TestImportIdentityNamesWhatTheIDJoins(t *testing.T) {
	nested := genresource.Definition{
		Name:   "nested",
		Create: genresource.Operation{Method: "POST", Path: "/parents/{parent_id}/nested"},
		Read:   genresource.Operation{Method: "GET", Path: "/parents/{parent_id}/nested/{id}"},
	}

	require.Equal(t,
		"import {\n  to = netskopebwan_nested.example\n  identity = {\n"+
			"    parent_id = \"<parent_id>\"\n    id        = \"<id>\"\n  }\n}\n",
		importIdentityExample("netskopebwan_nested", nested))
}

// TestDataSourceExampleShowsEveryWayToAddressTheObject covers the three shapes a
// data source comes in: one object by id or filter, a collection, and an object
// that hangs off a parent and cannot be found without it.
func TestDataSourceExampleShowsEveryWayToAddressTheObject(t *testing.T) {
	ctx := context.Background()

	single := dataSourceExample(ctx, "netskopebwan_thing", genresource.DataSourceDefinition{}, map[string]exampleAttribute{
		"id":     {name: "id", attribute: dschema.StringAttribute{Optional: true}},
		"filter": {name: "filter", attribute: dschema.StringAttribute{Optional: true}},
	})

	require.Contains(t, single, `data "netskopebwan_thing" "by_id" {`)
	require.Contains(t, single, `id = "`+idExample+`"`)
	require.Contains(t, single, `data "netskopebwan_thing" "by_filter" {`)
	require.Contains(t, single, `filter = "name: example"`)

	collection := dataSourceExample(ctx, "netskopebwan_things", genresource.DataSourceDefinition{}, map[string]exampleAttribute{
		"filter": {name: "filter", attribute: dschema.StringAttribute{Optional: true}},
	})

	require.Contains(t, collection, "Every page is walked")
	require.NotContains(t, collection, "by_id")

	child := dataSourceExample(ctx, "netskopebwan_nested", genresource.DataSourceDefinition{}, map[string]exampleAttribute{
		"parent_id": {name: "parent_id", attribute: dschema.StringAttribute{Required: true}},
		"filter":    {name: "filter", attribute: dschema.StringAttribute{Optional: true}},
	})

	require.Contains(t, child, `parent_id = "`+idExample+`"`)
	require.NotContains(t, child, "by_filter", "there is only one way to address an object under a parent")
}

// TestVariantBlocksGetOneFormSet covers the objects whose configuration is a
// choice between shapes: leaving all of them out is the one thing the schema
// rejects, so an example cannot simply set what is required.
func TestVariantBlocksGetOneFormSet(t *testing.T) {
	ctx := context.Background()

	attributes := map[string]exampleAttribute{
		"config": {name: "config", attribute: rschema.SingleNestedAttribute{
			Required: true,
			Attributes: map[string]rschema.Attribute{
				"aws":   rschema.SingleNestedAttribute{Optional: true, Attributes: map[string]rschema.Attribute{"key_id": rschema.StringAttribute{Optional: true}}},
				"azure": rschema.SingleNestedAttribute{Optional: true, Attributes: map[string]rschema.Attribute{"tenant": rschema.StringAttribute{Optional: true}}},
			},
		}},
	}

	rendered := arguments(ctx, attributes, "", knownPaths{variants: []string{"config.aws", "config.azure"}})

	require.Contains(t, rendered, "aws = {")
	require.NotContains(t, rendered, "azure", "exactly one form is set, not both")

	// The chosen form requires nothing, and an empty block says less than nothing —
	// a cloud account's credentials are all optional and are the point of it.
	require.Contains(t, rendered, `key_id = "<key_id>"`)
}

// TestSecretsAreShownInTheirWriteOnlyForm covers the example a practitioner copies
// most: it should not be the one that puts a secret into state, and never sets
// both of a secret's forms, which the schema rejects.
func TestSecretsAreShownInTheirWriteOnlyForm(t *testing.T) {
	ctx := context.Background()

	attributes := map[string]exampleAttribute{
		"name":              {name: "name", attribute: rschema.StringAttribute{Required: true}},
		"secret":            {name: "secret", attribute: rschema.StringAttribute{Optional: true, Sensitive: true}},
		"secret_wo":         {name: "secret_wo", attribute: rschema.StringAttribute{Optional: true, WriteOnly: true}},
		"secret_wo_version": {name: "secret_wo_version", attribute: rschema.Int64Attribute{Optional: true}},
		"config": {name: "config", attribute: rschema.SingleNestedAttribute{
			Required: true,
			Attributes: map[string]rschema.Attribute{
				"key_id":         rschema.StringAttribute{Optional: true},
				"key":            rschema.StringAttribute{Optional: true, Sensitive: true},
				"key_wo":         rschema.StringAttribute{Optional: true, WriteOnly: true},
				"key_wo_version": rschema.Int64Attribute{Optional: true},
			},
		}},
	}

	rendered := arguments(ctx, attributes, "", knownPaths{requiredSecrets: []string{"secret"}})

	// A secret the API requires is required in one form or the other, which the
	// schema cannot say; the definition does.
	require.Contains(t, rendered, `secret_wo         = "<secret>"`)
	require.Contains(t, rendered, "secret_wo_version = 1")
	require.NotContains(t, rendered, `secret            =`)

	// A block that requires nothing shows everything it accepts, a secret in its
	// write-only form only.
	require.Contains(t, rendered, `key_wo         = "<key>"`)
	require.NotContains(t, rendered, `key            =`)
}

// TestIdsLookLikeIdsWhereTheyAreOne covers the difference between an argument
// pointing at another object and one that merely ends in "_id".
func TestIdsLookLikeIdsWhereTheyAreOne(t *testing.T) {
	ctx := context.Background()

	attributes := map[string]exampleAttribute{
		"group_id": {name: "group_id", attribute: rschema.StringAttribute{Required: true}},
		"config": {name: "config", attribute: rschema.SingleNestedAttribute{
			Required:   true,
			Attributes: map[string]rschema.Attribute{"key_id": rschema.StringAttribute{Required: true}},
		}},
	}

	rendered := arguments(ctx, attributes, "", knownPaths{})

	require.Contains(t, rendered, `group_id = "`+idExample+`"`, "a reference is worth showing as one")
	require.Contains(t, rendered, `key_id = "<key_id>"`, "an access key is not an object in this API")
}

// TestGeneratedExamplesAreRewrittenAndHandWrittenOnesAreNot is the property that
// makes generating examples worth doing: a generated one follows the schema, so a
// spec change fixes the documentation instead of quietly falsifying it, while
// anything somebody wrote survives untouched.
func TestGeneratedExamplesAreRewrittenAndHandWrittenOnesAreNot(t *testing.T) {
	dir := t.TempDir()

	fresh := filepath.Join(dir, "resource.tf")

	result, err := writeExample(fresh, "resource \"a\" \"b\" {}\n")
	require.NoError(t, err)
	require.Equal(t, written, result)

	// One line of provenance, and it says what deleting it does. It is a Terraform
	// comment, so the example is still a file terraform fmt accepts.
	content, err := os.ReadFile(fresh)
	require.NoError(t, err)
	require.Equal(t, generatedMarker+"\nresource \"a\" \"b\" {}\n", string(content))
	require.True(t, strings.HasPrefix(generatedMarker, "#"))

	// The same example again is the same file, and a changed one is rewritten.
	result, err = writeExample(fresh, "resource \"a\" \"b\" {}\n")
	require.NoError(t, err)
	require.Equal(t, refreshed, result)

	result, err = writeExample(fresh, "resource \"a\" \"b\" {\n  name = \"moved\"\n}\n")
	require.NoError(t, err)
	require.Equal(t, refreshed, result)

	content, err = os.ReadFile(fresh)
	require.NoError(t, err)
	require.Contains(t, string(content), `name = "moved"`, "the schema moved, so the example did")

	// An example that does not open with the marker belongs to whoever wrote it —
	// which is how examples/provider/provider.tf survives every run.
	own := filepath.Join(dir, "own.tf")
	require.NoError(t, os.WriteFile(own, []byte("# mine\nresource \"a\" \"b\" {}\n"), 0o644))

	result, err = writeExample(own, "resource \"generated\" \"x\" {}\n")
	require.NoError(t, err)
	require.Equal(t, kept, result)

	content, err = os.ReadFile(own)
	require.NoError(t, err)
	require.Equal(t, "# mine\nresource \"a\" \"b\" {}\n", string(content))
}

// TestTheProviderExampleIsTheOneNobodyGenerates covers the escape hatch in the
// tree rather than in a temporary directory: a `terraform` block is not a shape
// any object's schema has, so that example is written by hand and carries no
// marker.
func TestTheProviderExampleIsTheOneNobodyGenerates(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", "examples", "provider", "provider.tf"))
	require.NoError(t, err)
	require.NotContains(t, string(content), generatedMarker)
}

// TestEveryObjectHasAnExample is what keeps the committed examples in step with
// the provider: a new object arrives with a page of its own, and a page with no
// example is what this generator exists to prevent.
func TestEveryObjectHasAnExample(t *testing.T) {
	for _, definition := range registry.Resources() {
		dir := filepath.Join("..", "..", "examples", "resources", provider.TypeName+"_"+definition.Name)

		for _, base := range []string{"resource.tf", "import-by-string-id.tf", "import-by-identity.tf", "import.sh"} {
			_, err := os.Stat(filepath.Join(dir, base))
			require.NoError(t, err, "%s has no %s; run make examples", definition.Name, base)
		}
	}

	for _, definition := range registry.Resources() {
		if !definition.List.Supported() {
			continue
		}

		path := filepath.Join("..", "..", "examples", "list-resources", provider.TypeName+"_"+definition.Name, "list-resource.tfquery.hcl")

		_, err := os.Stat(path)
		require.NoError(t, err, "%s has no list-resource.tfquery.hcl; run make examples", definition.Name)
	}

	for _, definition := range registry.DataSources() {
		path := filepath.Join("..", "..", "examples", "data-sources", provider.TypeName+"_"+definition.Name, "data-source.tf")

		_, err := os.Stat(path)
		require.NoError(t, err, "%s has no data-source.tf; run make examples", definition.Name)
	}
}

// TestListExampleNamesTheParent covers the three shapes a `list` block comes in:
// nothing to say, a parent to name, and a filter the API takes, which is shown
// but left commented out so the example still finds everything.
func TestListExampleNamesTheParent(t *testing.T) {
	ctx := context.Background()

	plain := genresource.Definition{
		Name:   "thing",
		Schema: func(context.Context) rschema.Schema { return rschema.Schema{} },
		Read:   genresource.Operation{Method: "GET", Path: "/things/{id}"},
		List:   genresource.Operation{Method: "GET", Path: "/things"},
	}

	schema, err := listResourceSchema(ctx, plain)
	require.NoError(t, err)
	require.NotContains(t, schema, genresource.OperatingTenantAttribute)
	require.Equal(t, "list \"netskopebwan_thing\" \"example\" {\n  provider = netskopebwan\n}\n",
		listExample(ctx, "netskopebwan_thing", plain, schema))

	nested := plain
	nested.Read = genresource.Operation{Method: "GET", Path: "/parents/{parent_id}/things"}
	nested.List = nested.Read
	nested.ListFilter = true

	schema, err = listResourceSchema(ctx, nested)
	require.NoError(t, err)

	example := listExample(ctx, "netskopebwan_thing", nested, schema)
	require.Contains(t, example, "  config {\n    parent_id = \"6501f0c2e4b0a1b2c3d4e5f6\"\n    # filter = ")
}

func TestSidebarTitlesDropTheKindOfPage(t *testing.T) {
	for title, want := range map[string]string{
		"netskopebwan_segment Resource - netskopebwan":      "netskopebwan_segment",
		"netskopebwan_segment List Resource - netskopebwan": "netskopebwan_segment",
		"netskopebwan_segment Data Source - netskopebwan":   "netskopebwan_segment",
	} {
		require.Equal(t, want, titleOf(`page_title: "`+title+`"`, "x.md"), title)
	}
}
