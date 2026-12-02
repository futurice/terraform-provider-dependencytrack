// Copyright (c) 2024 Futurice Oy
// SPDX-License-Identifier: MPL-2.0

package notificationrule

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	dtrack "github.com/futurice/dependency-track-client-go"
	"github.com/futurice/terraform-provider-dependencytrack/internal/utils"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ resource.Resource = &NotificationRuleResource{}
var _ resource.ResourceWithImportState = &NotificationRuleResource{}
var _ resource.ResourceWithModifyPlan = &NotificationRuleResource{}
var _ resource.ResourceWithConfigValidators = &NotificationRuleResource{}

func NewNotificationRuleResource() resource.Resource {
	return &NotificationRuleResource{}
}

// NotificationRuleResource defines the resource implementation.
type NotificationRuleResource struct {
	client *dtrack.Client
}

// NotificationRuleResourceModel describes the resource data model.
type NotificationRuleResourceModel struct {
	ID                       types.String `tfsdk:"id"`
	Name                     types.String `tfsdk:"name"`
	NotificationLevel        types.String `tfsdk:"notification_level"`
	PublisherID              types.String `tfsdk:"publisher_id"`
	Scope                    types.String `tfsdk:"scope"`
	Enabled                  types.Bool   `tfsdk:"enabled"`
	LogSuccessfulPublish     types.Bool   `tfsdk:"log_successful_publish"`
	NotifyChildren           types.Bool   `tfsdk:"notify_children"`
	NotifyOn                 types.Set    `tfsdk:"notify_on"`
	PublisherConfig          types.String `tfsdk:"publisher_config"`
	PublisherConfigWO        types.String `tfsdk:"publisher_config_wo"`
	PublisherConfigWOVersion types.Int64  `tfsdk:"publisher_config_wo_version"`
}

func (r *NotificationRuleResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_notification_rule"
}

func (r *NotificationRuleResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Notification rule",

		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the rule",
				Required:            true,
			},
			"publisher_id": schema.StringAttribute{
				MarkdownDescription: "Publisher UUID",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"scope": schema.StringAttribute{
				MarkdownDescription: "Rule scope. Possible values: [PORTFOLIO, SYSTEM]",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"notification_level": schema.StringAttribute{
				MarkdownDescription: "Notification level. Possible values: [INFORMATIONAL, WARNING, ERROR]",
				Required:            true,
			},
			"id": schema.StringAttribute{
				MarkdownDescription: "Rule UUID",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"enabled": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"notify_children": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"notify_on": schema.SetAttribute{
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
			},
			"log_successful_publish": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
			},
			"publisher_config": schema.StringAttribute{
				MarkdownDescription: "Publisher configuration in JSON format. Dependency-Track v5 validates it against the publisher's rule config schema and fills in a default when it's omitted. " +
					"Removing it clears the config on v4. v5 always has one, so there the current config stays.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"publisher_config_wo": schema.StringAttribute{
				MarkdownDescription: "Publisher configuration in JSON format, like `publisher_config`, but write-only, so it never reaches the plan or state. " +
					"Use it for configs that hold secrets such as webhook URLs. While it's set, `publisher_config` stays null in state and Terraform can't detect changes made outside it. " +
					"Removing it on Dependency-Track v5 keeps the current config on the server, and Terraform then reads it into `publisher_config` and stores it in state in plain text. On v4 removing it clears the config. " +
					"Conflicts with `publisher_config`. Requires Terraform 1.11 or later.",
				Optional:  true,
				Sensitive: true,
				WriteOnly: true,
			},
			"publisher_config_wo_version": schema.Int64Attribute{
				MarkdownDescription: "Change this to send a new `publisher_config_wo` to Dependency-Track, since Terraform can't compare write-only values. " +
					"Required with `publisher_config_wo`, so a changed config can't be left unsent. " +
					"For a config that isn't ephemeral, a hash such as `parseint(substr(sha256(local.config), 0, 12), 16)` changes with it. Terraform won't hash an ephemeral value into a stored attribute, so bump the number by hand when an ephemeral config changes.",
				Optional: true,
			},
		},
	}
}

func (r *NotificationRuleResource) ConfigValidators(ctx context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.Conflicting(path.MatchRoot("publisher_config"), path.MatchRoot("publisher_config_wo")),
		resourcevalidator.RequiredTogether(path.MatchRoot("publisher_config_wo"), path.MatchRoot("publisher_config_wo_version")),
	}
}

func (r *NotificationRuleResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*dtrack.Client)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *dtrack.Client, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)

		return
	}

	r.client = client
}

