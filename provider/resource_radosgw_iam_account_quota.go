package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                = &AccountQuotaResource{}
	_ resource.ResourceWithImportState = &AccountQuotaResource{}
	_ resource.ResourceWithModifyPlan  = &AccountQuotaResource{}
)

func NewIAMAccountQuotaResource() resource.Resource {
	return &AccountQuotaResource{}
}

// AccountQuotaResource manages account-level and account default-bucket quotas
// in RadosGW.
type AccountQuotaResource struct {
	client *RadosgwClient
}

// AccountQuotaResourceModel describes the resource data model for account quotas.
type AccountQuotaResourceModel struct {
	AccountID  types.String `tfsdk:"account_id"`
	Type       types.String `tfsdk:"type"`
	Enabled    types.Bool   `tfsdk:"enabled"`
	MaxSize    types.Int64  `tfsdk:"max_size"`
	MaxObjects types.Int64  `tfsdk:"max_objects"`
}

func (r *AccountQuotaResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_iam_account_quota"
}

func (r *AccountQuotaResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages account-level quotas in RadosGW. This resource configures storage and object limits for an account.\n\n" +
			"**Important:** This resource manages quotas at the **account level**, not individual bucket quotas. There are two types:\n\n" +
			"- **Account quota** (`type = \"account\"`): Sets the total storage and object limit across ALL buckets owned by the account.\n\n" +
			"- **Bucket quota** (`type = \"bucket\"`): Sets the default per-bucket limit applied to EACH bucket owned by the account (unless overridden by an individual bucket quota).\n\n" +
			"Upon deletion, the quota is disabled and reset to unlimited (quotas are properties of accounts and cannot be removed).\n\n" +
			"~> **Ceph version:** Setting account quotas via the Admin Ops API requires **Ceph 20 (Tentacle 20.2.2+)** or later. It is not available on Squid (19.x) or Tentacle before 20.2.2. When the provider's `ceph_version` targets an older major release, this resource is rejected at plan time.\n\n" +
			"~> **Note:** This resource requires the `accounts=*` capability on the RadosGW user configured in the provider.",

		Attributes: map[string]schema.Attribute{
			"account_id": schema.StringAttribute{
				MarkdownDescription: "The RadosGW account ID to configure quotas for (format: `RGW` followed by 17 digits).",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(accountIDRegexp, "must be \"RGW\" followed by 17 digits"),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"type": schema.StringAttribute{
				MarkdownDescription: "The quota type:\n" +
					"  - `account`: Total quota across all buckets owned by the account combined\n" +
					"  - `bucket`: Default per-bucket quota applied to each bucket owned by the account",
				Required: true,
				Validators: []validator.String{
					stringvalidator.OneOf(admin.AccountQuotaTypeAccount, admin.AccountQuotaTypeBucket),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the quota is enabled. Default: `true`.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
			},
			"max_size": schema.Int64Attribute{
				MarkdownDescription: "Maximum size in bytes. Use `-1` for unlimited. Default: `-1`.",
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(-1),
			},
			"max_objects": schema.Int64Attribute{
				MarkdownDescription: "Maximum number of objects. Use `-1` for unlimited. Default: `-1`.",
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(-1),
			},
		},
	}
}

func (r *AccountQuotaResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*RadosgwClient)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *RadosgwClient, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}

	r.client = client
}

// ModifyPlan rejects the resource on clusters older than Tentacle (20.x), where
// the Admin Ops account quota endpoint does not exist.
func (r *AccountQuotaResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || r.client == nil || r.client.CephVersion.GreaterThanOrEqual(CephVersion_Tentacle) {
		return
	}
	resp.Diagnostics.AddError(
		"radosgw_iam_account_quota requires Ceph 20 (Tentacle 20.2.2+)",
		fmt.Sprintf("Setting account quotas via the Admin Ops API requires Ceph 20.2.2 (Tentacle) or later, "+
			"but the provider targets %s. Set the provider `ceph_version` to `20`/`tentacle` or newer on a "+
			"supported cluster to use this resource.", r.client.CephVersion),
	)
}

