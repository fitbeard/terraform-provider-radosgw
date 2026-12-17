package provider

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3control"
	smithyendpoints "github.com/aws/smithy-go/endpoints"
	"github.com/aws/smithy-go/middleware"
	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure RadosgwProvider satisfies various provider interfaces.
var _ provider.Provider = &RadosgwProvider{}

// RadosgwProvider defines the provider implementation.
type RadosgwProvider struct {
	// version is set to the provider version on release, "dev" when the
	// provider is built and ran locally, and "test" when running acceptance
	// testing.
	version string
}

// RadosgwProviderModel describes the provider data model.
type RadosgwProviderModel struct {
	Endpoint              types.String `tfsdk:"endpoint"`
	AccessKey             types.String `tfsdk:"access_key"`
	SecretKey             types.String `tfsdk:"secret_key"`
	TLSInsecureSkipVerify types.Bool   `tfsdk:"tls_insecure_skip_verify"`
	RootCACertificate     types.String `tfsdk:"root_ca_certificate"`
	RootCACertificateFile types.String `tfsdk:"root_ca_certificate_file"`
	CephVersion           types.String `tfsdk:"ceph_version"`

	AssumeRole                *assumeRoleModel                `tfsdk:"assume_role"`
	AssumeRoleWithWebIdentity *assumeRoleWithWebIdentityModel `tfsdk:"assume_role_with_web_identity"`
}

// assumeRoleModel is the provider's assume_role block — static credentials are
// exchanged for temporary ones via STS AssumeRole before building the clients.
type assumeRoleModel struct {
	RoleARN     types.String `tfsdk:"role_arn"`
	SessionName types.String `tfsdk:"session_name"`
	Policy      types.String `tfsdk:"policy"`
	Duration    types.String `tfsdk:"duration"`
}

// assumeRoleWithWebIdentityModel is the provider's assume_role_with_web_identity
// block — a web identity token (OIDC JWT) is exchanged for temporary credentials
// via STS AssumeRoleWithWebIdentity (anonymous), so no static credentials are
// required.
type assumeRoleWithWebIdentityModel struct {
	RoleARN              types.String `tfsdk:"role_arn"`
	SessionName          types.String `tfsdk:"session_name"`
	WebIdentityToken     types.String `tfsdk:"web_identity_token"`
	WebIdentityTokenFile types.String `tfsdk:"web_identity_token_file"`
	Policy               types.String `tfsdk:"policy"`
	Duration             types.String `tfsdk:"duration"`
}

// assumeRoleHasUnknown reports whether any assume_role attribute is unknown at
// plan time (e.g. role_arn sourced from a resource created in the same apply),
// so client creation can be deferred to apply like the top-level credentials.
func assumeRoleHasUnknown(m *assumeRoleModel) bool {
	if m == nil {
		return false
	}
	return m.RoleARN.IsUnknown() ||
		m.SessionName.IsUnknown() ||
		m.Policy.IsUnknown() ||
		m.Duration.IsUnknown()
}

// assumeRoleWithWebIdentityHasUnknown reports whether any
// assume_role_with_web_identity attribute is unknown at plan time (e.g. the
// web_identity_token sourced from a resource created in the same apply).
func assumeRoleWithWebIdentityHasUnknown(m *assumeRoleWithWebIdentityModel) bool {
	if m == nil {
		return false
	}
	return m.RoleARN.IsUnknown() ||
		m.SessionName.IsUnknown() ||
		m.WebIdentityToken.IsUnknown() ||
		m.WebIdentityTokenFile.IsUnknown() ||
		m.Policy.IsUnknown() ||
		m.Duration.IsUnknown()
}

// RadosgwClient holds the shared admin, S3, S3Control, and IAM/STS clients plus
// the effective credentials. When the provider assumes a role, these are the
// temporary credentials (AccessKey/SecretKey/SessionToken).
type RadosgwClient struct {
	Admin     *admin.API
	S3        *s3.Client
	S3Control *s3control.Client
	IAM       *IAMClient

	Endpoint     string
	AccessKey    string
	SecretKey    string
	SessionToken string
	HTTPClient   HTTPClient

	// CephVersion is the effective major Ceph release the provider targets, used
	// to gate version-dependent behavior (e.g. OIDC in-place updates, bucket
	// rate-limit list/delete ops). It defaults to the newest known release when
	// the ceph_version attribute is not set.
	CephVersion CephVersion
}

// disableS3ControlHostPrefix is an AWS SDK middleware customization that turns
// off the account-id endpoint host prefixing the SDK applies to S3 Control
// requests. The SDK registers an "EndpointHostPrefix" finalize middleware that
// rewrites the request host to <account-id>.<host>, which requires wildcard DNS.
// RadosGW instead identifies the account from the x-amz-account-id header (still
// sent) and ignores the hostname, so we remove that middleware to keep requests
// on the plain configured endpoint — no wildcard DNS required. The error is
// ignored for operations that have no such middleware.
func disableS3ControlHostPrefix(stack *middleware.Stack) error {
	// The SDK registers an "EndpointHostPrefix" finalize middleware that, even
	// after a custom endpoint resolver runs, prepends <account-id>. to the host.
	// Remove it so the request stays on the plain endpoint. Tolerate operations
	// that don't register it.
	_, _ = stack.Finalize.Remove("EndpointHostPrefix")
	return nil
}

