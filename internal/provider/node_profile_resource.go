package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/davecgh/go-spew/spew"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/nokia/eda/apps/terraform-provider-coreapp/internal/eda/apiclient"
	"github.com/nokia/eda/apps/terraform-provider-coreapp/internal/resource_node_profile"
	"github.com/nokia/eda/apps/terraform-provider-coreapp/internal/tfutils"
)

const (
	create_rs_nodeProfile = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeprofiles"
	read_rs_nodeProfile   = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeprofiles/{name}"
	update_rs_nodeProfile = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeprofiles/{name}"
	delete_rs_nodeProfile = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeprofiles/{name}"
)

var (
	_ resource.Resource                     = (*nodeProfileResource)(nil)
	_ resource.ResourceWithConfigure        = (*nodeProfileResource)(nil)
	_ resource.ResourceWithConfigValidators = (*nodeProfileResource)(nil)
	_ resource.ResourceWithImportState      = (*nodeProfileResource)(nil)
)

func NewNodeProfileResource() resource.Resource {
	return &nodeProfileResource{}
}

type nodeProfileResource struct {
	client *apiclient.EdaApiClient
}

// nodeProfileResourceModel adds the write-only onboarding password, which
// the API does not know, to the generated model: the tfutils conversions get
// the embedded NodeProfileModel only.
type nodeProfileResourceModel struct {
	resource_node_profile.NodeProfileModel
	OnboardingPasswordWo        types.String `tfsdk:"onboarding_password_wo"`
	OnboardingPasswordWoVersion types.Int64  `tfsdk:"onboarding_password_wo_version"`
}

// writeOnly reports whether the onboarding password is the write-only one,
// which the state must not hold: onboarding_password_wo_version is set with
// onboarding_password_wo only.
func (m *nodeProfileResourceModel) writeOnly() bool {
	return !m.OnboardingPasswordWoVersion.IsNull()
}

// clearPassword keeps the onboarding password that the API returns out of
// the state when the write-only password is used.
func (m *nodeProfileResourceModel) clearPassword() {
	if m.writeOnly() {
		m.Spec.OnboardingPassword = types.StringNull()
	}
}

func (r *nodeProfileResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_node_profile"
}

func (r *nodeProfileResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	s := resource_node_profile.NodeProfileResourceSchema(ctx)

	spec := s.Attributes["spec"].(schema.SingleNestedAttribute)
	password := spec.Attributes["onboarding_password"].(schema.StringAttribute)
	password.Description = "The password to use when onboarding TopoNodes referencing this NodeProfile, e.g. admin. Terraform stores it in the state; `onboarding_password_wo` keeps it out, and conflicts with it."
	password.MarkdownDescription = password.Description
	password.PlanModifiers = append(password.PlanModifiers, onboardingPasswordDefault{def: password.Default})
	password.Default = nil
	spec.Attributes["onboarding_password"] = password
	s.Attributes["spec"] = spec

	s.Attributes["onboarding_password_wo"] = schema.StringAttribute{
		Optional:            true,
		Sensitive:           true,
		WriteOnly:           true,
		Description:         "Write-only onboarding password, sent to EDA as `spec.onboarding_password` and never stored in the plan or the state; requires Terraform or OpenTofu 1.11 or later. Change `onboarding_password_wo_version` to send a new value. Conflicts with `spec.onboarding_password`.",
		MarkdownDescription: "Write-only onboarding password, sent to EDA as `spec.onboarding_password` and never stored in the plan or the state; requires Terraform or OpenTofu 1.11 or later. Change `onboarding_password_wo_version` to send a new value. Conflicts with `spec.onboarding_password`.",
	}
	s.Attributes["onboarding_password_wo_version"] = schema.Int64Attribute{
		Optional:            true,
		Description:         "Version of `onboarding_password_wo`, required with it: Terraform does not store the write-only value, so changing this version is what updates the onboarding password in EDA.",
		MarkdownDescription: "Version of `onboarding_password_wo`, required with it: Terraform does not store the write-only value, so changing this version is what updates the onboarding password in EDA.",
	}

	resp.Schema = s
}

