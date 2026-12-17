package provider

import (
	"context"
	"fmt"

	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ datasource.DataSource = &AccountQuotaDataSource{}

func NewIAMAccountQuotaDataSource() datasource.DataSource {
	return &AccountQuotaDataSource{}
}

// AccountQuotaDataSource retrieves account-level or account default-bucket
// quota information from RadosGW.
type AccountQuotaDataSource struct {
	client *RadosgwClient
}

// AccountQuotaDataSourceModel describes the data source data model.
type AccountQuotaDataSourceModel struct {
	AccountID  types.String `tfsdk:"account_id"`
	Type       types.String `tfsdk:"type"`
	Enabled    types.Bool   `tfsdk:"enabled"`
	MaxSize    types.Int64  `tfsdk:"max_size"`
	MaxObjects types.Int64  `tfsdk:"max_objects"`
	ID         types.String `tfsdk:"id"`
}

func (d *AccountQuotaDataSource) Metadata(ctx context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_iam_account_quota"
}

func (d *AccountQuotaDataSource) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Retrieves account-level quota information from RadosGW.\n\n" +
			"**Important:** This data source reads quotas at the **account level**, not individual bucket quotas. There are two types:\n\n" +
			"- **Account quota** (`type = \"account\"`): The total storage and object limit across ALL buckets owned by the account.\n\n" +
			"- **Bucket quota** (`type = \"bucket\"`): The default per-bucket limit applied to EACH bucket owned by the account.\n\n" +
			"~> **Note:** Accounts require Ceph Squid (19.x) or later. On Squid and Ceph 20.2.1, reading an account requires a system user (`--system`) due to a capability-name bug; Ceph 20.2.2+ works with `accounts=read` or `accounts=*`.",

		Attributes: map[string]schema.Attribute{
			"account_id": schema.StringAttribute{
				MarkdownDescription: "The RadosGW account ID to retrieve quota for (format: `RGW` followed by 17 digits).",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(accountIDRegexp, "must be \"RGW\" followed by 17 digits"),
				},
			},
			"type": schema.StringAttribute{
				MarkdownDescription: "The quota type to retrieve:\n" +
					"  - `account`: Total quota across all buckets owned by the account combined\n" +
					"  - `bucket`: Default per-bucket quota applied to each bucket owned by the account",
				Required: true,
				Validators: []validator.String{
					stringvalidator.OneOf(admin.AccountQuotaTypeAccount, admin.AccountQuotaTypeBucket),
				},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the quota is enabled.",
				Computed:            true,
			},
			"max_size": schema.Int64Attribute{
				MarkdownDescription: "Maximum size in bytes. `-1` means unlimited.",
				Computed:            true,
			},
			"max_objects": schema.Int64Attribute{
				MarkdownDescription: "Maximum number of objects. `-1` means unlimited.",
				Computed:            true,
			},
			"id": schema.StringAttribute{
				MarkdownDescription: "The data source identifier in format `account_id:type`.",
				Computed:            true,
			},
		},
	}
}

func (d *AccountQuotaDataSource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*RadosgwClient)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *RadosgwClient, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}

	d.client = client
}

func (d *AccountQuotaDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config AccountQuotaDataSourceModel

	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	accountID := config.AccountID.ValueString()
	quotaType := config.Type.ValueString()

	tflog.Debug(ctx, "Reading RadosGW account quota data source", map[string]any{
		"account_id": accountID,
		"type":       quotaType,
	})

	account, err := d.client.Admin.GetAccount(ctx, accountID)
	if err != nil {
		if isAccountNotFoundError(err) {
			resp.Diagnostics.AddError(
				"Account Not Found",
				fmt.Sprintf("Account with ID %q does not exist.", accountID),
			)
			return
		}
		resp.Diagnostics.AddError(
			"Error Reading Account Quota",
			fmt.Sprintf("Could not read %s quota for account %q: %s", quotaType, accountID, err.Error()),
		)
		return
	}

	quotaSpec := selectAccountQuotaSpec(account, quotaType)
	config.Enabled, config.MaxSize, config.MaxObjects = accountQuotaValuesFromSpec(quotaSpec)
	config.ID = types.StringValue(fmt.Sprintf("%s:%s", accountID, quotaType))

	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}
