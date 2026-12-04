package main

import (
	"maps"
	"slices"
	"strings"
)

// A secret is a value the API takes and never gives back: a passphrase, a
// routing key, a cloud credential. Terraform's own practice for one is two
// arguments rather than one:
//
//   - the plain attribute, marked sensitive, which Terraform keeps out of plan
//     output and logs but still stores in state;
//   - a write-only `<name>_wo`, which Terraform 1.11 and later sends to the
//     provider and never stores at all, and so cannot compare with anything. Its
//     `<name>_wo_version` is the change Terraform can see: bumping it is what sends
//     a new value.
//
// Prep adds both companions next to every secret, so the HashiCorp generator maps
// them as attributes of the object the secret belongs to; the runtime makes them
// sensitive and write-only, because the generator has no way to say either.
const (
	// SecretDescriptionSuffix marks a secret either of whose two forms may be set.
	SecretDescriptionSuffix = "Hidden in plan output but stored in state; its write-only `_wo` " +
		"counterpart keeps it out of state as well."
	// RequiredSecretDescriptionSuffix marks a secret the API requires, so that
	// exactly one of its two forms has to be set.
	RequiredSecretDescriptionSuffix = "Hidden in plan output but stored in state; its write-only `_wo` " +
		"counterpart keeps it out of state as well, and exactly one of the two has to be set."

	writeOnlyDescription = "Write-only: sent to the API but never stored in plan or state, which " +
		"takes Terraform 1.11 or later. Change the matching `_wo_version` to send a new value."
	versionDescription = "Change it to send the write-only value again: Terraform keeps no copy of " +
		"that value to notice a change by. Never sent to the API."

	writeOnlySuffix = "_wo"
	versionSuffix   = "_wo_version"

	// readSuffix names the copy of a component that responses refer to, without the
	// secrets they never carry.
	readSuffix = VariantSeparator + "read"
)

// ClaimSecret records an attribute a resource declares a secret although the
// spec does not mark it writeOnly. The spec says "It is never returned." of
// several such fields in prose only.
func (p *Prep) ClaimSecret(claim secretClaim) {
	p.secrets = append(p.secrets, claim)
}

// markSecrets finds every secret — a property the spec marks writeOnly, or one a
// resource claims — and gives it its write-only companions.
func (p *Prep) markSecrets() {
	for _, claim := range p.secrets {
		p.claimSecret(claim)
	}

	p.walkObjects(p.doc, func(object map[string]any) {
		properties, _ := object["properties"].(map[string]any)

		for _, name := range slices.Sorted(maps.Keys(properties)) {
			property, ok := properties[name].(map[string]any)
			if !ok || property["writeOnly"] != true || isSecretCompanion(name) || isMarkedSecret(property) {
				continue
			}

			p.markSecret(object, properties, name, property)
		}
	})
}

// claimSecret marks the property a claim names writeOnly in every request body it
// is written through, which is all markSecrets needs to find it.
func (p *Prep) claimSecret(claim secretClaim) {
	paths, _ := p.doc["paths"].(map[string]any)
	segments := strings.Split(claim.Attribute, ".")
	found := false

	for _, operation := range claim.Operations {
		item, _ := paths[operation.Path].(map[string]any)
		method, _ := item[operation.Method].(map[string]any)
		body, _ := nestedMap(method, "requestBody", "content", "application/json", "schema")

		if property := p.propertyAt(body, segments); property != nil {
			property["writeOnly"] = true
			found = true
		}
	}

	if !found {
		p.warnf("resource %s declares %s a secret, but no request body it writes has that attribute", claim.Object, claim.Attribute)
	}
}