const (
	defaultMaxIdleConns        = 64
	defaultMaxIdleConnsPerHost = 32
)

// newHTTPClient constructs an *http.Client by cloning http.DefaultTransport so
// proxy environment variables (HTTP_PROXY/HTTPS_PROXY/NO_PROXY), dial/TLS
// handshake timeouts, idle connection reaping, and HTTP/2 remain active while
// raising per-host idle connection limits for Terraform's parallel execution.
func newHTTPClient(tlsConfig *tls.Config) *http.Client {
	var transport *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = dt.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.TLSClientConfig = tlsConfig
	if transport.MaxIdleConns < defaultMaxIdleConns {
		transport.MaxIdleConns = defaultMaxIdleConns
	}
	if transport.MaxIdleConnsPerHost < defaultMaxIdleConnsPerHost {
		transport.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	}
	return &http.Client{
		Transport: transport,
	}
}

// s3controlPlainEndpointResolver resolves every S3 Control request to the plain
// configured endpoint. The default s3control endpoint ruleset folds the account
// id into the hostname (<account-id>.<host>); RadosGW ignores the hostname and
// routes by the x-amz-account-id header, so we bypass the ruleset entirely and
// avoid requiring wildcard DNS.
type s3controlPlainEndpointResolver struct {
	endpoint string
	uri      *url.URL
}

func (r s3controlPlainEndpointResolver) ResolveEndpoint(_ context.Context, _ s3control.EndpointParameters) (smithyendpoints.Endpoint, error) {
	if r.uri != nil {
		return smithyendpoints.Endpoint{URI: *r.uri}, nil
	}
	u, err := url.Parse(r.endpoint)
	if err != nil {
		return smithyendpoints.Endpoint{}, err
	}
	return smithyendpoints.Endpoint{URI: *u}, nil
}

func (p *RadosgwProvider) Metadata(ctx context.Context, req provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "radosgw"
	resp.Version = p.version
}