func (r *NotificationRuleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}

	var config NotificationRuleResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The write-only config may hold a secret, so the server's copy of it must not reach state either.
	if !config.PublisherConfigWOVersion.IsNull() {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("publisher_config"), types.StringNull())...)
		return
	}

	if req.State.Raw.IsNull() || r.client == nil {
		return
	}

	var state NotificationRuleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Computed keeps the prior config when the attribute is removed, so only an explicit null clears it.
	leavingWriteOnly := !state.PublisherConfigWOVersion.IsNull()
	if !config.PublisherConfig.IsNull() || (state.PublisherConfig.IsNull() && !leavingWriteOnly) {
		return
	}

	v5, diags := utils.IsV5(ctx, r.client)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if v5 && leavingWriteOnly {
		resp.Diagnostics.AddAttributeWarning(path.Root("publisher_config_wo"), "Publisher Config Moves Into State",
			"Dependency-Track v5 requires a publisher config on every rule, so removing publisher_config_wo keeps the current one on the server. "+
				"Terraform reads it back into publisher_config, which stores it in state in plain text. Keep publisher_config_wo set if the config holds a secret.")
		// The kept config comes back from the server, and state is null after the write-only path.
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("publisher_config"), types.StringUnknown())...)
		return
	}

	if v5 {
		resp.Diagnostics.AddAttributeWarning(path.Root("publisher_config"), "Publisher Config Kept",
			"Dependency-Track v5 requires a publisher config on every rule, so removing publisher_config keeps the current one. Set it to change it.")
		return
	}

	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("publisher_config"), types.StringNull())...)
}

func (r *NotificationRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config NotificationRuleResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)

	if resp.Diagnostics.HasError() {
		return
	}

	dtRule, diags := TFRuleToDTRule(ctx, plan)
	resp.Diagnostics.Append(diags...)
	// Write-only values are only available in the config, never in the plan.
	if !config.PublisherConfigWO.IsNull() {
		dtRule.PublisherConfig = config.PublisherConfigWO.ValueString()
	}

	// The client follows create with an update, since create drops most settings on both v4 and v5.
	respRule, err := r.client.Notification.CreateRule(ctx, dtRule)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to create notification rule, got error: %s", err))

		// The rule exists if only the follow-up update failed. Saving it marks it tainted, so the next apply
		// replaces it instead of creating a duplicate.
		if respRule.UUID != uuid.Nil {
			created, createdDiags := DTRuleToTFRule(ctx, respRule)
			resp.Diagnostics.Append(createdDiags...)
			created = keepWriteOnly(created, plan)
			resp.Diagnostics.Append(resp.State.Set(ctx, &created)...)
		}
		return
	}

	newState, diags := DTRuleToTFRule(ctx, respRule)
	resp.Diagnostics.Append(diags...)
	plan = keepWriteOnly(keepEquivalentPublisherConfig(newState, plan), plan)

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *NotificationRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state NotificationRuleResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	rule, err := r.findRule(ctx, state.ID.ValueString(), state.Name.ValueString())
	if err != nil {
		var apiErr *dtrack.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			resp.State.RemoveResource(ctx)
			return
		}

		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read notification rule, got error: %s", err))
		return
	}

	if rule == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	newState, diags := DTRuleToTFRule(ctx, *rule)
	resp.Diagnostics.Append(diags...)
	state = keepWriteOnly(keepEquivalentPublisherConfig(newState, state), state)

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// findRule returns the rule with the given UUID, or nil if there is none. There is no API method for a single rule,
// so it searches by the name in state, and lists every rule only when the name was changed outside Terraform.
func (r *NotificationRuleResource) findRule(ctx context.Context, id, name string) (*dtrack.NotificationRule, error) {
	rule, err := findRuleIn(id, func(po dtrack.PageOptions) (dtrack.Page[dtrack.NotificationRule], error) {
		return r.client.Notification.SearchRules(ctx, name, po)
	})
	if err != nil || rule != nil {
		return rule, err
	}

	return findRuleIn(id, func(po dtrack.PageOptions) (dtrack.Page[dtrack.NotificationRule], error) {
		return r.client.Notification.GetAllRules(ctx, po)
	})
}

// findRuleIn pages through every rule fetchPage returns, since v5 caps unpaged lists at 100.
func findRuleIn(id string, fetchPage func(dtrack.PageOptions) (dtrack.Page[dtrack.NotificationRule], error)) (*dtrack.NotificationRule, error) {
	rules, err := dtrack.FetchAll(fetchPage)
	if err != nil {
		return nil, err
	}

	for i := range rules {
		if rules[i].UUID.String() == id {
			return &rules[i], nil
		}
	}
	return nil, nil
}

func (r *NotificationRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, config NotificationRuleResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)

	if resp.Diagnostics.HasError() {
		return
	}

	dtRule, diags := TFRuleToDTRule(ctx, plan)
	resp.Diagnostics.Append(diags...)

	// An update overwrites the tags, and on v5 the filter expression. Neither is managed here, so keep
	// whatever the rule has, e.g. from the UI.
	current, err := r.findRule(ctx, state.ID.ValueString(), state.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read notification rule, got error: %s", err))
		return
	}
	if current != nil {
		dtRule.FilterExpression = current.FilterExpression
		dtRule.Tags = current.Tags
	}

	// An update also overwrites the publisher config, so resend the current one unless there's a new one to send.
	keepCurrent := current != nil && (plan.PublisherConfig.IsUnknown() ||
		(!plan.PublisherConfigWOVersion.IsNull() && plan.PublisherConfigWOVersion.Equal(state.PublisherConfigWOVersion)))
	switch {
	case keepCurrent:
		dtRule.PublisherConfig = current.PublisherConfig
	case !plan.PublisherConfigWOVersion.IsNull():
		dtRule.PublisherConfig = config.PublisherConfigWO.ValueString()
	}

	respRule, err := r.client.Notification.UpdateRule(ctx, dtRule)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update notification rule, got error: %s", err))
		return
	}

	newState, diags := DTRuleToTFRule(ctx, respRule)
	resp.Diagnostics.Append(diags...)
	state = keepWriteOnly(keepEquivalentPublisherConfig(newState, plan), plan)

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *NotificationRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state NotificationRuleResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ruleID, ruleIDDiags := utils.ParseAttributeUUID(state.ID.ValueString(), "id")
	resp.Diagnostics.Append(ruleIDDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.Notification.DeleteRule(ctx, ruleID)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to delete notification rule, got error: %s", err))
		return
	}

	resp.State.RemoveResource(ctx)
}