// propertyAt finds the property a Terraform attribute path names in a schema: a
// segment is a property, or the block standing for one form of a composed schema,
// named the way collapseComposition will name it. Nothing is normalised on the
// way, so the schemas are left for prep's own pass over them.
func (p *Prep) propertyAt(schema map[string]any, segments []string) map[string]any {
	schema = p.deref(schema)
	if schema == nil {
		return nil
	}

	if properties, ok := schema["properties"].(map[string]any); ok {
		if property, ok := properties[segments[0]].(map[string]any); ok {
			if len(segments) == 1 {
				return property
			}

			return p.propertyAt(property, segments[1:])
		}
	}

	key := compositionKey(schema)
	if key == "" || len(segments) == 1 {
		return nil
	}

	var (
		branches []map[string]any
		refs     []string
	)

	for _, entry := range anyMaps(schema[key]) {
		branch := p.deref(entry)
		if branch == nil || isNullSchema(branch) {
			continue
		}

		branches = append(branches, branch)
		refs = append(refs, stringOr(entry["$ref"]))
	}

	discriminator, byValue := discriminatorOf(schema)

	for i, name := range variantNames(branches, refs, byValue, discriminator) {
		if name == segments[0] {
			return p.propertyAt(branches[i], segments[1:])
		}
	}

	return nil
}

// deref follows $ref to the component it names, without normalising it.
func (p *Prep) deref(schema map[string]any) map[string]any {
	for range maxRefHops {
		name, ok := componentName(stringOr(schema["$ref"]))
		if !ok {
			return schema
		}

		schema, _ = p.schemas[name].(map[string]any)
	}

	return nil
}

func anyMaps(value any) []map[string]any {
	list, _ := value.([]any)
	out := make([]map[string]any, 0, len(list))

	for _, entry := range list {
		if asMap, ok := entry.(map[string]any); ok {
			out = append(out, asMap)
		}
	}

	return out
}

func isSecretCompanion(name string) bool {
	return strings.HasSuffix(name, writeOnlySuffix) || strings.HasSuffix(name, versionSuffix)
}

// isMarkedSecret reports whether a property already has its companions, which a
// component reached twice — a variant's clone and its source — would otherwise be
// given again.
func isMarkedSecret(property map[string]any) bool {
	description := stringOr(property["description"])

	return strings.HasSuffix(description, SecretDescriptionSuffix) || strings.HasSuffix(description, RequiredSecretDescriptionSuffix)
}

func (p *Prep) markSecret(object, properties map[string]any, name string, property map[string]any) {
	if property["type"] != "string" {
		p.warnf("secret %s is not a string, so it is left as it is", name)

		return
	}

	for _, companion := range []string{name + writeOnlySuffix, name + versionSuffix} {
		if _, taken := properties[companion]; taken {
			p.warnf("secret %s cannot be given a write-only form: %s is taken", name, companion)

			return
		}
	}

	description := stringOr(property["description"])
	required := slices.Contains(stringList(object["required"]), name)

	writeOnly, _ := deepCopy(property).(map[string]any)
	writeOnly["writeOnly"] = true
	writeOnly["description"] = strings.TrimSpace(description + " " + writeOnlyDescription)

	properties[name+writeOnlySuffix] = writeOnly
	properties[name+versionSuffix] = map[string]any{
		"type":        "integer",
		"writeOnly":   true,
		"description": versionDescription,
	}

	suffix := SecretDescriptionSuffix

	// Either form satisfies the API, so neither is required of the schema; the
	// runtime asks for exactly one of them instead.
	if required {
		suffix = RequiredSecretDescriptionSuffix

		setRequired(object, removedFromList(stringList(object["required"]), name))
	}

	property["writeOnly"] = true
	property["description"] = strings.TrimSpace(description + " " + suffix)
}

// walkObjects calls visit on every schema in value that declares properties.
func (p *Prep) walkObjects(value any, visit func(map[string]any)) {
	switch typed := value.(type) {
	case map[string]any:
		if _, ok := typed["properties"].(map[string]any); ok {
			visit(typed)
		}

		for _, key := range slices.Sorted(maps.Keys(typed)) {
			p.walkObjects(typed[key], visit)
		}
	case []any:
		for _, entry := range typed {
			p.walkObjects(entry, visit)
		}
	}
}