func (p *RadosgwProvider) Schema(ctx context.Context, req provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: `Terraform provider for managing Ceph RADOS Gateway (RadosGW) resources via Admin and S3 APIs.

## Required User Capabilities

The RadosGW user configured in this provider requires specific capabilities to manage different resources:

| Capability | Resources |
|------------|-----------|
| ` + "`accounts=*`" + ` | ` + "`radosgw_iam_account`" + ` (and the ` + "`account_id`" + `/` + "`account_root`" + ` attributes of ` + "`radosgw_iam_user`" + `) |
| ` + "`users=*`" + ` |` + "`radosgw_iam_user`" + `, ` + "`radosgw_iam_subuser`" + `, ` + "`radosgw_iam_access_key`" + `, ` + "`radosgw_iam_user_caps`" + `, ` + "`radosgw_iam_quota`" + `, ` + "`radosgw_iam_user`" + `, ` + "`radosgw_iam_users`" + ` |
| ` + "`buckets=*`" + ` | ` + "`radosgw_s3_bucket_link`" + `; ` + "`radosgw_s3_bucket`" + ` (only for the Admin-API metadata — it falls back to the S3 API without this cap) |
| ` + "`ratelimit=*`" + ` | ` + "`radosgw_s3_bucket_rate_limit`" + ` |
| ` + "`oidc-provider=*`" + ` | ` + "`radosgw_iam_openid_connect_provider`" + ` |
| ` + "`roles=*`" + ` | ` + "`radosgw_iam_role`" + `, ` + "`radosgw_iam_role_policy`" + `, ` + "`radosgw_iam_roles`" + ` |
| ` + "`metadata=*`" + ` | ` + "`radosgw_iam_users`" + ` |

To grant all capabilities to a user:

` + "```bash" + `
radosgw-admin caps add --uid=admin --caps="accounts=*;buckets=*;metadata=*;oidc-provider=*;roles=*;users=*;ratelimit=*"
` + "```" + `

~> **These capabilities authorize the Admin Ops API and are cluster-wide** (not scoped to a tenant or account). The S3 bucket sub-resources (` + "`radosgw_s3_bucket_acl`" + `, ` + "`radosgw_s3_bucket_policy`" + `, ` + "`radosgw_s3_bucket_notification`" + `, ` + "`radosgw_s3_bucket_lifecycle_configuration`" + `, ` + "`radosgw_s3_bucket_website_configuration`" + `) and the IAM/STS resources (` + "`radosgw_iam_role`" + `, ` + "`radosgw_iam_role_policy`" + `, ` + "`radosgw_iam_openid_connect_provider`" + `, ` + "`radosgw_sns_topic`" + `) use the S3/IAM APIs directly and need **no** admin capability — they work with the configured user's own S3/IAM permissions.

~> **Federated and account users.** A user authenticated via OpenStack Keystone, or an account root user, usually has no admin capabilities. Such users can still manage S3-based resources (for example ` + "`radosgw_s3_bucket`" + ` is created over the S3 API, with Admin-API-only metadata left ` + "`null`" + `). Admin capabilities **can** be granted to an account user with ` + "`radosgw-admin caps add`" + ` to enable the Admin-API-backed resources — but this grants **cluster-wide** admin-ops access and is independent of the account's IAM policies (which govern that account's own S3/IAM data-plane actions).

~> **Managing users inside an account (least privilege).** A whole family of resources manages an account's IAM entities **through the account's IAM API** — so an **account root user** (or any account member holding the matching ` + "`iam:*`" + ` permission) can use them with **no admin capabilities at all**: ` + "`radosgw_iam_account_user`" + `, ` + "`radosgw_iam_account_access_key`" + `, ` + "`radosgw_iam_account_user_policy`" + ` (inline) / ` + "`radosgw_iam_account_user_policy_attachment`" + ` (managed), ` + "`radosgw_iam_account_group`" + `, ` + "`radosgw_iam_account_group_membership`" + `, ` + "`radosgw_iam_account_group_policy`" + ` / ` + "`radosgw_iam_account_group_policy_attachment`" + `, plus the role resources ` + "`radosgw_iam_role`" + `, ` + "`radosgw_iam_role_policy`" + ` (inline) / ` + "`radosgw_iam_role_policy_attachment`" + ` (managed) and ` + "`radosgw_iam_openid_connect_provider`" + ` (which also work in the non-account/tenant context). Configure the provider (typically an aliased instance) with the account root's credentials. Use these for least-privilege, per-account management; use ` + "`radosgw_iam_user`" + ` (which needs the cluster-wide ` + "`users`" + ` cap) when you need full RGW user metadata — display name, email, quotas, ` + "`op_mask`" + `, suspension, caps, Swift subusers — or to create an account's **root** user.
`,
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				MarkdownDescription: "RadosGW endpoint URL. Can be set via the `RADOSGW_ENDPOINT` environment variable.",
				Optional:            true,
			},
			"access_key": schema.StringAttribute{
				MarkdownDescription: "RadosGW access key. Can be set via the `RADOSGW_ACCESS_KEY` environment variable. " +
					"Required for static credentials and for `assume_role`; ignored (and not required) when `assume_role_with_web_identity` is used.",
				Optional: true,
			},
			"secret_key": schema.StringAttribute{
				MarkdownDescription: "RadosGW secret key. Can be set via the `RADOSGW_SECRET_KEY` environment variable. " +
					"Required for static credentials and for `assume_role`; ignored (and not required) when `assume_role_with_web_identity` is used.",
				Optional:  true,
				Sensitive: true,
			},
			"tls_insecure_skip_verify": schema.BoolAttribute{
				MarkdownDescription: "Skip TLS certificate verification for HTTPS connections. This is useful when connecting to RadosGW with self-signed certificates or certificates signed by an untrusted CA. Has no effect on plain HTTP connections. Can be set via the `RADOSGW_TLS_INSECURE_SKIP_VERIFY` environment variable. Default is `false`.",
				Optional:            true,
			},
			"root_ca_certificate": schema.StringAttribute{
				MarkdownDescription: "PEM-encoded root CA certificate content to use for TLS verification. Can be set via the `RADOSGW_ROOT_CA_CERTIFICATE` environment variable.",
				Optional:            true,
			},
			"root_ca_certificate_file": schema.StringAttribute{
				MarkdownDescription: "Path to a PEM-encoded root CA certificate file to use for TLS verification. Can be set via the `RADOSGW_ROOT_CA_CERTIFICATE_FILE` environment variable.",
				Optional:            true,
			},
			"ceph_version": schema.StringAttribute{
				MarkdownDescription: "The Ceph release of the target cluster, used to gate version-dependent " +
					"behavior in resources that need it (for example, OpenID Connect provider in-place updates and the " +
					"S3 bucket rate-limit list/delete-ops fields — see those resources' documentation for specifics). " +
					"Accepts a codename (`squid`, `tentacle`, `umbrella`) or a version number (`19`, `20`, `21`, " +
					"`21.2.0`), or set it via the `RADOSGW_CEPH_VERSION` environment variable. When unset, the provider " +
					"assumes the newest supported release (Umbrella, 21.x); set it to your cluster's release when " +
					"running an older one so features are gated correctly.",
				Optional: true,
			},
		},
		Blocks: map[string]schema.Block{
			"assume_role": schema.SingleNestedBlock{
				MarkdownDescription: "Assume an IAM role (STS `AssumeRole`) using the configured `access_key`/`secret_key`, and use the resulting temporary credentials for all subsequent calls. " +
					"The static credentials must be allowed to assume the role, and the role's trust policy must permit them. " +
					"`role_arn` accepts both the non-account form (`arn:aws:iam:::role/<name>`) and the account-scoped form (`arn:aws:iam::<account-id>:role/<name>`).\n\n" +
					"~> **Note:** Assumed-role (temporary) credentials carry a session token, which the S3 and IAM/STS APIs honor. The Admin Ops API cannot use a session token, so Admin-API-backed data (e.g. `num_shards`, `bucket_quota`, and the `radosgw_iam_user`/account-bootstrap resources) is unavailable under an assumed role — the same behavior as a user without admin capabilities. Use assumed-role credentials for S3 and IAM role/policy/OIDC resources.\n\n" +
					"~> **Note:** RadosGW does not support an external ID — a role whose trust policy includes an `sts:ExternalId` condition cannot be assumed — so there is no `external_id` argument.",
				Attributes: map[string]schema.Attribute{
					"role_arn": schema.StringAttribute{
						MarkdownDescription: "ARN of the IAM role to assume, e.g. `arn:aws:iam:::role/my-role`.",
						Optional:            true,
					},
					"session_name": schema.StringAttribute{
						MarkdownDescription: "Session name to use when assuming the role. Defaults to `terraform`.",
						Optional:            true,
					},
					"policy": schema.StringAttribute{
						MarkdownDescription: "An IAM policy document (JSON) applied as a session policy to further restrict the assumed-role session. " +
							"**Note:** on RadosGW only explicit `Deny` statements are enforced — AWS-style scope-down via an allow-only policy (implicit deny of anything not listed) is **not** applied, so use explicit `Deny` statements to restrict a session.",
						Optional: true,
					},
					"duration": schema.StringAttribute{
						MarkdownDescription: "Lifetime of the assumed-role session, as a Go duration string (e.g. `1h`, `30m`). Defaults to `1h`. Subject to the role's maximum session duration.",
						Optional:            true,
					},
				},
			},
			"assume_role_with_web_identity": schema.SingleNestedBlock{
				MarkdownDescription: "Assume an IAM role with a web identity token (STS `AssumeRoleWithWebIdentity`), and use the resulting temporary credentials for all subsequent calls. " +
					"The token is an OIDC JWT; this call is anonymous, so `access_key`/`secret_key` are **not** required. The role's trust policy must federate the OIDC provider and permit the token's audience. " +
					"`role_arn` accepts both the non-account form (`arn:aws:iam:::role/<name>`) and the account-scoped form (`arn:aws:iam::<account-id>:role/<name>`). Mutually exclusive with `assume_role`.\n\n" +
					"This block can also be configured entirely via environment variables — `RADOSGW_ROLE_ARN` (also activates web identity on its own), `RADOSGW_ROLE_SESSION_NAME`, `RADOSGW_WEB_IDENTITY_TOKEN`, and `RADOSGW_WEB_IDENTITY_TOKEN_FILE` — with block values taking precedence over the environment.\n\n" +
					"~> **Note:** When web identity is used, static credentials (`access_key`/`secret_key` and `RADOSGW_ACCESS_KEY`/`RADOSGW_SECRET_KEY`) are ignored.\n\n" +
					"~> **Note:** As with `assume_role`, the resulting temporary credentials cannot drive the Admin Ops API (no session token support), so Admin-API-backed data is unavailable — use them for S3 and IAM role/policy/OIDC resources.",
				Attributes: map[string]schema.Attribute{
					"role_arn": schema.StringAttribute{
						MarkdownDescription: "ARN of the IAM role to assume, e.g. `arn:aws:iam:::role/my-role`. Can be set via the `RADOSGW_ROLE_ARN` environment variable.",
						Optional:            true,
					},
					"session_name": schema.StringAttribute{
						MarkdownDescription: "Session name to use when assuming the role. Can be set via the `RADOSGW_ROLE_SESSION_NAME` environment variable. Defaults to `terraform`.",
						Optional:            true,
					},
					"web_identity_token": schema.StringAttribute{
						MarkdownDescription: "The OIDC web identity token (JWT) to exchange for credentials. Can be set via the `RADOSGW_WEB_IDENTITY_TOKEN` environment variable. Exactly one web identity token source (`web_identity_token` or `web_identity_token_file`) must be set.",
						Optional:            true,
						Sensitive:           true,
					},
					"web_identity_token_file": schema.StringAttribute{
						MarkdownDescription: "Path to a file containing the OIDC web identity token (JWT). Can be set via the `RADOSGW_WEB_IDENTITY_TOKEN_FILE` environment variable. Exactly one web identity token source (`web_identity_token` or `web_identity_token_file`) must be set.",
						Optional:            true,
					},
					"policy": schema.StringAttribute{
						MarkdownDescription: "An IAM policy document (JSON) applied as a session policy to further restrict the session. " +
							"**Note:** on RadosGW only explicit `Deny` statements are enforced — allow-only scope-down is not applied.",
						Optional: true,
					},
					"duration": schema.StringAttribute{
						MarkdownDescription: "Lifetime of the assumed-role session, as a Go duration string (e.g. `1h`, `30m`). Defaults to `1h`. Subject to the role's maximum session duration.",
						Optional:            true,
					},
				},
			},
		},
	}
}

