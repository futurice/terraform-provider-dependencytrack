// Copyright (c) 2024 Futurice Oy
// SPDX-License-Identifier: MPL-2.0

package notificationrule

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	dtrack "github.com/futurice/dependency-track-client-go"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	testWebhook      = `{"destinationUrl":"https://hooks.slack.com/services/secret"}`
	testOtherWebhook = `{"destinationUrl":"https://hooks.slack.com/services/other"}`
)

var testRuleID = uuid.MustParse("6e0f1d2c-1111-4222-8333-944455556666")

// fakeDT serves one notification rule and records the publisher config of every update.
type fakeDT struct {
	mu      sync.Mutex
	rule    map[string]any
	updates []string
}

func newFakeDT(t *testing.T, version, publisherConfig string) (*fakeDT, *dtrack.Client) {
	t.Helper()

	f := &fakeDT{rule: map[string]any{
		"uuid":              testRuleID.String(),
		"name":              "rule",
		"scope":             "PORTFOLIO",
		"notificationLevel": "INFORMATIONAL",
		"publisher":         map[string]any{"uuid": uuid.Nil.String()},
		"notifyOn":          []string{},
		"enabled":           true,
		"publisherConfig":   publisherConfig,
		"tags":              []any{},
	}}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		if r.URL.Path != "/api/v1/notification/rule" {
			t.Errorf("unexpected request to %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("X-Total-Count", "1")
			_ = json.NewEncoder(w).Encode([]any{f.rule})
		case http.MethodPut:
			_ = json.NewEncoder(w).Encode(f.rule)
		case http.MethodPost:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("unable to decode update: %v", err)
			}
			config, _ := body["publisherConfig"].(string)
			f.updates = append(f.updates, config)
			f.rule["publisherConfig"] = config
			_ = json.NewEncoder(w).Encode(f.rule)
		default:
			t.Errorf("unexpected request to %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)

	client, err := dtrack.NewClient(server.URL, dtrack.WithServerVersion(version))
	if err != nil {
		t.Fatal(err)
	}
	return f, client
}

func (f *fakeDT) lastUpdate(t *testing.T) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.updates) == 0 {
		t.Fatal("no update was sent")
	}
	return f.updates[len(f.updates)-1]
}

func testModel(publisherConfig, wo types.String, version types.Int64) NotificationRuleResourceModel {
	return NotificationRuleResourceModel{
		ID:                       types.StringValue(testRuleID.String()),
		Name:                     types.StringValue("rule"),
		NotificationLevel:        types.StringValue("INFORMATIONAL"),
		PublisherID:              types.StringValue(uuid.Nil.String()),
		Scope:                    types.StringValue("PORTFOLIO"),
		Enabled:                  types.BoolValue(true),
		LogSuccessfulPublish:     types.BoolValue(false),
		NotifyChildren:           types.BoolValue(false),
		NotifyOn:                 types.SetValueMust(types.StringType, []attr.Value{}),
		PublisherConfig:          publisherConfig,
		PublisherConfigWO:        wo,
		PublisherConfigWOVersion: version,
	}
}

func testSchemaResource(t *testing.T, client *dtrack.Client) (*NotificationRuleResource, resource.SchemaResponse) {
	t.Helper()
	r := &NotificationRuleResource{client: client}
	var schemaResp resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &schemaResp)
	return r, schemaResp
}

func toState(t *testing.T, s resource.SchemaResponse, m NotificationRuleResourceModel) tfsdk.State {
	t.Helper()
	state := tfsdk.State{Schema: s.Schema}
	if diags := state.Set(context.Background(), &m); diags.HasError() {
		t.Fatalf("failed to build state: %v", diags)
	}
	return state
}

func toPlan(t *testing.T, s resource.SchemaResponse, m NotificationRuleResourceModel) tfsdk.Plan {
	t.Helper()
	plan := tfsdk.Plan{Schema: s.Schema}
	if diags := plan.Set(context.Background(), &m); diags.HasError() {
		t.Fatalf("failed to build plan: %v", diags)
	}
	return plan
}

func toConfig(t *testing.T, s resource.SchemaResponse, m NotificationRuleResourceModel) tfsdk.Config {
	t.Helper()
	return tfsdk.Config{Schema: s.Schema, Raw: toPlan(t, s, m).Raw}
}

func getModel(t *testing.T, state tfsdk.State) NotificationRuleResourceModel {
	t.Helper()
	var m NotificationRuleResourceModel
	if diags := state.Get(context.Background(), &m); diags.HasError() {
		t.Fatalf("failed to read state: %v", diags)
	}
	return m
}