// separateResponses points every response at schemas without their writeOnly
// properties.
//
// The HashiCorp generator ignores writeOnly, so a component the API uses both ways
// — a webhook channel's config, written with its shared secret and read back
// without it — put the secret and its companions into every data source reading
// the object, as attributes that are always null, and made them computed on the
// resource, which a write-only attribute cannot be. A response that reaches such a
// component refers to a copy of it instead, named `<component>@read`, with the
// writeOnly properties gone.
func (p *Prep) separateResponses() {
	paths, ok := p.doc["paths"].(map[string]any)
	if !ok {
		return
	}

	reaches := map[string]bool{}

	for _, path := range slices.Sorted(maps.Keys(paths)) {
		item, _ := paths[path].(map[string]any)

		for _, method := range slices.Sorted(maps.Keys(item)) {
			operation, _ := item[method].(map[string]any)
			responses, _ := operation["responses"].(map[string]any)

			for _, code := range slices.Sorted(maps.Keys(responses)) {
				response, _ := responses[code].(map[string]any)
				content, _ := response["content"].(map[string]any)

				for _, mediaType := range slices.Sorted(maps.Keys(content)) {
					media, _ := content[mediaType].(map[string]any)

					if schema, ok := media["schema"].(map[string]any); ok {
						p.readable(schema, reaches)
					}
				}
			}
		}
	}
}

// readable strips writeOnly properties from schema in place, and repoints each
// reference reaching one at the copy of its target that has none.
func (p *Prep) readable(schema map[string]any, reaches map[string]bool) {
	if name, ok := componentName(stringOr(schema["$ref"])); ok {
		if p.reachesWriteOnly(name, reaches, map[string]bool{}) {
			schema["$ref"] = componentRef(p.readComponent(name, reaches))
		}

		return
	}

	if properties, ok := schema["properties"].(map[string]any); ok {
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			property, _ := properties[name].(map[string]any)

			if property["writeOnly"] == true {
				delete(properties, name)
				setRequired(schema, removedFromList(stringList(schema["required"]), name))

				continue
			}

			if property != nil {
				p.readable(property, reaches)
			}
		}
	}

	for _, key := range schemaChildKeys {
		if child, ok := schema[key].(map[string]any); ok {
			p.readable(child, reaches)
		}
	}

	for _, key := range schemaListKeys {
		list, _ := schema[key].([]any)

		for _, entry := range list {
			if child, ok := entry.(map[string]any); ok {
				p.readable(child, reaches)
			}
		}
	}
}

// readComponent returns the name of the response copy of a component, making it
// the first time it is asked for.
func (p *Prep) readComponent(name string, reaches map[string]bool) string {
	target := name + readSuffix
	if _, exists := p.schemas[target]; exists {
		return target
	}

	clone, _ := deepCopy(p.schemas[name]).(map[string]any)
	p.schemas[target] = clone
	p.readable(clone, reaches)

	return target
}

// reachesWriteOnly reports whether a component, or one it refers to, declares a
// writeOnly property.
func (p *Prep) reachesWriteOnly(name string, memo, visiting map[string]bool) bool {
	if result, ok := memo[name]; ok {
		return result
	}

	if visiting[name] {
		return false
	}

	visiting[name] = true

	found := false

	p.walkSchema(p.schemas[name], func(node map[string]any) bool {
		if ref, ok := componentName(stringOr(node["$ref"])); ok && p.reachesWriteOnly(ref, memo, visiting) {
			found = true
		}

		properties, _ := node["properties"].(map[string]any)
		for _, property := range properties {
			if asMap, ok := property.(map[string]any); ok && asMap["writeOnly"] == true {
				found = true
			}
		}

		return !found
	})

	memo[name] = found

	return found
}

// walkSchema calls visit on every map under value until visit returns false.
func (p *Prep) walkSchema(value any, visit func(map[string]any) bool) bool {
	switch typed := value.(type) {
	case map[string]any:
		if !visit(typed) {
			return false
		}

		for _, key := range slices.Sorted(maps.Keys(typed)) {
			if !p.walkSchema(typed[key], visit) {
				return false
			}
		}
	case []any:
		for _, entry := range typed {
			if !p.walkSchema(entry, visit) {
				return false
			}
		}
	}

	return true
}