func (p *RadosgwProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config RadosgwProviderModel

	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)

	if resp.Diagnostics.HasError() {
		return
	}

	// Defer client creation when any provider configuration value is unknown at
	// plan time. This happens when a value is sourced from a resource created in
	// the same apply — e.g. an OpenStack EC2 credential or a
	// radosgw_iam_access_key feeding an aliased provider. An unknown value reads
	// back as an empty string via ValueString(), so without this guard the
	// required-field checks below would wrongly report it as "missing". Returning
	// without configuring lets the plan proceed (resources depending on this
	// provider defer to apply); Terraform re-invokes Configure at apply once the
	// values are known.
	if config.Endpoint.IsUnknown() ||
		config.AccessKey.IsUnknown() ||
		config.SecretKey.IsUnknown() ||
		config.TLSInsecureSkipVerify.IsUnknown() ||
		config.RootCACertificate.IsUnknown() ||
		config.RootCACertificateFile.IsUnknown() ||
		config.CephVersion.IsUnknown() ||
		assumeRoleHasUnknown(config.AssumeRole) ||
		assumeRoleWithWebIdentityHasUnknown(config.AssumeRoleWithWebIdentity) {
		tflog.Debug(ctx, "Deferring RadosGW client creation: provider configuration has unknown values at plan time")
		return
	}

	// Check environment variables
	endpoint := os.Getenv("RADOSGW_ENDPOINT")
	accessKey := os.Getenv("RADOSGW_ACCESS_KEY")
	secretKey := os.Getenv("RADOSGW_SECRET_KEY")
	tlsInsecureSkipVerify := false
	rootCACertificate := os.Getenv("RADOSGW_ROOT_CA_CERTIFICATE")
	rootCACertificateFile := os.Getenv("RADOSGW_ROOT_CA_CERTIFICATE_FILE")
	cephVersionStr := os.Getenv("RADOSGW_CEPH_VERSION")

	// Override with config values if provided
	if !config.Endpoint.IsNull() {
		endpoint = config.Endpoint.ValueString()
	}
	endpoint = normalizeEndpoint(endpoint)
	if !config.AccessKey.IsNull() {
		accessKey = config.AccessKey.ValueString()
	}
	if !config.SecretKey.IsNull() {
		secretKey = config.SecretKey.ValueString()
	}
	if !config.TLSInsecureSkipVerify.IsNull() {
		tlsInsecureSkipVerify = config.TLSInsecureSkipVerify.ValueBool()
	} else if envVal := strings.TrimSpace(os.Getenv("RADOSGW_TLS_INSECURE_SKIP_VERIFY")); envVal != "" {
		parsed, err := strconv.ParseBool(envVal)
		if err != nil {
			resp.Diagnostics.AddAttributeError(
				path.Root("tls_insecure_skip_verify"),
				"Invalid RADOSGW_TLS_INSECURE_SKIP_VERIFY",
				fmt.Sprintf("Could not parse RADOSGW_TLS_INSECURE_SKIP_VERIFY value %q as a boolean: %s", envVal, err.Error()),
			)
			return
		}
		tlsInsecureSkipVerify = parsed
	}
	if !config.RootCACertificate.IsNull() {
		rootCACertificate = config.RootCACertificate.ValueString()
	}
	if !config.RootCACertificateFile.IsNull() {
		rootCACertificateFile = config.RootCACertificateFile.ValueString()
	}
	if !config.CephVersion.IsNull() {
		cephVersionStr = config.CephVersion.ValueString()
	}

	// Resolve the effective Ceph version. Unset => assume the newest known release.
	// Only the supported releases (Squid 19.x and later) are accepted.
	cephVersion := cephVersionNewest
	if cephVersionStr != "" {
		cephVersion = parseCephVersion(cephVersionStr)
		if cephVersion.LessThan(CephVersion_Squid) {
			resp.Diagnostics.AddError(
				"Invalid ceph_version",
				fmt.Sprintf("Unsupported ceph_version %q. Supported releases are Squid (19.x), Tentacle (20.x), and "+
					"Umbrella (21.x); accepted values are a codename (squid/tentacle/umbrella) or a version number "+
					"(e.g. 19, 20, 21, 21.2.0).", cephVersionStr),
			)
			return
		}
	}

	// assume_role and assume_role_with_web_identity are mutually exclusive.
	if config.AssumeRole != nil && config.AssumeRoleWithWebIdentity != nil {
		resp.Diagnostics.AddError(
			"Conflicting Provider Authentication",
			"Only one of `assume_role` and `assume_role_with_web_identity` may be set.",
		)
		return
	}

	// Web identity can be configured via the assume_role_with_web_identity block or
	// purely via environment variables (RADOSGW_ROLE_ARN activates it). It is
	// anonymous — the token is the credential — so static credentials (access_key /
	// secret_key, RADOSGW_ACCESS_KEY / RADOSGW_SECRET_KEY) are not required and are
	// ignored. An explicit assume_role block takes precedence over web-identity
	// environment variables.
	webIdentity := config.AssumeRole == nil &&
		(config.AssumeRoleWithWebIdentity != nil || os.Getenv("RADOSGW_ROLE_ARN") != "")

	// Validate required fields
	var parsedEndpoint *url.URL
	if endpoint == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("endpoint"),
			"Missing RadosGW Endpoint",
			"The provider cannot create the RadosGW client as there is a missing or empty value for the RadosGW endpoint. "+
				"Set the endpoint value in the configuration or use the RADOSGW_ENDPOINT environment variable. "+
				"If either is already set, ensure the value is not empty.",
		)
	} else {
		var perr error
		parsedEndpoint, perr = validateEndpoint(endpoint)
		if perr != nil {
			resp.Diagnostics.AddAttributeError(
				path.Root("endpoint"),
				"Invalid RadosGW Endpoint",
				perr.Error(),
			)
		}
	}

	if !webIdentity && accessKey == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("access_key"),
			"Missing RadosGW Access Key",
			"The provider cannot create the RadosGW client as there is a missing or empty value for the RadosGW access key. "+
				"Set the access_key value in the configuration or use the RADOSGW_ACCESS_KEY environment variable. "+
				"If either is already set, ensure the value is not empty.",
		)
	}

	if !webIdentity && secretKey == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("secret_key"),
			"Missing RadosGW Secret Key",
			"The provider cannot create the RadosGW client as there is a missing or empty value for the RadosGW secret key. "+
				"Set the secret_key value in the configuration or use the RADOSGW_SECRET_KEY environment variable. "+
				"If either is already set, ensure the value is not empty.",
		)
	}

	if resp.Diagnostics.HasError() {
		return
	}

	ctx = tflog.SetField(ctx, "radosgw_endpoint", endpoint)
	ctx = tflog.SetField(ctx, "radosgw_access_key", accessKey)

	tflog.Debug(ctx, "Creating RadosGW clients")

	// Configure TLS
	tlsConfig := &tls.Config{
		InsecureSkipVerify: tlsInsecureSkipVerify, //nolint:gosec // User-configured option for self-signed certs
	}

	// Load CA certificate if provided
	if rootCACertificate != "" || rootCACertificateFile != "" {
		caCertPool := x509.NewCertPool()

		// Load from certificate content
		if rootCACertificate != "" {
			if !caCertPool.AppendCertsFromPEM([]byte(rootCACertificate)) {
				resp.Diagnostics.AddError(
					"Invalid Root CA Certificate",
					"The provided root_ca_certificate content could not be parsed as a valid PEM-encoded certificate.",
				)
				return
			}
			tflog.Debug(ctx, "Loaded root CA certificate from content")
		}

		// Load from certificate file
		if rootCACertificateFile != "" {
			caCert, err := os.ReadFile(rootCACertificateFile) //nolint:gosec // G304: user-configured CA certificate path
			if err != nil {
				resp.Diagnostics.AddError(
					"Unable to Read Root CA Certificate File",
					"Failed to read the root CA certificate file at "+rootCACertificateFile+".\n\n"+
						"Error: "+err.Error(),
				)
				return
			}
			if !caCertPool.AppendCertsFromPEM(caCert) {
				resp.Diagnostics.AddError(
					"Invalid Root CA Certificate File",
					"The file at "+rootCACertificateFile+" could not be parsed as a valid PEM-encoded certificate.",
				)
				return
			}
			tflog.Debug(ctx, "Loaded root CA certificate from file", map[string]any{
				"file": rootCACertificateFile,
			})
		}

		tlsConfig.RootCAs = caCertPool
	}

	// Create custom HTTP client preserving DefaultTransport proxy, timeouts, and HTTP/2.
	httpClient := newHTTPClient(tlsConfig)

	// Effective credentials: the static ones by default, or temporary
	// (assumed-role) credentials when an assume_role or
	// assume_role_with_web_identity block is configured.
	effAccessKey, effSecretKey, effSessionToken := accessKey, secretKey, ""

	if config.AssumeRole != nil {
		roleARN := config.AssumeRole.RoleARN.ValueString()
		if roleARN == "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("assume_role").AtName("role_arn"),
				"Missing Role ARN",
				"The assume_role block is set but role_arn is empty. Set role_arn to the ARN of the role to assume.",
			)
			return
		}

		durationSeconds := 3600
		if d := config.AssumeRole.Duration.ValueString(); d != "" {
			parsed, perr := time.ParseDuration(d)
			if perr != nil || parsed < time.Second {
				resp.Diagnostics.AddAttributeError(
					path.Root("assume_role").AtName("duration"),
					"Invalid Assume Role Duration",
					fmt.Sprintf("Could not use duration %q: must be a positive Go duration of at least 1s (such as \"1h\" or \"30m\").", d),
				)
				return
			}
			durationSeconds = int(parsed.Seconds())
		}

		sessionName := config.AssumeRole.SessionName.ValueString()
		if sessionName == "" {
			sessionName = "terraform"
		}

		baseIAM := NewIAMClient(endpoint, accessKey, secretKey, "", httpClient)
		creds, aerr := assumeRole(ctx, baseIAM, assumeRoleParams{
			RoleARN:         roleARN,
			RoleSessionName: sessionName,
			Policy:          config.AssumeRole.Policy.ValueString(),
			DurationSeconds: durationSeconds,
		})
		if aerr != nil {
			resp.Diagnostics.AddError(
				"Unable to Assume Role",
				fmt.Sprintf("Could not assume role %s: %s", roleARN, aerr.Error()),
			)
			return
		}
		effAccessKey, effSecretKey, effSessionToken = creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken
		tflog.Info(ctx, "Assumed role for RadosGW provider", map[string]any{"role_arn": roleARN})
	}

	if webIdentity {
		// Resolve each value from the block, falling back to the environment. Per
		// the AWS provider, environment variables are only supported for web
		// identity (not for assume_role), and block values take precedence.
		roleARN := os.Getenv("RADOSGW_ROLE_ARN")
		sessionName := os.Getenv("RADOSGW_ROLE_SESSION_NAME")
		token := os.Getenv("RADOSGW_WEB_IDENTITY_TOKEN")
		tokenFile := os.Getenv("RADOSGW_WEB_IDENTITY_TOKEN_FILE")
		policy := ""
		durationStr := ""

		if w := config.AssumeRoleWithWebIdentity; w != nil {
			if !w.RoleARN.IsNull() && w.RoleARN.ValueString() != "" {
				roleARN = w.RoleARN.ValueString()
			}
			if !w.SessionName.IsNull() && w.SessionName.ValueString() != "" {
				sessionName = w.SessionName.ValueString()
			}
			if !w.Policy.IsNull() {
				policy = w.Policy.ValueString()
			}
			if !w.Duration.IsNull() {
				durationStr = w.Duration.ValueString()
			}
			// The block takes precedence over the environment for both token
			// sources: if the block sets either one, the env token sources are
			// ignored entirely.
			if (!w.WebIdentityToken.IsNull() && w.WebIdentityToken.ValueString() != "") ||
				(!w.WebIdentityTokenFile.IsNull() && w.WebIdentityTokenFile.ValueString() != "") {
				token = w.WebIdentityToken.ValueString()
				tokenFile = w.WebIdentityTokenFile.ValueString()
			}
		}

		if roleARN == "" {
			resp.Diagnostics.AddError(
				"Missing Role ARN",
				"Web identity authentication requires a role ARN. Set `role_arn` in the assume_role_with_web_identity block or the RADOSGW_ROLE_ARN environment variable.",
			)
			return
		}
		if (token == "") == (tokenFile == "") {
			resp.Diagnostics.AddError(
				"Invalid Web Identity Token Configuration",
				"Exactly one web identity token source must be set: `web_identity_token` or `web_identity_token_file` in the block, or the RADOSGW_WEB_IDENTITY_TOKEN or RADOSGW_WEB_IDENTITY_TOKEN_FILE environment variable.",
			)
			return
		}
		if tokenFile != "" {
			b, rerr := os.ReadFile(tokenFile) //nolint:gosec // G304: user-configured web identity token file
			if rerr != nil {
				resp.Diagnostics.AddError(
					"Unable to Read Web Identity Token File",
					fmt.Sprintf("Failed to read the web identity token file at %s: %s", tokenFile, rerr.Error()),
				)
				return
			}
			token = strings.TrimSpace(string(b))
			if token == "" {
				resp.Diagnostics.AddError(
					"Empty Web Identity Token File",
					fmt.Sprintf("The web identity token file at %s is empty.", tokenFile),
				)
				return
			}
		}

		durationSeconds := 3600
		if durationStr != "" {
			parsed, perr := time.ParseDuration(durationStr)
			if perr != nil || parsed < time.Second {
				resp.Diagnostics.AddError(
					"Invalid Assume Role Duration",
					fmt.Sprintf("Could not use duration %q: must be a positive Go duration of at least 1s (such as \"1h\" or \"30m\").", durationStr),
				)
				return
			}
			durationSeconds = int(parsed.Seconds())
		}

		if sessionName == "" {
			sessionName = "terraform"
		}

		creds, aerr := assumeRoleWithWebIdentity(ctx, endpoint, httpClient, assumeRoleWithWebIdentityParams{
			RoleARN:          roleARN,
			RoleSessionName:  sessionName,
			WebIdentityToken: token,
			Policy:           policy,
			DurationSeconds:  durationSeconds,
		})
		if aerr != nil {
			resp.Diagnostics.AddError(
				"Unable to Assume Role With Web Identity",
				fmt.Sprintf("Could not assume role %s: %s", roleARN, aerr.Error()),
			)
			return
		}
		effAccessKey, effSecretKey, effSessionToken = creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken
		tflog.Info(ctx, "Assumed role with web identity for RadosGW provider", map[string]any{"role_arn": roleARN})
	}

	// Create Admin API client. Note: the Admin Ops API does not support a session
	// token, so under assumed-role credentials admin calls fail and admin-backed
	// resources fall back to their S3-only behavior (admin-only fields null).
	adminClient, err := admin.New(endpoint, effAccessKey, effSecretKey, httpClient)
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to Create RadosGW Admin API Client",
			"An unexpected error occurred when creating the RadosGW Admin API client. "+
				"If the error is not clear, please contact the provider developers.\n\n"+
				"RadosGW Client Error: "+err.Error(),
		)
		return
	}

	// Create S3 client with custom endpoint and HTTP client
	s3Client := s3.NewFromConfig(aws.Config{
		Region:      "default",
		Credentials: credentials.NewStaticCredentialsProvider(effAccessKey, effSecretKey, effSessionToken),
		HTTPClient:  httpClient,
	}, func(o *s3.Options) {
		o.BaseEndpoint = &endpoint
		o.UsePathStyle = true
	})

	// Create S3 Control client for account-level APIs (e.g. account-wide public
	// access block). The AWS SDK addresses s3control by prefixing the account id
	// to the endpoint hostname (<account-id>.host), which requires wildcard DNS
	// that RadosGW deployments generally do not have. RadosGW instead routes by
	// the x-amz-account-id header and ignores the hostname, so we disable host
	// prefixing and send every request to the plain configured endpoint. This
	// mirrors the path-style addressing used for the S3 client above.
	s3ControlClient := s3control.NewFromConfig(aws.Config{
		Region:      "default",
		Credentials: credentials.NewStaticCredentialsProvider(effAccessKey, effSecretKey, effSessionToken),
		HTTPClient:  httpClient,
	}, func(o *s3control.Options) {
		o.BaseEndpoint = &endpoint
		o.EndpointResolverV2 = s3controlPlainEndpointResolver{endpoint: endpoint, uri: parsedEndpoint}
		o.APIOptions = append(o.APIOptions, disableS3ControlHostPrefix)
	})

	iamClient := NewIAMClient(endpoint, effAccessKey, effSecretKey, effSessionToken, httpClient)

	client := &RadosgwClient{
		Admin:        adminClient,
		S3:           s3Client,
		S3Control:    s3ControlClient,
		IAM:          iamClient,
		Endpoint:     endpoint,
		AccessKey:    effAccessKey,
		SecretKey:    effSecretKey,
		SessionToken: effSessionToken,
		HTTPClient:   httpClient,
		CephVersion:  cephVersion,
	}

	resp.DataSourceData = client
	resp.ResourceData = client

	tflog.Info(ctx, "Configured RadosGW provider", map[string]any{
		"success": true,
	})
}