func TestModifyPlanNullsPublisherConfigWithWriteOnly(t *testing.T) {
	r, s := testSchemaResource(t, nil)
	config := testModel(types.StringNull(), types.StringValue(testWebhook), types.Int64Value(1))
	planned := testModel(types.StringUnknown(), types.StringNull(), types.Int64Value(1))

	for name, state := range map[string]tfsdk.State{
		"create": {Schema: s.Schema, Raw: tftypes.NewValue(s.Schema.Type().TerraformType(context.Background()), nil)},
		"switch": toState(t, s, testModel(types.StringValue(testWebhook), types.StringNull(), types.Int64Null())),
	} {
		t.Run(name, func(t *testing.T) {
			plan := toPlan(t, s, planned)
			req := resource.ModifyPlanRequest{Config: toConfig(t, s, config), Plan: plan, State: state}
			resp := resource.ModifyPlanResponse{Plan: plan}
			r.ModifyPlan(context.Background(), req, &resp)

			if resp.Diagnostics.HasError() {
				t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
			}
			var got NotificationRuleResourceModel
			resp.Plan.Get(context.Background(), &got)
			if !got.PublisherConfig.IsNull() {
				t.Errorf("expected a null publisher_config in the plan, got %s", got.PublisherConfig)
			}
		})
	}
}

func TestModifyPlanLeavingWriteOnlyOnV5ExpectsTheServerConfig(t *testing.T) {
	_, client := newFakeDT(t, "5.2.0", testWebhook)
	r, s := testSchemaResource(t, client)
	state := toState(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Value(1)))
	plan := toPlan(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Null()))
	config := toConfig(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Null()))

	resp := resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Config: config, Plan: plan, State: state}, &resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
	}
	var got NotificationRuleResourceModel
	resp.Plan.Get(context.Background(), &got)
	if !got.PublisherConfig.IsUnknown() {
		t.Errorf("expected an unknown publisher_config in the plan, got %s", got.PublisherConfig)
	}
	if warnings := resp.Diagnostics.Warnings(); len(warnings) != 1 || warnings[0].Summary() != "Publisher Config Moves Into State" {
		t.Errorf("expected one warning that the config moves into state, got %v", warnings)
	}
}

func TestModifyPlanLeavingWriteOnlyOnV4ClearsTheConfig(t *testing.T) {
	_, client := newFakeDT(t, "4.14.5", testWebhook)
	r, s := testSchemaResource(t, client)
	state := toState(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Value(1)))
	plan := toPlan(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Null()))
	config := toConfig(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Null()))

	resp := resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Config: config, Plan: plan, State: state}, &resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
	}
	var got NotificationRuleResourceModel
	resp.Plan.Get(context.Background(), &got)
	if !got.PublisherConfig.IsNull() {
		t.Errorf("expected a null publisher_config in the plan, got %s", got.PublisherConfig)
	}
	if warnings := resp.Diagnostics.Warnings(); len(warnings) != 0 {
		t.Errorf("expected no warnings on v4, got %v", warnings)
	}
}

func TestCreateSendsWriteOnlyConfigAndKeepsItOutOfState(t *testing.T) {
	for _, version := range []string{"4.14.5", "5.2.0"} {
		t.Run(version, func(t *testing.T) {
			fake, client := newFakeDT(t, version, "")
			r, s := testSchemaResource(t, client)
			plan := testModel(types.StringNull(), types.StringNull(), types.Int64Value(1))
			plan.ID = types.StringUnknown()
			config := testModel(types.StringNull(), types.StringValue(testWebhook), types.Int64Value(1))

			resp := resource.CreateResponse{State: tfsdk.State{Schema: s.Schema}}
			r.Create(context.Background(), resource.CreateRequest{Plan: toPlan(t, s, plan), Config: toConfig(t, s, config)}, &resp)

			if resp.Diagnostics.HasError() {
				t.Fatalf("Create failed: %v", resp.Diagnostics)
			}
			if got := fake.lastUpdate(t); got != testWebhook {
				t.Errorf("expected the write-only config to be sent, got %q", got)
			}
			got := getModel(t, resp.State)
			if !got.PublisherConfig.IsNull() || !got.PublisherConfigWO.IsNull() {
				t.Errorf("expected no publisher config in state, got %s and %s", got.PublisherConfig, got.PublisherConfigWO)
			}
			if got.PublisherConfigWOVersion.ValueInt64() != 1 {
				t.Errorf("expected publisher_config_wo_version 1, got %s", got.PublisherConfigWOVersion)
			}
		})
	}
}

func TestReadKeepsServerConfigOutOfStateWithWriteOnly(t *testing.T) {
	_, client := newFakeDT(t, "5.2.0", testWebhook)
	r, s := testSchemaResource(t, client)
	state := toState(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Value(3)))

	resp := resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, &resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("Read failed: %v", resp.Diagnostics)
	}
	got := getModel(t, resp.State)
	if !got.PublisherConfig.IsNull() {
		t.Errorf("expected Read to keep publisher_config null, got %s", got.PublisherConfig)
	}
	if got.PublisherConfigWOVersion.ValueInt64() != 3 {
		t.Errorf("expected Read to keep publisher_config_wo_version 3, got %s", got.PublisherConfigWOVersion)
	}
}

