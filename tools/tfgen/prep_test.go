package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func parse(t *testing.T, document string) map[string]any {
	t.Helper()

	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(document), &doc))

	return doc
}

func runPrepOn(t *testing.T, document string) (map[string]any, []string) {
	t.Helper()

	doc := parse(t, document)
	prep := NewPrep(doc)
	prep.Run()

	return doc, prep.Warnings
}

func schema(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()

	schemas, ok := nestedMap(doc, "components", "schemas")
	require.True(t, ok, "document has no component schemas")

	out, ok := schemas[name].(map[string]any)
	require.True(t, ok, "no component schema named %q", name)

	return out
}

func TestPrepCollapsesOneOfIntoObjectUnion(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  schemas:
    Ipv4:
      type: object
      required: [ipv4, name]
      additionalProperties: false
      properties:
        ipv4: {type: string}
        name: {type: string}
    Fqdn:
      type: object
      required: [fqdn, name]
      properties:
        fqdn: {type: string}
        name: {type: string}
    Monitor:
      type: object
      required: [id]
      properties:
        id: {type: string}
      oneOf:
        - $ref: '#/components/schemas/Ipv4'
        - $ref: '#/components/schemas/Fqdn'
`)

	require.Empty(t, warnings)

	monitor := schema(t, doc, "Monitor")
	require.Equal(t, "object", monitor["type"])
	require.NotContains(t, monitor, "oneOf")
	require.NotContains(t, monitor, "additionalProperties")

	properties, _ := monitor["properties"].(map[string]any)
	require.NotNil(t, properties)

	// The object keeps what it declared beside the composition, and gains a block
	// per form named after the component the form came from.
	require.Contains(t, properties, "id")
	require.ElementsMatch(t, []string{"id", "ipv4", "fqdn"}, slices.Sorted(maps.Keys(properties)))
	require.ElementsMatch(t, []string{"id"}, stringList(monitor["required"]),
		"a form cannot be required: which one is set is the choice being made")

	ipv4, _ := properties["ipv4"].(map[string]any)
	require.Equal(t, "object", ipv4["type"])
	require.ElementsMatch(t, []string{"ipv4", "name"}, slices.Sorted(maps.Keys(ipv4["properties"].(map[string]any))))
	require.ElementsMatch(t, []string{"ipv4", "name"}, stringList(ipv4["required"]),
		"inside a form, the API's own requirements still hold")

	// The marker is what lets the registry find the blocks again in the generated
	// code specification.
	require.Contains(t, stringOr(ipv4["description"]), VariantBlockDescriptionSuffix)

	fqdn, _ := properties["fqdn"].(map[string]any)
	require.ElementsMatch(t, []string{"fqdn", "name"}, slices.Sorted(maps.Keys(fqdn["properties"].(map[string]any))))
}

// A form the API writes through a component of its own — the PagerDuty channel
// created with a routing key and read back without one — has to land in the same
// block as the form read back, or the resource has a block nobody reads and one
// nobody can set.
func TestPrepNamesARequestFormAfterTheFormReadBack(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  schemas:
    ChannelEmail:
      type: object
      properties:
        receivers: {type: array, items: {type: string}}
    ChannelPagerDuty:
      type: object
      readOnly: true
    ChannelPagerDutyCreate:
      type: object
      properties:
        routing_key: {type: string, writeOnly: true}
    Channel:
      type: object
      properties:
        config:
          oneOf:
            - $ref: '#/components/schemas/ChannelEmail'
            - $ref: '#/components/schemas/ChannelPagerDuty'
    ChannelCreate:
      type: object
      properties:
        config:
          oneOf:
            - $ref: '#/components/schemas/ChannelEmail'
            - $ref: '#/components/schemas/ChannelPagerDutyCreate'
`)

	require.Empty(t, warnings)

	for _, name := range []string{"Channel", "ChannelCreate"} {
		properties, _ := schema(t, doc, name)["properties"].(map[string]any)
		config, _ := properties["config"].(map[string]any)
		forms, _ := config["properties"].(map[string]any)

		require.ElementsMatch(t, []string{"email", "pager_duty"}, slices.Sorted(maps.Keys(forms)), name)
	}
}

