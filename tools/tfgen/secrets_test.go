package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func runPrepWithSecrets(t *testing.T, document string, secrets ...string) (map[string]any, []string) {
	t.Helper()

	doc := parse(t, document)
	prep := NewPrep(doc)

	for _, name := range secrets {
		prep.Secret(name)
	}

	prep.Run()

	return doc, prep.Warnings
}

func properties(t *testing.T, schema map[string]any) map[string]any {
	t.Helper()

	out, ok := schema["properties"].(map[string]any)
	require.True(t, ok, "schema has no properties")

	return out
}

// A secret — marked writeOnly by the spec, or named by the configuration where
// the spec only says so in prose — gains a write-only form and the version that
// resends it, and stops being required: either form satisfies the API.
func TestPrepGivesEverySecretAWriteOnlyForm(t *testing.T) {
	doc, warnings := runPrepWithSecrets(t, `
components:
  schemas:
    RadiusServerCreate:
      type: object
      required: [name, secret]
      properties:
        name: {type: string}
        secret: {type: string, maxLength: 64, description: It is never returned.}
    SNMPUserCreate:
      type: object
      properties:
        auth_passphrase: {type: string, writeOnly: true}
`, "secret", "nowhere")

	require.Equal(t, []string{"x_terraform_secrets names nowhere, which no schema in the spec has"}, warnings)

	radius := schema(t, doc, "RadiusServerCreate")
	require.ElementsMatch(t, []string{"name"}, stringList(radius["required"]))

	fields := properties(t, radius)
	require.ElementsMatch(t, []string{"name", "secret", "secret_wo", "secret_wo_version"}, slices.Collect(maps.Keys(fields)))

	secret, _ := fields["secret"].(map[string]any)
	require.Equal(t, "It is never returned. "+RequiredSecretDescriptionSuffix, secret["description"])
	require.Equal(t, true, secret["writeOnly"], "a secret named by the configuration is one the API never returns")

	writeOnly, _ := fields["secret_wo"].(map[string]any)
	require.Equal(t, "string", writeOnly["type"])
	require.Equal(t, 64, writeOnly["maxLength"], "the write-only form takes the secret's own constraints")

	version, _ := fields["secret_wo_version"].(map[string]any)
	require.Equal(t, "integer", version["type"])

	passphrase, _ := properties(t, schema(t, doc, "SNMPUserCreate"))["auth_passphrase"].(map[string]any)
	require.Contains(t, passphrase["description"], SecretDescriptionSuffix)
}

// A component the API uses both ways keeps its secrets for requests, while every
// response refers to a copy without them — or a data source would carry the
// secret as an attribute that is always null.
func TestPrepKeepsSecretsOutOfResponses(t *testing.T) {
	doc, warnings := runPrepWithSecrets(t, `
paths:
  /channels:
    post:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/ChannelCreate'}
      responses:
        "201":
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Channel'}
components:
  schemas:
    Webhook:
      type: object
      required: [url]
      properties:
        url: {type: string}
        shared_secret: {type: string, writeOnly: true}
    Email:
      type: object
      properties:
        receivers: {type: array, items: {type: string}}
    ChannelCreate:
      type: object
      properties:
        config:
          oneOf:
            - $ref: '#/components/schemas/Email'
            - $ref: '#/components/schemas/Webhook'
    Channel:
      type: object
      properties:
        id: {type: string}
        config:
          oneOf:
            - $ref: '#/components/schemas/Email'
            - $ref: '#/components/schemas/Webhook'
`)

	require.Empty(t, warnings)

	written := properties(t, schema(t, doc, "Webhook"))
	require.ElementsMatch(t, []string{"url", "shared_secret", "shared_secret_wo", "shared_secret_wo_version"}, slices.Collect(maps.Keys(written)))

	read := properties(t, schema(t, doc, "Webhook"+readSuffix))
	require.ElementsMatch(t, []string{"url"}, slices.Collect(maps.Keys(read)))

	_, copied := doc["components"].(map[string]any)["schemas"].(map[string]any)["Email"+readSuffix]
	require.False(t, copied, "a component without a secret is shared as it is")

	// The copy is the same form as its original, so both sides of the resource
	// name the block alike.
	for _, name := range []string{"Channel", "ChannelCreate"} {
		config, _ := properties(t, schema(t, doc, name))["config"].(map[string]any)
		require.ElementsMatch(t, []string{"email", "webhook"}, slices.Collect(maps.Keys(properties(t, config))), name)
	}
}