func TestReadWithoutWriteOnlyStoresServerConfig(t *testing.T) {
	_, client := newFakeDT(t, "5.2.0", testWebhook)
	r, s := testSchemaResource(t, client)
	state := toState(t, s, testModel(types.StringNull(), types.StringNull(), types.Int64Null()))

	resp := resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, &resp)

	if got := getModel(t, resp.State); got.PublisherConfig.ValueString() != testWebhook {
		t.Errorf("expected Read to store the server's publisher_config, got %s", got.PublisherConfig)
	}
}

type updateCase struct {
	stateVersion types.Int64
	planVersion  int64
	want         string
}

func TestUpdateSendsWriteOnlyConfigOnlyWhenVersionChanges(t *testing.T) {
	tests := map[string]updateCase{
		"unchanged version keeps the server config": {types.Int64Value(1), 1, testWebhook},
		"bumped version sends the new config":       {types.Int64Value(1), 2, testOtherWebhook},
		"switching to write-only sends the config":  {types.Int64Null(), 1, testOtherWebhook},
	}

	for _, version := range []string{"4.14.5", "5.2.0"} {
		for name, tt := range tests {
			t.Run(version+"/"+name, func(t *testing.T) { testUpdateWriteOnly(t, version, tt) })
		}
	}
}

func testUpdateWriteOnly(t *testing.T, version string, tt updateCase) {
	t.Helper()
	fake, client := newFakeDT(t, version, testWebhook)
	r, s := testSchemaResource(t, client)
	state := testModel(types.StringNull(), types.StringNull(), tt.stateVersion)
	if tt.stateVersion.IsNull() {
		state.PublisherConfig = types.StringValue(testWebhook)
	}
	plan := testModel(types.StringNull(), types.StringNull(), types.Int64Value(tt.planVersion))
	// The config changes with every run, but only a version bump may send it.
	config := testModel(types.StringNull(), types.StringValue(testOtherWebhook), types.Int64Value(tt.planVersion))

	resp := resource.UpdateResponse{State: toState(t, s, state)}
	r.Update(context.Background(), resource.UpdateRequest{
		Plan:   toPlan(t, s, plan),
		State:  toState(t, s, state),
		Config: toConfig(t, s, config),
	}, &resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("Update failed: %v", resp.Diagnostics)
	}
	if got := fake.lastUpdate(t); got != tt.want {
		t.Errorf("expected %q to be sent, got %q", tt.want, got)
	}
	got := getModel(t, resp.State)
	if !got.PublisherConfig.IsNull() {
		t.Errorf("expected publisher_config to stay null in state, got %s", got.PublisherConfig)
	}
	if got.PublisherConfigWOVersion.ValueInt64() != tt.planVersion {
		t.Errorf("expected publisher_config_wo_version %d, got %s", tt.planVersion, got.PublisherConfigWOVersion)
	}
}

func TestUpdateLeavingWriteOnlyOnV5KeepsServerConfig(t *testing.T) {
	fake, client := newFakeDT(t, "5.2.0", testWebhook)
	r, s := testSchemaResource(t, client)
	state := testModel(types.StringNull(), types.StringNull(), types.Int64Value(1))
	plan := testModel(types.StringUnknown(), types.StringNull(), types.Int64Null())
	config := testModel(types.StringNull(), types.StringNull(), types.Int64Null())

	resp := resource.UpdateResponse{State: toState(t, s, state)}
	r.Update(context.Background(), resource.UpdateRequest{
		Plan:   toPlan(t, s, plan),
		State:  toState(t, s, state),
		Config: toConfig(t, s, config),
	}, &resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("Update failed: %v", resp.Diagnostics)
	}
	if got := fake.lastUpdate(t); got != testWebhook {
		t.Errorf("expected the current config to be resent, got %q", got)
	}
	if got := getModel(t, resp.State); got.PublisherConfig.ValueString() != testWebhook || !got.PublisherConfigWOVersion.IsNull() {
		t.Errorf("expected the server config in state and no version, got %s and %s", got.PublisherConfig, got.PublisherConfigWOVersion)
	}
}

func TestUpdateLeavingWriteOnlyOnV4ClearsTheConfig(t *testing.T) {
	fake, client := newFakeDT(t, "4.14.5", testWebhook)
	r, s := testSchemaResource(t, client)
	state := testModel(types.StringNull(), types.StringNull(), types.Int64Value(1))
	plan := testModel(types.StringNull(), types.StringNull(), types.Int64Null())
	config := testModel(types.StringNull(), types.StringNull(), types.Int64Null())

	resp := resource.UpdateResponse{State: toState(t, s, state)}
	r.Update(context.Background(), resource.UpdateRequest{
		Plan:   toPlan(t, s, plan),
		State:  toState(t, s, state),
		Config: toConfig(t, s, config),
	}, &resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("Update failed: %v", resp.Diagnostics)
	}
	if got := fake.lastUpdate(t); got != "" {
		t.Errorf("expected an empty config to be sent, got %q", got)
	}
	if got := getModel(t, resp.State); !got.PublisherConfig.IsNull() || !got.PublisherConfigWOVersion.IsNull() {
		t.Errorf("expected no publisher config and no version in state, got %s and %s", got.PublisherConfig, got.PublisherConfigWOVersion)
	}
}
