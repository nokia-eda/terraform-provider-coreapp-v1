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
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/nokia/eda/apps/terraform-provider-coreapp/internal/eda/apiclient"
	"github.com/nokia/eda/apps/terraform-provider-coreapp/internal/resource_node_user"
	"github.com/nokia/eda/apps/terraform-provider-coreapp/internal/tfutils"
)

const (
	create_rs_nodeUser = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeusers"
	read_rs_nodeUser   = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeusers/{name}"
	update_rs_nodeUser = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeusers/{name}"
	delete_rs_nodeUser = "/apps/core.eda.nokia.com/v1/namespaces/{namespace}/nodeusers/{name}"
)

var (
	_ resource.Resource                     = (*nodeUserResource)(nil)
	_ resource.ResourceWithConfigure        = (*nodeUserResource)(nil)
	_ resource.ResourceWithConfigValidators = (*nodeUserResource)(nil)
	_ resource.ResourceWithImportState      = (*nodeUserResource)(nil)
)

func NewNodeUserResource() resource.Resource {
	return &nodeUserResource{}
}

type nodeUserResource struct {
	client *apiclient.EdaApiClient
}

// nodeUserResourceModel adds the write-only password, which the API does not
// know, to the generated model: the tfutils conversions get the embedded
// NodeUserModel only.
type nodeUserResourceModel struct {
	resource_node_user.NodeUserModel
	PasswordWo        types.String `tfsdk:"password_wo"`
	PasswordWoVersion types.Int64  `tfsdk:"password_wo_version"`
}

// writeOnly reports whether the password is the write-only one, which the
// state must not hold: password_wo_version is set with password_wo only.
func (m *nodeUserResourceModel) writeOnly() bool {
	return !m.PasswordWoVersion.IsNull()
}

// clearPassword keeps the password that the API returns out of the state
// when the write-only password is used.
func (m *nodeUserResourceModel) clearPassword() {
	if m.writeOnly() {
		m.Spec.Password = types.StringNull()
	}
}

func (r *nodeUserResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_node_user"
}

func (r *nodeUserResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	s := resource_node_user.NodeUserResourceSchema(ctx)

	spec := s.Attributes["spec"].(schema.SingleNestedAttribute)
	password := spec.Attributes["password"].(schema.StringAttribute)
	password.Required = false
	password.Optional = true
	password.Description = "Password for this user. Terraform stores it in the state; `password_wo` keeps it out. Exactly one of `spec.password` and `password_wo` is required."
	password.MarkdownDescription = password.Description
	spec.Attributes["password"] = password
	s.Attributes["spec"] = spec

	s.Attributes["password_wo"] = schema.StringAttribute{
		Optional:            true,
		Sensitive:           true,
		WriteOnly:           true,
		Description:         "Write-only password for this user, sent to EDA as `spec.password` and never stored in the plan or the state; requires Terraform or OpenTofu 1.11 or later. Change `password_wo_version` to send a new value. Exactly one of `spec.password` and `password_wo` is required.",
		MarkdownDescription: "Write-only password for this user, sent to EDA as `spec.password` and never stored in the plan or the state; requires Terraform or OpenTofu 1.11 or later. Change `password_wo_version` to send a new value. Exactly one of `spec.password` and `password_wo` is required.",
	}
	s.Attributes["password_wo_version"] = schema.Int64Attribute{
		Optional:            true,
		Description:         "Version of `password_wo`, required with it: Terraform does not store the write-only value, so changing this version is what updates the password in EDA.",
		MarkdownDescription: "Version of `password_wo`, required with it: Terraform does not store the write-only value, so changing this version is what updates the password in EDA.",
	}

	resp.Schema = s
}

func (r *nodeUserResource) ConfigValidators(ctx context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.ExactlyOneOf(
			path.MatchRoot("spec").AtName("password"),
			path.MatchRoot("password_wo"),
		),
		resourcevalidator.RequiredTogether(
			path.MatchRoot("password_wo"),
			path.MatchRoot("password_wo_version"),
		),
	}
}

// requestBody builds the API request body from the plan, with the
// write-only password from the configuration.
func (r *nodeUserResource) requestBody(ctx context.Context, data *nodeUserResourceModel, passwordWo types.String) (map[string]any, error) {
	// Initialize unknown values with null defaults
	if err := tfutils.FillMissingValues(ctx, &data.NodeUserModel); err != nil {
		return nil, fmt.Errorf("filling missing values: %w", err)
	}

	// Convert Terraform model to API request body
	reqBody, err := tfutils.ModelToAnyMap(ctx, &data.NodeUserModel)
	if err != nil {
		return nil, err
	}

	if data.writeOnly() {
		if err := tfutils.SetAt(reqBody, passwordWo.ValueString(), "spec", "password"); err != nil {
			return nil, err
		}
	}
	return reqBody, nil
}