// TestPrepNamesBlocksFromTheDiscriminatorMapping covers the case the spec names
// itself: a discriminator says which value selects which form, so the blocks take
// those values as their names.
func TestPrepNamesBlocksFromTheDiscriminatorMapping(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  schemas:
    Wanlink:
      type: object
      required: [type]
      properties:
        type: {type: string, enum: [wanlink]}
        frequency: {type: integer}
    Overlay:
      type: object
      required: [type]
      properties:
        type: {type: string, enum: [overlay]}
        private: {type: boolean}
    Tag:
      oneOf:
        - $ref: '#/components/schemas/Wanlink'
        - $ref: '#/components/schemas/Overlay'
      discriminator:
        propertyName: type
        mapping:
          wanlink: '#/components/schemas/Wanlink'
          overlay: '#/components/schemas/Overlay'
`)

	require.Empty(t, warnings)

	tag := schema(t, doc, "Tag")
	require.NotContains(t, tag, "discriminator")

	properties, _ := tag["properties"].(map[string]any)
	require.ElementsMatch(t, []string{"wanlink", "overlay"}, slices.Sorted(maps.Keys(properties)))

	// Each form keeps its own fields, so a frequency is only settable on the form
	// that has one.
	wanlinkBlock, _ := properties["wanlink"].(map[string]any)
	require.Contains(t, wanlinkBlock["properties"], "frequency")
	require.NotContains(t, wanlinkBlock["properties"], "private")

	overlayBlock, _ := properties["overlay"].(map[string]any)
	require.Contains(t, overlayBlock["properties"], "private")
	require.NotContains(t, overlayBlock["properties"], "frequency")

	// Splitting must not rewrite the variants themselves: they are still referenced
	// elsewhere in the document.
	wanlink := schema(t, doc, "Wanlink")
	wanlinkProperties, _ := wanlink["properties"].(map[string]any)
	wanlinkType, _ := wanlinkProperties["type"].(map[string]any)
	require.Equal(t, []string{"wanlink"}, anyStrings(wanlinkType["enum"]))
	require.NotContains(t, stringOr(wanlink["description"]), VariantBlockDescriptionSuffix)
}

func TestPrepDropsScalarVariantOfMixedUnion(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  schemas:
    Probe:
      type: object
      properties:
        http:
          type: array
          items:
            oneOf:
              - type: object
                properties:
                  ip: {type: string}
              - type: string
`)

	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "only the object form is exposed")

	probe := schema(t, doc, "Probe")
	properties, _ := probe["properties"].(map[string]any)
	http, _ := properties["http"].(map[string]any)
	items, _ := http["items"].(map[string]any)

	require.Equal(t, "object", items["type"])
	require.NotContains(t, items, "oneOf")
	require.Contains(t, items["properties"], "ip")
}

func TestPrepKeepsNullableAnyOfForTheGenerator(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  schemas:
    Thing:
      type: object
      properties:
        name:
          anyOf:
            - type: string
            - type: "null"
`)

	require.Empty(t, warnings)

	thing := schema(t, doc, "Thing")
	properties, _ := thing["properties"].(map[string]any)
	name, _ := properties["name"].(map[string]any)

	require.Contains(t, name, "anyOf", "a single variant next to null is how the spec spells nullable")
}

func TestPrepTypesUntypedSchemaAsJSONString(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  schemas:
    Template:
      type: object
      properties:
        device_config_raw: {}
        described:
          description: The device configuration.
`)

	require.Empty(t, warnings)

	template := schema(t, doc, "Template")
	properties, _ := template["properties"].(map[string]any)

	wantMarker := RawJSONDescriptionSuffix

	raw, _ := properties["device_config_raw"].(map[string]any)
	require.Equal(t, "string", raw["type"])
	require.Equal(t, wantMarker, stringOr(raw["description"]))

	// An existing description is kept, with the marker appended.
	described, _ := properties["described"].(map[string]any)
	require.Equal(t, "string", described["type"])
	require.Equal(t, "The device configuration. "+wantMarker, stringOr(described["description"]))
}