func (r *AccountQuotaResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data AccountQuotaResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	spec := buildAccountQuotaSpec(&data)

	tflog.Debug(ctx, "Creating RadosGW account quota", map[string]any{
		"account_id": spec.ID,
		"type":       spec.QuotaType,
		"enabled":    *spec.Enabled,
	})

	err := retryOnConcurrentModification(ctx, fmt.Sprintf("SetAccountQuota %s/%s", spec.QuotaType, spec.ID), func() error {
		return r.client.Admin.SetAccountQuota(ctx, spec)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Creating Account Quota",
			fmt.Sprintf("Could not create %s quota for account %s: %s", spec.QuotaType, spec.ID, err.Error()),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AccountQuotaResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data AccountQuotaResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	accountID := data.AccountID.ValueString()
	quotaType := data.Type.ValueString()

	tflog.Debug(ctx, "Reading RadosGW account quota", map[string]any{
		"account_id": accountID,
		"type":       quotaType,
	})

	account, err := r.client.Admin.GetAccount(ctx, accountID)
	if err != nil {
		if isAccountNotFoundError(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Error Reading Account Quota",
			fmt.Sprintf("Could not read %s quota for account %s: %s", quotaType, accountID, err.Error()),
		)
		return
	}

	quotaSpec := selectAccountQuotaSpec(account, quotaType)
	data.Enabled, data.MaxSize, data.MaxObjects = accountQuotaValuesFromSpec(quotaSpec)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AccountQuotaResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data AccountQuotaResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	spec := buildAccountQuotaSpec(&data)

	tflog.Debug(ctx, "Updating RadosGW account quota", map[string]any{
		"account_id": spec.ID,
		"type":       spec.QuotaType,
		"enabled":    *spec.Enabled,
	})

	err := retryOnConcurrentModification(ctx, fmt.Sprintf("UpdateAccountQuota %s/%s", spec.QuotaType, spec.ID), func() error {
		return r.client.Admin.SetAccountQuota(ctx, spec)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Updating Account Quota",
			fmt.Sprintf("Could not update %s quota for account %s: %s", spec.QuotaType, spec.ID, err.Error()),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AccountQuotaResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data AccountQuotaResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	accountID := data.AccountID.ValueString()
	quotaType := data.Type.ValueString()

	// Disable and reset the quota to unlimited on delete (quotas are account
	// properties and cannot be removed).
	enabled := false
	maxSize := int64(-1)
	maxObjects := int64(-1)

	spec := admin.AccountQuotaSpec{
		ID:         accountID,
		QuotaType:  quotaType,
		Enabled:    &enabled,
		MaxSize:    &maxSize,
		MaxObjects: &maxObjects,
	}

	tflog.Debug(ctx, "Disabling RadosGW account quota on delete", map[string]any{
		"account_id": accountID,
		"type":       quotaType,
	})

	err := retryOnConcurrentModification(ctx, fmt.Sprintf("DeleteAccountQuota %s/%s", quotaType, accountID), func() error {
		return r.client.Admin.SetAccountQuota(ctx, spec)
	})
	if err != nil && !isAccountNotFoundError(err) {
		resp.Diagnostics.AddError(
			"Error Deleting Account Quota",
			fmt.Sprintf("Could not disable %s quota for account %s: %s", quotaType, accountID, err.Error()),
		)
		return
	}
}

func (r *AccountQuotaResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	accountID, quotaType, err := parseAccountQuotaImportID(req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Import ID", err.Error())
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("account_id"), accountID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("type"), quotaType)...)
}

// buildAccountQuotaSpec constructs an admin.AccountQuotaSpec from the resource
// model, normalizing null limits to -1 (unlimited).
func buildAccountQuotaSpec(data *AccountQuotaResourceModel) admin.AccountQuotaSpec {
	enabled := data.Enabled.ValueBool()
	maxSize := int64(-1)
	if !data.MaxSize.IsNull() && !data.MaxSize.IsUnknown() {
		maxSize = data.MaxSize.ValueInt64()
	} else {
		data.MaxSize = types.Int64Value(-1)
	}
	maxObjects := int64(-1)
	if !data.MaxObjects.IsNull() && !data.MaxObjects.IsUnknown() {
		maxObjects = data.MaxObjects.ValueInt64()
	} else {
		data.MaxObjects = types.Int64Value(-1)
	}

	return admin.AccountQuotaSpec{
		ID:         data.AccountID.ValueString(),
		QuotaType:  data.Type.ValueString(),
		Enabled:    &enabled,
		MaxSize:    &maxSize,
		MaxObjects: &maxObjects,
	}
}

// selectAccountQuotaSpec returns the account-level or default-bucket QuotaSpec
// from a GetAccount response.
func selectAccountQuotaSpec(account admin.Account, quotaType string) admin.QuotaSpec {
	if quotaType == admin.AccountQuotaTypeAccount {
		return account.Quota
	}
	return account.BucketQuota
}

// accountQuotaValuesFromSpec converts an admin.QuotaSpec to Terraform values,
// normalizing negative RGW unlimited sentinels (such as -1024) to -1.
func accountQuotaValuesFromSpec(spec admin.QuotaSpec) (enabled types.Bool, maxSize types.Int64, maxObjects types.Int64) {
	if spec.Enabled != nil {
		enabled = types.BoolValue(*spec.Enabled)
	} else {
		enabled = types.BoolValue(false)
	}

	if spec.MaxSize != nil {
		maxSize = types.Int64Value(normalizeQuotaLimit(*spec.MaxSize))
	} else {
		maxSize = types.Int64Value(-1)
	}

	if spec.MaxObjects != nil {
		maxObjects = types.Int64Value(normalizeQuotaLimit(*spec.MaxObjects))
	} else {
		maxObjects = types.Int64Value(-1)
	}

	return enabled, maxSize, maxObjects
}

// parseAccountQuotaImportID parses an import ID of the form "account_id:type"
// where account_id matches accountIDRegexp and type is "account" or "bucket".
func parseAccountQuotaImportID(id string) (accountID, quotaType string, err error) {
	parts := strings.SplitN(id, ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("import ID must be in the format 'account_id:type' (e.g. 'RGW01234567890123456:account' or 'RGW01234567890123456:bucket')")
	}
	accountID, quotaType = parts[0], parts[1]
	if !accountIDRegexp.MatchString(accountID) {
		return "", "", fmt.Errorf("account_id must be \"RGW\" followed by 17 digits, got: %s", accountID)
	}
	if quotaType != admin.AccountQuotaTypeAccount && quotaType != admin.AccountQuotaTypeBucket {
		return "", "", fmt.Errorf("quota type must be '%s' or '%s', got: %s", admin.AccountQuotaTypeAccount, admin.AccountQuotaTypeBucket, quotaType)
	}
	return accountID, quotaType, nil
}