func (p *RadosgwProvider) Resources(ctx context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewIAMAccountResource,
		NewIAMAccountQuotaResource,
		NewIAMUserResource,
		NewIAMQuotaResource,
		NewIAMUserCapsResource,
		NewIAMSubuserResource,
		NewIAMOIDCProviderResource,
		NewIAMAcessKeyResource,
		NewIAMRoleResource,
		NewIAMRolePolicyResource,
		NewIAMAccountUserResource,
		NewIAMAccountAccessKeyResource,
		NewIAMAccountUserPolicyResource,
		NewIAMAccountUserPolicyAttachmentResource,
		NewIAMAccountGroupResource,
		NewIAMAccountGroupMembershipResource,
		NewIAMAccountGroupPolicyResource,
		NewIAMAccountGroupPolicyAttachmentResource,
		NewIAMRolePolicyAttachmentResource,
		NewS3BucketLinkResource,
		NewS3BucketResource,
		NewS3BucketAclResource,
		NewS3BucketNotificationResource,
		NewS3BucketPolicyResource,
		NewS3BucketLifecycleResource,
		NewS3BucketWebsiteConfigurationResource,
		NewS3BucketCorsConfigurationResource,
		NewS3BucketRateLimitResource,
		NewS3BucketOwnershipControlsResource,
		NewS3BucketPublicAccessBlockResource,
		NewS3AccountPublicAccessBlockResource,
		NewSNSTopicResource,
		NewSNSTopicPolicyResource,
	}
}

func (p *RadosgwProvider) DataSources(ctx context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewIAMAccountDataSource,
		NewIAMAccountQuotaDataSource,
		NewIAMPolicyDocumentDataSource,
		NewIAMOIDCProviderDataSource,
		NewIAMUserDataSource,
		NewIAMUsersDataSource,
		NewIAMAccountUserDataSource,
		NewIAMAccountUsersDataSource,
		NewIAMAccountAccessKeysDataSource,
		NewIAMAccountGroupDataSource,
		NewIAMRoleDataSource,
		NewIAMRolesDataSource,
		NewIAMAccessKeysDataSource,
		NewIAMUserCapsDataSource,
		NewIAMSubusersDataSource,
		NewIAMQuotaDataSource,
		NewS3BucketDataSource,
		NewS3BucketPolicyDataSource,
		NewS3BucketRateLimitDataSource,
		NewCallerIdentityDataSource,
		NewS3BucketPublicAccessBlockDataSource,
		NewS3AccountPublicAccessBlockDataSource,
		NewSNSTopicDataSource,
	}
}

func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &RadosgwProvider{
			version: version,
		}
	}
}
