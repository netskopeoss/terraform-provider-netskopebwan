package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func runPrepWithSecrets(t *testing.T, document string, claims ...secretClaim) (map[string]any, []string) {
	t.Helper()

	doc := parse(t, document)
	prep := NewPrep(doc)

	for _, claim := range claims {
		prep.ClaimSecret(claim)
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

// A secret — marked writeOnly by the spec, or claimed by a resource where the
// spec only says so in prose — gains a write-only form and the version that
// resends it, and stops being required: either form satisfies the API.
func TestPrepGivesEverySecretAWriteOnlyForm(t *testing.T) {
	doc, warnings := runPrepWithSecrets(t, `
paths:
  /radius-servers:
    post:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/RadiusServerCreate'}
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
`,
		secretClaim{Object: "radius_server", Attribute: "secret", Operations: []operationRef{{Path: "/radius-servers", Method: "post"}}},
		secretClaim{Object: "radius_server", Attribute: "nowhere", Operations: []operationRef{{Path: "/radius-servers", Method: "post"}}},
	)

	require.Equal(t, []string{"resource radius_server declares nowhere a secret, but no request body it writes has that attribute"}, warnings)

	radius := schema(t, doc, "RadiusServerCreate")
	require.ElementsMatch(t, []string{"name"}, stringList(radius["required"]))

	fields := properties(t, radius)
	require.ElementsMatch(t, []string{"name", "secret", "secret_wo", "secret_wo_version"}, slices.Collect(maps.Keys(fields)))

	secret, _ := fields["secret"].(map[string]any)
	require.Equal(t, "It is never returned. "+RequiredSecretDescriptionSuffix, secret["description"])
	require.Equal(t, true, secret["writeOnly"], "a secret a resource claims is one the API never returns")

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

// A claim is a Terraform attribute path, so it reaches into the block standing
// for one form of a composed schema by the name that block will have — and claims
// only the field that resource writes, not every field sharing its name.
func TestPrepClaimsASecretThroughTheBlockOfAForm(t *testing.T) {
	doc, warnings := runPrepWithSecrets(t, `
paths:
  /cloud-accounts:
    post:
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/CloudAccountCreate'}
components:
  schemas:
    IaasAwsInput:
      type: object
      properties:
        key_id: {type: string}
        secret_access_key: {type: string}
    IaasAzureInput:
      type: object
      properties:
        tenant: {type: string}
        secret_access_key: {type: string}
    CloudAccountCreate:
      type: object
      properties:
        config:
          oneOf:
            - $ref: '#/components/schemas/IaasAwsInput'
            - $ref: '#/components/schemas/IaasAzureInput'
`, secretClaim{
		Object:     "cloud_account",
		Attribute:  "config.aws.secret_access_key",
		Operations: []operationRef{{Path: "/cloud-accounts", Method: "post"}},
	})

	require.Empty(t, warnings)

	require.Contains(t, properties(t, schema(t, doc, "IaasAwsInput")), "secret_access_key_wo")
	require.NotContains(t, properties(t, schema(t, doc, "IaasAzureInput")), "secret_access_key_wo",
		"a field is a secret where a resource says so, not wherever its name turns up")
}