func (r *nodeUserResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data nodeUserResourceModel
	var passwordWo types.String

	// Read Terraform plan data into the model, and the write-only password,
	// which only the configuration holds
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("password_wo"), &passwordWo)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.Password.ValueString(), passwordWo.ValueString())

	reqBody, err := r.requestBody(ctx, &data, passwordWo)
	if err != nil {
		resp.Diagnostics.AddError("Error building request", err.Error())
		return
	}

	// Create API call logic
	tflog.Info(ctx, "Create()::API request", map[string]any{
		"path": create_rs_nodeUser,
		"body": spew.Sdump(reqBody),
	})

	t0 := time.Now()
	result := map[string]any{}

	err = r.client.Create(ctx, create_rs_nodeUser, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
	}, reqBody, &result)

	tflog.Info(ctx, "Create()::API returned", map[string]any{
		"path":      create_rs_nodeUser,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error creating resource", err.Error())
		return
	}

	// Convert API response to Terraform model
	err = tfutils.AnyMapToModel(ctx, result, &data.NodeUserModel)
	if err != nil {
		resp.Diagnostics.AddError("Failed to build response from API result", err.Error())
		return
	}
	data.clearPassword()

	// Save created data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, data)...)
}

func (r *nodeUserResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data nodeUserResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.Password.ValueString())

	// Read API call logic
	tflog.Info(ctx, "Read()::API request", map[string]any{
		"path": read_rs_nodeUser,
		"data": spew.Sdump(data),
	})

	t0 := time.Now()
	result := map[string]any{}

	err := r.client.Get(ctx, read_rs_nodeUser, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, &result)

	ctx = tfutils.MaskSecrets(ctx, tfutils.StringAt(result, "spec", "password"))

	tflog.Info(ctx, "Read()::API returned", map[string]any{
		"path":      read_rs_nodeUser,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error reading resource", err.Error())
		return
	}

	// Convert API response to Terraform model
	err = tfutils.AnyMapToModel(ctx, result, &data.NodeUserModel)
	if err != nil {
		resp.Diagnostics.AddError("Failed to build response from API result", err.Error())
		return
	}
	data.clearPassword()

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *nodeUserResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data nodeUserResourceModel
	var passwordWo types.String

	// Read Terraform plan data into the model, and the write-only password,
	// which only the configuration holds: the update replaces the whole
	// resource, so it always sends the password
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("password_wo"), &passwordWo)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.Password.ValueString(), passwordWo.ValueString())

	reqBody, err := r.requestBody(ctx, &data, passwordWo)
	if err != nil {
		resp.Diagnostics.AddError("Error building request", err.Error())
		return
	}

	// Update API call logic
	tflog.Info(ctx, "Update()::API request", map[string]any{
		"path": update_rs_nodeUser,
		"body": spew.Sdump(reqBody),
	})

	t0 := time.Now()
	result := map[string]any{}

	err = r.client.Update(ctx, update_rs_nodeUser, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, reqBody, &result)

	tflog.Info(ctx, "Update()::API returned", map[string]any{
		"path":      update_rs_nodeUser,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error updating resource", err.Error())
		return
	}

	// Convert API response to Terraform model
	err = tfutils.AnyMapToModel(ctx, result, &data.NodeUserModel)
	if err != nil {
		resp.Diagnostics.AddError("Failed to build response from API result", err.Error())
		return
	}
	data.clearPassword()

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *nodeUserResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data nodeUserResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tfutils.MaskSecrets(ctx, data.Spec.Password.ValueString())

	// Delete API call logic
	tflog.Info(ctx, "Delete()::API request", map[string]any{
		"path": delete_rs_nodeUser,
		"data": spew.Sdump(data),
	})

	t0 := time.Now()
	result := map[string]any{}

	err := r.client.Delete(ctx, delete_rs_nodeUser, map[string]string{
		"namespace": tfutils.StringValue(data.Metadata.Namespace),
		"name":      tfutils.StringValue(data.Metadata.Name),
	}, &result)

	ctx = tfutils.MaskSecrets(ctx, tfutils.StringAt(result, "spec", "password"))

	tflog.Info(ctx, "Delete()::API returned", map[string]any{
		"path":      delete_rs_nodeUser,
		"result":    spew.Sdump(result),
		"timeTaken": time.Since(t0).String(),
	})

	if err != nil {
		resp.Diagnostics.AddError("Error deleting resource", err.Error())
		return
	}
}

// Configure adds the provider configured client to the resource.
func (r *nodeUserResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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
func (r *nodeUserResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) < 2 {
		resp.Diagnostics.AddError("Invalid ID", fmt.Sprintf("Expected format: id = <namespace/name>, got: id = %s", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("metadata").AtName("namespace"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("metadata").AtName("name"), parts[1])...)
}
