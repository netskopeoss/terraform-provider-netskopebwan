package genresource

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// secretSchema stands in for what the generator makes of an object with two
// secrets prep gave write-only companions: one the API requires, at the top, and
// one in a block the API echoes back, which the generator therefore made computed.
func secretSchema(_ context.Context) rschema.Schema {
	return rschema.Schema{
		Attributes: map[string]rschema.Attribute{
			"id":                rschema.StringAttribute{Computed: true},
			"name":              rschema.StringAttribute{Required: true},
			"secret":            rschema.StringAttribute{Optional: true},
			"secret_wo":         rschema.StringAttribute{Optional: true},
			"secret_wo_version": rschema.Int64Attribute{Optional: true},
			"config": rschema.SingleNestedAttribute{
				Optional: true,
				Computed: true,
				Attributes: map[string]rschema.Attribute{
					"url":                    rschema.StringAttribute{Optional: true, Computed: true},
					"routing_key":            rschema.StringAttribute{Optional: true, Computed: true},
					"routing_key_wo":         rschema.StringAttribute{Optional: true, Computed: true},
					"routing_key_wo_version": rschema.Int64Attribute{Optional: true, Computed: true},
				},
			},
		},
	}
}

func secretDefinition() Definition {
	return Definition{
		Name:            "keeper",
		Schema:          secretSchema,
		Create:          Operation{Method: http.MethodPost, Path: "/keepers"},
		Read:            Operation{Method: http.MethodGet, Path: "/keepers/{id}"},
		Update:          Operation{Method: http.MethodPatch, Path: "/keepers/{id}"},
		Delete:          Operation{Method: http.MethodDelete, Path: "/keepers/{id}"},
		Secrets:         []string{"config.routing_key", "secret"},
		RequiredSecrets: []string{"secret"},
	}
}

func TestSecretIsSensitiveAndItsWriteOnlyFormIsStoredNowhere(t *testing.T) {
	_, meta := newAPI(t)
	_, schema := newResource(t, secretDefinition(), meta)

	require.False(t, schema.ValidateImplementation(context.Background()).HasError(),
		"Terraform refuses a write-only attribute inside a computed object, so the schema has to be one it accepts")

	secret, _ := schema.Attributes["secret"].(rschema.StringAttribute)
	require.True(t, secret.Sensitive)
	require.False(t, secret.WriteOnly, "the plain form is the one that works before Terraform 1.11")

	writeOnly, _ := schema.Attributes["secret_wo"].(rschema.StringAttribute)
	require.True(t, writeOnly.WriteOnly)
	require.True(t, writeOnly.Sensitive)
	require.Len(t, writeOnly.Validators, 1, "exactly one of a required secret's two forms")

	config, _ := schema.Attributes["config"].(rschema.SingleNestedAttribute)
	require.False(t, config.Computed, "an object holding a write-only attribute cannot be computed")

	nested, _ := config.Attributes["routing_key_wo"].(rschema.StringAttribute)
	require.True(t, nested.WriteOnly)
	require.False(t, nested.Computed)

	version, _ := config.Attributes["routing_key_wo_version"].(rschema.Int64Attribute)
	require.False(t, version.Computed)
}

func TestSecretWriteOnlyFormIsSentFromTheConfigurationAndNeverKept(t *testing.T) {
	api, meta := newAPI(t)

	// The write-only value goes out under the API's own name, read from the
	// configuration since Terraform keeps it out of the plan; its version is only
	// ever Terraform's business.
	api.EXPECT().
		Do(gomock.Any(), request(http.MethodPost, "/keepers").withBody(`{"name": "first", "secret": "hunter2", "config": {"routing_key": "pd-key"}}`)).
		Return(json.RawMessage(`{"id": "keeper-1", "name": "first", "config": {}}`), nil)

	res, schema := newResource(t, secretDefinition(), meta)
	typ := schema.Type().TerraformType(context.Background())
	configType := typ.(tftypes.Object).AttributeTypes["config"]

	value := func(secret, routingKey any) tftypes.Value {
		return objectValue(t, schema, map[string]tftypes.Value{
			"id":                tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			"name":              tftypes.NewValue(tftypes.String, "first"),
			"secret_wo":         tftypes.NewValue(tftypes.String, secret),
			"secret_wo_version": tftypes.NewValue(tftypes.Number, 1),
			"config": fill(t, configType, map[string]tftypes.Value{
				"routing_key_wo":         tftypes.NewValue(tftypes.String, routingKey),
				"routing_key_wo_version": tftypes.NewValue(tftypes.Number, 1),
			}),
		})
	}

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: schema, Raw: nullValue(t, schema)}}
	res.Create(context.Background(), resource.CreateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: value(nil, nil)},
		Config: tfsdk.Config{Schema: schema, Raw: value("hunter2", "pd-key")},
	}, resp)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

	stored, _, err := tftypes.WalkAttributePath(resp.State.Raw, tftypes.NewAttributePath().WithAttributeName("secret_wo"))
	require.NoError(t, err)
	require.True(t, stored.(tftypes.Value).IsNull(), "a write-only value is never stored")

	require.Equal(t, int64(1), attributeNumber(t, resp.State.Raw, "secret_wo_version"),
		"the version is what the next plan compares")
}

func TestSecretReadNeverFillsTheWriteOnlyForm(t *testing.T) {
	api, meta := newAPI(t)

	// Were the API ever to send a secret back, it is the plain form that takes it:
	// Terraform refuses state holding a write-only value.
	api.EXPECT().
		Do(gomock.Any(), request(http.MethodGet, "/keepers/keeper-1")).
		Return(json.RawMessage(`{"id": "keeper-1", "name": "first", "secret": "echoed"}`), nil)

	res, schema := newResource(t, secretDefinition(), meta)

	state := objectValue(t, schema, map[string]tftypes.Value{
		"id":                tftypes.NewValue(tftypes.String, "keeper-1"),
		"name":              tftypes.NewValue(tftypes.String, "first"),
		"secret_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})

	resp := readResource(t, res, schema, state)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

	stored, _, err := tftypes.WalkAttributePath(resp.State.Raw, tftypes.NewAttributePath().WithAttributeName("secret_wo"))
	require.NoError(t, err)
	require.True(t, stored.(tftypes.Value).IsNull())
	require.Equal(t, "echoed", attributeString(t, resp.State.Raw, "secret"))
}