func TestPrepDocumentsEnumValues(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  schemas:
    Gateway:
      type: object
      properties:
        model:
          type: string
          enum: [NSGVirtual, NSG100W]
        protocol:
          type: string
          description: Protocol Enum
          enum: [TCP, UDP]
`)

	require.Empty(t, warnings)

	gateway := schema(t, doc, "Gateway")
	properties, _ := gateway["properties"].(map[string]any)

	model, _ := properties["model"].(map[string]any)
	require.Equal(t, "Must be one of: `NSG100W`, `NSGVirtual`.", stringOr(model["description"]))

	// An existing description is kept, with the allowed values appended.
	protocol, _ := properties["protocol"].(map[string]any)
	require.Equal(t, "Protocol Enum Must be one of: `TCP`, `UDP`.", stringOr(protocol["description"]))
}

// The values are listed alphabetically whatever order the API declared them in,
// so a build that emits the same enum in another order does not rewrite the docs.
func TestPrepDocumentsEnumValuesAlphabetically(t *testing.T) {
	for _, declared := range [][]any{{"c", "a", "b"}, {"b", "c", "a"}} {
		schema := map[string]any{"type": "string", "enum": declared}

		(&Prep{}).documentEnum(schema, "loc")

		require.Equal(t, "Must be one of: `a`, `b`, `c`.", stringOr(schema["description"]))
		require.Equal(t, declared, schema["enum"], "the enum itself is left as declared")
	}
}

// TestPrepDocumentsEnumValuesOnce covers a schema reached twice, which is what a
// discriminated branch is: the tags' `type` read "Must be one of: `wanlink`. Must
// be one of: `wanlink`." once the discriminator moved onto the object itself.
func TestPrepDocumentsEnumValuesOnce(t *testing.T) {
	schema := map[string]any{"type": "string", "description": "Kind", "enum": []any{"wanlink"}}

	prep := &Prep{}
	prep.documentEnum(schema, "first")
	prep.documentEnum(schema, "second")

	require.Equal(t, "Kind Must be one of: `wanlink`.", stringOr(schema["description"]))
}

func TestPrepRenamesDashedPathParameters(t *testing.T) {
	doc, warnings := runPrepOn(t, `
paths:
  /address-groups/{group-id}/address-objects/{id}:
    get:
      parameters:
        - {name: group-id, in: path, schema: {type: string}}
        - {name: id, in: path, schema: {type: string}}
        - {name: sort-by, in: query, schema: {type: string}}
`)

	require.Empty(t, warnings)

	paths, _ := doc["paths"].(map[string]any)
	require.Contains(t, paths, "/address-groups/{group_id}/address-objects/{id}")
	require.NotContains(t, paths, "/address-groups/{group-id}/address-objects/{id}")

	item, _ := paths["/address-groups/{group_id}/address-objects/{id}"].(map[string]any)
	operation, _ := item["get"].(map[string]any)
	parameters, _ := operation["parameters"].([]any)

	var names []string

	for _, parameter := range parameters {
		asMap, _ := parameter.(map[string]any)
		name, _ := asMap["name"].(string)
		names = append(names, name)
	}

	// Only path parameters become attribute names, so a query parameter keeps
	// the name the API expects on the wire.
	require.Equal(t, []string{"group_id", "id", "sort-by"}, names)
}

// TestPrepInlinesSharedParameters covers a spec declaring the collection
// parameters once, as components: what reads a parameter by its name and `in`
// has to see it on the operation, and each operation needs a copy of its own,
// since later steps rewrite parameters in place.
func TestPrepInlinesSharedParameters(t *testing.T) {
	doc, warnings := runPrepOn(t, `
components:
  parameters:
    SearchFilter: {name: filter, in: query, schema: {type: string}}
    GroupID: {name: group-id, in: path, required: true, schema: {type: string}}
paths:
  /groups/{group-id}/things:
    get:
      parameters:
        - $ref: '#/components/parameters/GroupID'
        - $ref: '#/components/parameters/SearchFilter'
  /others:
    get:
      parameters:
        - $ref: '#/components/parameters/SearchFilter'
        - $ref: '#/components/parameters/Missing'
`)

	require.Equal(t, []string{`get /others: unresolved parameter $ref "#/components/parameters/Missing", left as-is`}, warnings)

	parametersOf := func(path string) []any {
		item, _ := doc["paths"].(map[string]any)[path].(map[string]any)
		operation, _ := item["get"].(map[string]any)
		parameters, _ := operation["parameters"].([]any)

		return parameters
	}

	things := parametersOf("/groups/{group_id}/things")
	require.Len(t, things, 2)
	require.Equal(t, "group_id", things[0].(map[string]any)["name"], "an inlined path parameter is renamed like any other")
	require.Equal(t, "filter", things[1].(map[string]any)["name"])

	others := parametersOf("/others")
	require.Equal(t, "query", others[0].(map[string]any)["in"])
	require.Contains(t, others[1], "$ref")

	others[0].(map[string]any)["name"] = "changed"
	require.Equal(t, "filter", things[1].(map[string]any)["name"], "operations share no parameter object")
}

func TestPrepDropClearsTheWayForARename(t *testing.T) {
	doc := parse(t, `
components:
  schemas:
    CustomApp:
      type: object
      required: [name]
      properties:
        name: {type: string}
        definitions: {type: array, items: {type: string}}
        definitions_v2: {type: array, items: {type: string}}
`)

	prep := NewPrep(doc)
	prep.Drop("definitions")
	prep.Rename("definitions_v2", "definitions")
	prep.Run()

	require.Empty(t, prep.Warnings)

	customApp := schema(t, doc, "CustomApp")
	properties, _ := customApp["properties"].(map[string]any)

	require.ElementsMatch(t, []string{"name", "definitions"}, slices.Sorted(maps.Keys(properties)))
}

func TestPrepDropRemovesTheFieldFromRequired(t *testing.T) {
	doc := parse(t, `
components:
  schemas:
    Thing:
      type: object
      required: [name, legacy]
      properties:
        name: {type: string}
        legacy: {type: string}
`)

	prep := NewPrep(doc)
	prep.Drop("legacy")
	prep.Run()

	thing := schema(t, doc, "Thing")
	require.Equal(t, []string{"name"}, stringList(thing["required"]))
}

func TestPrepReportsAllOf(t *testing.T) {
	_, warnings := runPrepOn(t, `
components:
  schemas:
    Thing:
      allOf:
        - type: object
          properties:
            name: {type: string}
`)

	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "allOf is not collapsed")
}

func TestPrepSurvivesRecursiveRef(t *testing.T) {
	_, warnings := runPrepOn(t, `
components:
  schemas:
    Node:
      type: object
      properties:
        child: {$ref: '#/components/schemas/Node'}
      oneOf:
        - $ref: '#/components/schemas/Node'
        - type: object
          properties:
            leaf: {type: string}
`)

	require.NotEmpty(t, warnings)
	require.Contains(t, warnings[0], "refers to itself")
}

// A monitor's trigger is a tree of and/or/not nodes, each holding more triggers.
// Terraform cannot type a value that contains itself, and the generator would
// follow the cycle until it overflowed, so the whole tree is one JSON document —
// while what refers to the cycle without being part of it stays typed.
func TestPrepExposesARecursiveSchemaAsAJSONDocument(t *testing.T) {
	doc, warnings := runPrepOn(t, `
paths:
  /monitors/{id}:
    get:
      responses:
        "200":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Monitor'}
components:
  schemas:
    Monitor:
      type: object
      properties:
        name: {type: string}
        trigger: {$ref: '#/components/schemas/Trigger'}
        severity: {$ref: '#/components/schemas/Severity'}
    Severity:
      type: string
      enum: [LOW, HIGH]
    Trigger:
      description: Recursive trigger tree.
      oneOf:
        - $ref: '#/components/schemas/And'
        - $ref: '#/components/schemas/Leaf'
    And:
      type: object
      properties:
        and:
          type: array
          items: {$ref: '#/components/schemas/Trigger'}
    Leaf:
      type: object
      properties:
        metric: {type: string}
`)

	// Trigger and And are each on the cycle; Leaf only hangs off it.
	require.Len(t, warnings, 2)
	require.Contains(t, warnings[0], "components.schemas.And: refers to itself")
	require.Contains(t, warnings[1], "components.schemas.Trigger: refers to itself")

	properties, _ := schema(t, doc, "Monitor")["properties"].(map[string]any)

	trigger, _ := properties["trigger"].(map[string]any)
	require.Equal(t, map[string]any{
		"type":        "string",
		"description": "Recursive trigger tree. " + RawJSONDescriptionSuffix,
	}, trigger)

	severity, _ := properties["severity"].(map[string]any)
	require.Equal(t, "#/components/schemas/Severity", severity["$ref"], "a schema that does not recur keeps its type")

	name, _ := properties["name"].(map[string]any)
	require.Equal(t, "string", name["type"])
}

// runPrepClaiming is prep as `tfgen prep` runs it for a configuration that binds
// variants of a path to Terraform types of their own.
func runPrepClaiming(t *testing.T, document string, claims map[string][]string) (map[string]any, []string) {
	t.Helper()

	doc := parse(t, document)
	prep := NewPrep(doc)

	for _, path := range slices.Sorted(maps.Keys(claims)) {
		for _, name := range claims[path] {
			prep.Claim(path, name)
		}
	}

	prep.Run()

	return doc, prep.Warnings
}

func variantMetadataOf(t *testing.T, doc map[string]any, path string) map[string]any {
	t.Helper()

	paths, _ := doc["paths"].(map[string]any)

	item, ok := paths[path].(map[string]any)
	require.True(t, ok, "no path %q; the document has %v", path, slices.Sorted(maps.Keys(paths)))

	out, ok := item[VariantExtension].(map[string]any)
	require.True(t, ok, "path %q carries no %s", path, VariantExtension)

	return out
}

// The BWAN spec nests the choice between the four kinds of tag inside the tag's
// `config`, and names the kinds through a discriminator mapping without any
// branch declaring the `type` the mapping selects on. Both halves have to reach
// the runtime: where the kind is written on an object it reads back, and how to
// write the kind on an object it creates.
func TestPrepTakesAVariantSelectedByANestedDiscriminator(t *testing.T) {
	doc, warnings := runPrepClaiming(t, `
paths:
  /overlay-tags:
    get:
      responses:
        "200":
          content:
            application/json:
              schema:
                type: object
                properties:
                  data:
                    type: array
                    items: {$ref: '#/components/schemas/OverlayTag'}
    post:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/OverlayTagCreate'}
      responses:
        "201":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/OverlayTag'}
components:
  schemas:
    OverlayTagWanlinkConfig:
      type: object
      properties:
        wan_link_frequency: {type: integer}
    OverlayTagOverlayConfig:
      type: object
      properties:
        overlay_private: {type: boolean}
    OverlayTagConfig:
      oneOf:
        - $ref: '#/components/schemas/OverlayTagWanlinkConfig'
        - $ref: '#/components/schemas/OverlayTagOverlayConfig'
      discriminator:
        propertyName: type
        mapping:
          wanlink: '#/components/schemas/OverlayTagWanlinkConfig'
          overlay: '#/components/schemas/OverlayTagOverlayConfig'
    OverlayTag:
      type: object
      required: [id, name, config]
      properties:
        id: {type: string, readOnly: true}
        name: {type: string}
        config: {$ref: '#/components/schemas/OverlayTagConfig'}
    OverlayTagCreate:
      type: object
      required: [name, config]
      properties:
        name: {type: string}
        config: {$ref: '#/components/schemas/OverlayTagConfig'}
`, map[string][]string{"/overlay-tags": {"wanlink", "overlay"}})

	require.Empty(t, warnings)

	// The discriminator is reported where the runtime will look for it: on the
	// object it recognises, which is the tag rather than the tag's config, and
	// element by element for the collection the same path lists.
	require.Equal(t, map[string]any{
		"name":          "wanlink",
		"discriminator": "config.type",
		"value":         "wanlink",
		"match":         []any{"wan_link_frequency"},
		"wrapper":       "config",
		"wrapped":       []any{"wan_link_frequency"},
		"implied":       false,
	}, variantMetadataOf(t, doc, "/overlay-tags@wanlink"))

	require.Equal(t, "config.type", variantMetadataOf(t, doc, "/overlay-tags@overlay")["discriminator"])
	require.Equal(t, "overlay", variantMetadataOf(t, doc, "/overlay-tags@overlay")["value"])

	// The branch is lifted out of the config it arrived in, and the discriminator
	// goes with it: this Terraform type is the wanlink kind, so a practitioner
	// writing `config = { type = "wanlink" }` would only be repeating the resource
	// name back. The runtime writes both from the metadata above.
	for _, name := range []string{"OverlayTagWanlink", "OverlayTagCreateWanlink"} {
		object := schema(t, doc, name)
		properties, _ := object["properties"].(map[string]any)

		require.Contains(t, properties, "wan_link_frequency", name)
		require.NotContains(t, properties, "config", name)
		require.NotContains(t, properties, "type", name)
		require.NotContains(t, properties, "overlay_private", name)

		require.Contains(t, stringList(object["required"]), "name", name)
		require.NotContains(t, stringList(object["required"]), "config", name)
		require.NotContains(t, stringList(object["required"]), "type", name)
	}

	// The other kind is hoisted into its own copy, not into this one.
	overlay, _ := schema(t, doc, "OverlayTagOverlay")["properties"].(map[string]any)
	require.Contains(t, overlay, "overlay_private")
	require.NotContains(t, overlay, "wan_link_frequency")
}

// The spec has since put the kind of tag back on the tag itself. The branch then
// declares its own `type`, and the Terraform type already says which kind it is,
// so the property goes the way it went from inside a wrapper: out of the schema,
// recorded as implied so the runtime writes it back into a request.
func TestPrepHidesADiscriminatorOnTheObjectItself(t *testing.T) {
	doc, warnings := runPrepClaiming(t, `
paths:
  /tags:
    get:
      responses:
        "200":
          content:
            application/json:
              schema:
                type: object
                properties:
                  data:
                    type: array
                    items: {$ref: '#/components/schemas/Tag'}
    post:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/TagCreate'}
      responses:
        "201":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Tag'}
components:
  schemas:
    WanlinkTag:
      type: object
      required: [id, name, type]
      properties:
        id: {type: string, readOnly: true}
        name: {type: string}
        type: {type: string, enum: [wanlink]}
        frequency: {type: integer}
    OverlayTag:
      type: object
      required: [id, name, type]
      properties:
        id: {type: string, readOnly: true}
        name: {type: string}
        type: {type: string, enum: [overlay]}
    Tag:
      oneOf:
        - $ref: '#/components/schemas/WanlinkTag'
        - $ref: '#/components/schemas/OverlayTag'
      discriminator:
        propertyName: type
        mapping:
          wanlink: '#/components/schemas/WanlinkTag'
          overlay: '#/components/schemas/OverlayTag'
    WanlinkTagCreate:
      type: object
      required: [name, type]
      properties:
        name: {type: string}
        type: {type: string, enum: [wanlink]}
        frequency: {type: integer}
    OverlayTagCreate:
      type: object
      required: [name, type]
      properties:
        name: {type: string}
        type: {type: string, enum: [overlay]}
    TagCreate:
      oneOf:
        - $ref: '#/components/schemas/WanlinkTagCreate'
        - $ref: '#/components/schemas/OverlayTagCreate'
      discriminator:
        propertyName: type
        mapping:
          wanlink: '#/components/schemas/WanlinkTagCreate'
          overlay: '#/components/schemas/OverlayTagCreate'
`, map[string][]string{"/tags": {"wanlink", "overlay"}})

	require.Empty(t, warnings)

	require.Equal(t, map[string]any{
		"name":          "wanlink",
		"discriminator": "type",
		"value":         "wanlink",
		"match":         []any{"frequency"},
		"wrapper":       "",
		"wrapped":       []any{},
		"implied":       true,
	}, variantMetadataOf(t, doc, "/tags@wanlink"))

	for _, name := range []string{"TagWanlink", "TagCreateWanlink", "TagOverlay", "TagCreateOverlay"} {
		object := schema(t, doc, name)
		properties, _ := object["properties"].(map[string]any)

		require.Contains(t, properties, "name", name)
		require.NotContains(t, properties, "type", name)
		require.NotContains(t, stringList(object["required"]), "type", name)
		require.Contains(t, stringList(object["required"]), "name", name)
	}

	wanlink, _ := schema(t, doc, "TagWanlink")["properties"].(map[string]any)
	require.Contains(t, wanlink, "frequency")
}

// A wrapper is only hoisted where what comes out of it can be told from what is
// already there. Anything else keeps the shape the API declared, because a schema
// that has quietly merged two fields into one is worse than a schema with a
// redundant level in it.
func TestPrepLeavesACollidingWrapperAlone(t *testing.T) {
	doc, warnings := runPrepClaiming(t, `
paths:
  /overlay-tags:
    get:
      responses:
        "200":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/OverlayTag'}
components:
  schemas:
    OverlayTagWanlinkConfig:
      type: object
      properties:
        name: {type: string}
    OverlayTagOverlayConfig:
      type: object
      properties:
        overlay_private: {type: boolean}
    OverlayTagConfig:
      oneOf:
        - $ref: '#/components/schemas/OverlayTagWanlinkConfig'
        - $ref: '#/components/schemas/OverlayTagOverlayConfig'
      discriminator:
        propertyName: type
        mapping:
          wanlink: '#/components/schemas/OverlayTagWanlinkConfig'
          overlay: '#/components/schemas/OverlayTagOverlayConfig'
    OverlayTag:
      type: object
      required: [name, config]
      properties:
        name: {type: string}
        config: {$ref: '#/components/schemas/OverlayTagConfig'}
`, map[string][]string{"/overlay-tags": {"wanlink"}})

	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], `cannot hoist "config"`)
	require.Contains(t, warnings[0], `both declare "name"`)

	// Wrapped in the schema and no wrapper in the metadata: the two halves have to
	// agree, or the runtime would unwrap something that was never wrapped.
	properties, _ := schema(t, doc, "OverlayTagWanlink")["properties"].(map[string]any)
	require.Contains(t, properties, "config")

	require.Empty(t, variantMetadataOf(t, doc, "/overlay-tags@wanlink")["wrapper"])
}

// A branch named after anything other than a discriminator mapping is left
// alone: the name is not a value the API would recognise.
func TestPrepInventsNoDiscriminatorValueForAnUnmappedBranch(t *testing.T) {
	doc, warnings := runPrepClaiming(t, `
paths:
  /monitors:
    get:
      responses:
        "200":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Monitor'}
components:
  schemas:
    Fqdn:
      type: object
      required: [fqdn]
      properties:
        fqdn: {type: string}
    Ipv4:
      type: object
      required: [ipv4]
      properties:
        ipv4: {type: string}
    Monitor:
      oneOf:
        - $ref: '#/components/schemas/Fqdn'
        - $ref: '#/components/schemas/Ipv4'
`, map[string][]string{"/monitors": {"fqdn"}})

	require.Empty(t, warnings)

	metadata := variantMetadataOf(t, doc, "/monitors@fqdn")
	require.Empty(t, metadata["discriminator"])
	require.Empty(t, metadata["value"])
	require.Equal(t, []any{"fqdn"}, metadata["match"])

	// Nothing was hoisted either: with no value to write in its place, a
	// discriminator the runtime removed from a request could not be put back.
	require.Empty(t, metadata["wrapper"])

	properties, _ := schema(t, doc, "MonitorFqdn")["properties"].(map[string]any)
	require.NotContains(t, properties, "type")
}

// Every path the spec serves is either exposed or declined with a reason, so an
// endpoint the API adds is named on the next run instead of going unnoticed.
func TestPrepNamesEveryPathTheConfigurationDoesNotAccountFor(t *testing.T) {
	doc := parse(t, `
paths:
  /monitors: {get: {}}
  /monitors/{monitor-id}: {get: {}}
  /alerts: {get: {}}
  /site-commands: {post: {}}
  /brand-new: {get: {}}
`)

	prep := NewPrep(doc)
	prep.Account(
		[]string{"/monitors", "/monitors/{monitor_id}", "/site-commands"},
		map[string]string{
			"/alerts":        "history, not configuration",
			"/site-commands": "an action",
			"/gone":          "removed upstream since",
		},
	)
	prep.Run()

	require.Equal(t, []string{
		"/brand-new is in the spec, but generator_config.yml neither exposes it nor lists it in x_terraform_declined",
		"/site-commands is exposed, and also declined in x_terraform_declined: drop one of the two",
		"x_terraform_declined declines /gone, which the spec no longer has",
	}, prep.Warnings, "a dashed placeholder is compared in the form the configuration writes it")
}

// Without a configuration there is nothing to account against.
func TestPrepChecksNoCoverageWithoutAConfiguration(t *testing.T) {
	_, warnings := runPrepOn(t, `
paths:
  /monitors: {get: {}}
`)

	require.Empty(t, warnings)
}