func (r *nodeProfileResource) ConfigValidators(ctx context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.Conflicting(
			path.MatchRoot("spec").AtName("onboarding_password"),
			path.MatchRoot("onboarding_password_wo"),
		),
		resourcevalidator.RequiredTogether(
			path.MatchRoot("onboarding_password_wo"),
			path.MatchRoot("onboarding_password_wo_version"),
		),
	}
}

// onboardingPasswordDefault replaces the schema default of
// spec.onboarding_password: it plans that default when the configuration
// sets neither onboarding password, and no value when it sets the write-only
// one, so that the plan and the state show no password that EDA does not
// have. A schema default would be planned first and then reset, which marks
// every computed attribute unknown in each plan.
type onboardingPasswordDefault struct {
	def defaults.String
}

func (m onboardingPasswordDefault) Description(ctx context.Context) string {
	return "Plans the default onboarding password unless onboarding_password_wo is set."
}

func (m onboardingPasswordDefault) MarkdownDescription(ctx context.Context) string {
	return "Plans the default onboarding password unless `onboarding_password_wo` is set."
}

func (m onboardingPasswordDefault) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if !req.ConfigValue.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var version types.Int64
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("onboarding_password_wo_version"), &version)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !version.IsNull() {
		resp.PlanValue = types.StringNull()
		return
	}
	if m.def == nil {
		return
	}

	defResp := defaults.StringResponse{}
	m.def.DefaultString(ctx, defaults.StringRequest{Path: req.Path}, &defResp)
	resp.Diagnostics.Append(defResp.Diagnostics...)
	resp.PlanValue = defResp.PlanValue
}

// requestBody builds the API request body from the plan, with the
// write-only onboarding password from the configuration.
func (r *nodeProfileResource) requestBody(ctx context.Context, data *nodeProfileResourceModel, passwordWo types.String) (map[string]any, error) {
	// Initialize unknown values with null defaults
	if err := tfutils.FillMissingValues(ctx, &data.NodeProfileModel); err != nil {
		return nil, fmt.Errorf("filling missing values: %w", err)
	}

	// Convert Terraform model to API request body
	reqBody, err := tfutils.ModelToAnyMap(ctx, &data.NodeProfileModel)
	if err != nil {
		return nil, err
	}

	if data.writeOnly() {
		if err := tfutils.SetAt(reqBody, passwordWo.ValueString(), "spec", "onboardingPassword"); err != nil {
			return nil, err
		}
	}
	return reqBody, nil
}