func (r *NotificationRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// keepEquivalentPublisherConfig keeps the prior publisher_config string when the server returns the same JSON reformatted.
func keepEquivalentPublisherConfig(rule, prior NotificationRuleResourceModel) NotificationRuleResourceModel {
	if !prior.PublisherConfig.IsNull() && !prior.PublisherConfig.IsUnknown() && !rule.PublisherConfig.IsNull() &&
		utils.JSONEqual(rule.PublisherConfig.ValueString(), prior.PublisherConfig.ValueString()) {
		rule.PublisherConfig = prior.PublisherConfig
	}
	return rule
}

// keepWriteOnly carries the version over and keeps the server's config out of state while it's set.
func keepWriteOnly(rule, prior NotificationRuleResourceModel) NotificationRuleResourceModel {
	rule.PublisherConfigWO = types.StringNull()
	rule.PublisherConfigWOVersion = prior.PublisherConfigWOVersion
	if !rule.PublisherConfigWOVersion.IsNull() {
		rule.PublisherConfig = types.StringNull()
	}
	return rule
}

func DTRuleToTFRule(ctx context.Context, dtRule dtrack.NotificationRule) (NotificationRuleResourceModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	rule := NotificationRuleResourceModel{
		ID:                       types.StringValue(dtRule.UUID.String()),
		Name:                     types.StringValue(dtRule.Name),
		PublisherID:              types.StringValue(dtRule.Publisher.UUID.String()),
		Scope:                    types.StringValue(dtRule.Scope),
		NotificationLevel:        types.StringValue(dtRule.NotificationLevel),
		Enabled:                  types.BoolValue(dtRule.Enabled),
		LogSuccessfulPublish:     types.BoolValue(dtRule.LogSuccessfulPublish),
		NotifyChildren:           types.BoolValue(dtRule.NotifyChildren),
		PublisherConfig:          types.StringValue(dtRule.PublisherConfig),
		PublisherConfigWO:        types.StringNull(),
		PublisherConfigWOVersion: types.Int64Null(),
	}

	// normalize to null to allow the attribute to be optional, and compact so list and update responses match
	if len(dtRule.PublisherConfig) > 0 {
		rule.PublisherConfig = types.StringValue(utils.CompactJSON(dtRule.PublisherConfig))
	} else {
		rule.PublisherConfig = types.StringNull()
	}

	rule.NotifyOn, diags = types.SetValueFrom(ctx, types.StringType, dtRule.NotifyOn)

	return rule, diags
}

func TFRuleToDTRule(ctx context.Context, tfRule NotificationRuleResourceModel) (dtrack.NotificationRule, diag.Diagnostics) {
	var diags diag.Diagnostics

	publisherID, publisherIDDiags := utils.ParseAttributeUUID(tfRule.PublisherID.ValueString(), "publisher_id")
	diags.Append(publisherIDDiags...)

	rule := dtrack.NotificationRule{
		Name:                 tfRule.Name.ValueString(),
		Publisher:            dtrack.NotificationPublisher{UUID: publisherID},
		Scope:                tfRule.Scope.ValueString(),
		NotificationLevel:    tfRule.NotificationLevel.ValueString(),
		Enabled:              tfRule.Enabled.ValueBool(),
		LogSuccessfulPublish: tfRule.LogSuccessfulPublish.ValueBool(),
		NotifyChildren:       tfRule.NotifyChildren.ValueBool(),
		PublisherConfig:      tfRule.PublisherConfig.ValueString(),
	}

	elements := make([]types.String, 0, len(tfRule.NotifyOn.Elements()))
	notifyOnDiags := tfRule.NotifyOn.ElementsAs(ctx, &elements, false)
	diags.Append(notifyOnDiags...)
	if !notifyOnDiags.HasError() {
		rule.NotifyOn = make([]string, len(elements))
		for i := range elements {
			rule.NotifyOn[i] = elements[i].ValueString()
		}
	}

	if tfRule.ID.IsUnknown() {
		rule.UUID = uuid.Nil
	} else {
		ruleID, ruleIDDiags := utils.ParseAttributeUUID(tfRule.ID.ValueString(), "id")
		diags.Append(ruleIDDiags...)

		rule.UUID = ruleID
	}

	return rule, diags
}