func (r *nodeProfileResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data nodeProfileResourceModel
	var passwordWo types.String

	// Read Terraform plan data into the model, and the write-only onboarding
	// password, which only the configuration holds
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("onboarding_password_wo"), &passwordWo)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.OnboardingPassword.ValueString(), passwordWo.ValueString())

	reqBody, err := r.requestBody(ctx, &data, passwordWo)
	if err != nil {
		resp.Diagnostics.AddError("Error building request", err.Error())
		return
	}

	// Create API call logic
	tflog.Info(ctx, "Create()::API request", map[string]any{
		"path": create_rs_nodeProfile,
		"body": spew.Sdump(reqBody),
	})

	t0 := time.Now()
	result := map[string]any{}

	err = r.client.Create(ctx, create_rs_nodeProfile, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
	}, reqBody, &result)

	tflog.Info(ctx, "Create()::API returned", map[string]any{
		"path":      create_rs_nodeProfile,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error creating resource", err.Error())
		return
	}

	// Read the resource again to populate any values not available in the response from Create()
	t0 = time.Now()

	err = r.client.Get(ctx, read_rs_nodeProfile, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, &result)

	ctx = tfutils.MaskSecrets(ctx, tfutils.StringAt(result, "spec", "onboardingPassword"))

	tflog.Info(ctx, "Read()::API returned", map[string]any{
		"path":      read_rs_nodeProfile,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error reading resource", err.Error())
		return
	}

	// Convert API response to Terraform model
	err = tfutils.AnyMapToModel(ctx, result, &data.NodeProfileModel)
	if err != nil {
		resp.Diagnostics.AddError("Failed to build response from API result", err.Error())
		return
	}
	data.clearPassword()

	// Save created data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, data)...)
}

func (r *nodeProfileResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data nodeProfileResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.OnboardingPassword.ValueString())

	// Read API call logic
	tflog.Info(ctx, "Read()::API request", map[string]any{
		"path": read_rs_nodeProfile,
		"data": spew.Sdump(data),
	})

	t0 := time.Now()
	result := map[string]any{}

	err := r.client.Get(ctx, read_rs_nodeProfile, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, &result)

	ctx = tfutils.MaskSecrets(ctx, tfutils.StringAt(result, "spec", "onboardingPassword"))

	tflog.Info(ctx, "Read()::API returned", map[string]any{
		"path":      read_rs_nodeProfile,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error reading resource", err.Error())
		return
	}

	// Convert API response to Terraform model
	err = tfutils.AnyMapToModel(ctx, result, &data.NodeProfileModel)
	if err != nil {
		resp.Diagnostics.AddError("Failed to build response from API result", err.Error())
		return
	}
	data.clearPassword()

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *nodeProfileResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data nodeProfileResourceModel
	var passwordWo types.String

	// Read Terraform plan data into the model, and the write-only onboarding
	// password, which only the configuration holds: the update replaces the
	// whole resource, so it always sends the password
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("onboarding_password_wo"), &passwordWo)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.OnboardingPassword.ValueString(), passwordWo.ValueString())

	reqBody, err := r.requestBody(ctx, &data, passwordWo)
	if err != nil {
		resp.Diagnostics.AddError("Error building request", err.Error())
		return
	}

	// Update API call logic
	tflog.Info(ctx, "Update()::API request", map[string]any{
		"path": update_rs_nodeProfile,
		"body": spew.Sdump(reqBody),
	})

	t0 := time.Now()
	result := map[string]any{}

	err = r.client.Update(ctx, update_rs_nodeProfile, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, reqBody, &result)

	tflog.Info(ctx, "Update()::API returned", map[string]any{
		"path":      update_rs_nodeProfile,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error updating resource", err.Error())
		return
	}

	// Read the resource again to populate any values not available in the response from Update()
	t0 = time.Now()

	err = r.client.Get(ctx, read_rs_nodeProfile, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, &result)

	ctx = tfutils.MaskSecrets(ctx, tfutils.StringAt(result, "spec", "onboardingPassword"))

	tflog.Info(ctx, "Read()::API returned", map[string]any{
		"path":      read_rs_nodeProfile,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error reading resource", err.Error())
		return
	}

	// Convert API response to Terraform model
	err = tfutils.AnyMapToModel(ctx, result, &data.NodeProfileModel)
	if err != nil {
		resp.Diagnostics.AddError("Failed to build response from API result", err.Error())
		return
	}
	data.clearPassword()

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *nodeProfileResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data nodeProfileResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.OnboardingPassword.ValueString())

	// Delete API call logic
	tflog.Info(ctx, "Delete()::API request", map[string]any{
		"path": delete_rs_nodeProfile,
		"data": spew.Sdump(data),
	})

	t0 := time.Now()
	result := map[string]any{}

	err := r.client.Delete(ctx, delete_rs_nodeProfile, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, &result)

	ctx = tfutils.MaskSecrets(ctx, tfutils.StringAt(result, "spec", "onboardingPassword"))

	tflog.Info(ctx, "Delete()::API returned", map[string]any{
		"path":      delete_rs_nodeProfile,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error deleting resource", err.Error())
		return
	}
}

// Configure adds the provider configured client to the resource.
func (r *nodeProfileResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	// Add a nil check when handling ProviderData because Terraform
	// sets that data after it calls the ConfigureProvider RPC.
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*apiclient.EdaApiClient)

	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *api.EdaApiClient, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}
	r.client = client
}

// ImportState implements resource.ResourceWithImportState.
func (r *nodeProfileResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) < 2 {
		resp.Diagnostics.AddError("Invalid ID", fmt.Sprintf("Expected format: id = <namespace/name>, got: id = %s", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("metadata").AtName("namespace"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("metadata").AtName("name"), parts[1])...)
}
