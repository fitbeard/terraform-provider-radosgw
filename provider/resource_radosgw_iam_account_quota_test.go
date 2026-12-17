package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestParseAccountQuotaImportID(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		id         string
		wantAcct   string
		wantType   string
		wantErrSub string
	}{
		{
			name:     "valid_account_type",
			id:       "RGW01234567890123456:account",
			wantAcct: "RGW01234567890123456",
			wantType: "account",
		},
		{
			name:     "valid_bucket_type",
			id:       "RGW98765432109876543:bucket",
			wantAcct: "RGW98765432109876543",
			wantType: "bucket",
		},
		{
			name:       "missing_colon",
			id:         "RGW01234567890123456",
			wantErrSub: "format 'account_id:type'",
		},
		{
			name:       "empty_type",
			id:         "RGW01234567890123456:",
			wantErrSub: "format 'account_id:type'",
		},
		{
			name:       "invalid_account_id",
			id:         "not-an-account:account",
			wantErrSub: "must be \"RGW\" followed by 17 digits",
		},
		{
			name:       "invalid_type",
			id:         "RGW01234567890123456:user",
			wantErrSub: "must be 'account' or 'bucket'",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			acct, qtype, err := parseAccountQuotaImportID(tc.id)
			if tc.wantErrSub != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErrSub)
				}
				if !regexp.MustCompile(regexp.QuoteMeta(tc.wantErrSub)).MatchString(err.Error()) {
					t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErrSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if acct != tc.wantAcct || qtype != tc.wantType {
				t.Fatalf("got (%q, %q), want (%q, %q)", acct, qtype, tc.wantAcct, tc.wantType)
			}
		})
	}
}

func TestAccountQuotaValuesFromSpec(t *testing.T) {
	t.Parallel()

	t.Run("nil_pointers_default_to_disabled_unlimited", func(t *testing.T) {
		t.Parallel()
		enabled, maxSize, maxObjects := accountQuotaValuesFromSpec(admin.QuotaSpec{})
		if enabled.ValueBool() != false || maxSize.ValueInt64() != -1 || maxObjects.ValueInt64() != -1 {
			t.Fatalf("got (%v, %d, %d), want (false, -1, -1)", enabled.ValueBool(), maxSize.ValueInt64(), maxObjects.ValueInt64())
		}
	})

	t.Run("negative_sentinels_normalized_to_minus_one", func(t *testing.T) {
		t.Parallel()
		en := true
		negSize := int64(-1024)
		negObj := int64(-5)
		enabled, maxSize, maxObjects := accountQuotaValuesFromSpec(admin.QuotaSpec{
			Enabled:    &en,
			MaxSize:    &negSize,
			MaxObjects: &negObj,
		})
		if !enabled.ValueBool() || maxSize.ValueInt64() != -1 || maxObjects.ValueInt64() != -1 {
			t.Fatalf("got (%v, %d, %d), want (true, -1, -1)", enabled.ValueBool(), maxSize.ValueInt64(), maxObjects.ValueInt64())
		}
	})

	t.Run("positive_values_preserved", func(t *testing.T) {
		t.Parallel()
		en := true
		size := int64(1073741824)
		objs := int64(500)
		enabled, maxSize, maxObjects := accountQuotaValuesFromSpec(admin.QuotaSpec{
			Enabled:    &en,
			MaxSize:    &size,
			MaxObjects: &objs,
		})
		if !enabled.ValueBool() || maxSize.ValueInt64() != size || maxObjects.ValueInt64() != objs {
			t.Fatalf("got (%v, %d, %d), want (true, %d, %d)", enabled.ValueBool(), maxSize.ValueInt64(), maxObjects.ValueInt64(), size, objs)
		}
	})
}

func TestSelectAccountQuotaSpec(t *testing.T) {
	t.Parallel()

	acctSize := int64(100)
	bktSize := int64(200)
	account := admin.Account{
		Quota:       admin.QuotaSpec{MaxSize: &acctSize},
		BucketQuota: admin.QuotaSpec{MaxSize: &bktSize},
	}

	if got := selectAccountQuotaSpec(account, admin.AccountQuotaTypeAccount); got.MaxSize == nil || *got.MaxSize != acctSize {
		t.Fatalf("account quota MaxSize = %v, want %d", got.MaxSize, acctSize)
	}
	if got := selectAccountQuotaSpec(account, admin.AccountQuotaTypeBucket); got.MaxSize == nil || *got.MaxSize != bktSize {
		t.Fatalf("bucket quota MaxSize = %v, want %d", got.MaxSize, bktSize)
	}
}

func TestBuildAccountQuotaSpec(t *testing.T) {
	t.Parallel()

	model := AccountQuotaResourceModel{
		AccountID:  types.StringValue("RGW01234567890123456"),
		Type:       types.StringValue(admin.AccountQuotaTypeAccount),
		Enabled:    types.BoolValue(true),
		MaxSize:    types.Int64Null(),
		MaxObjects: types.Int64Null(),
	}

	spec := buildAccountQuotaSpec(&model)
	if spec.ID != "RGW01234567890123456" || spec.QuotaType != admin.AccountQuotaTypeAccount {
		t.Fatalf("unexpected spec identity: %+v", spec)
	}
	if spec.Enabled == nil || !*spec.Enabled {
		t.Fatalf("Enabled = %v, want true", spec.Enabled)
	}
	if spec.MaxSize == nil || *spec.MaxSize != -1 || model.MaxSize.ValueInt64() != -1 {
		t.Fatalf("MaxSize = %v (model=%v), want -1", spec.MaxSize, model.MaxSize)
	}
	if spec.MaxObjects == nil || *spec.MaxObjects != -1 || model.MaxObjects.ValueInt64() != -1 {
		t.Fatalf("MaxObjects = %v (model=%v), want -1", spec.MaxObjects, model.MaxObjects)
	}
}

func TestAccRadosgwIAMAccountQuota_basic(t *testing.T) {
	t.Parallel()

	accountID := "RGW" + randomAccountID()
	accountName := randomName("acct-quota")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheckSkipForVersion(t, CephVersion_Tentacle) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckRadosgwIAMAccountDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccRadosgwIAMAccountQuotaConfig(accountID, accountName, "account", true, 1073741824, 1000),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeAccount, true, 1073741824, 1000),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "account_id", accountID),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "type", "account"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "enabled", "true"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_size", "1073741824"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_objects", "1000"),
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
			{
				ResourceName:                         "radosgw_iam_account_quota.test",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateId:                        accountID + ":account",
				ImportStateVerifyIdentifierAttribute: "account_id",
			},
			{
				Config: testAccRadosgwIAMAccountQuotaConfig(accountID, accountName, "account", true, 2147483648, 5000),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeAccount, true, 2147483648, 5000),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_size", "2147483648"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_objects", "5000"),
				),
			},
			{
				Config: testAccRadosgwIAMAccountQuotaConfig(accountID, accountName, "account", false, 2147483648, 5000),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeAccount, false, 2147483648, 5000),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "enabled", "false"),
				),
			},
			{
				// Removing the quota resource while keeping the account disables and resets it.
				Config: testAccRadosgwIAMAccountConfig_basic(accountID, accountName),
				Check:  testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeAccount, false, -1, -1),
			},
		},
	})
}

func TestAccRadosgwIAMAccountQuota_bucketType(t *testing.T) {
	t.Parallel()

	accountID := "RGW" + randomAccountID()
	accountName := randomName("acct-bquota")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheckSkipForVersion(t, CephVersion_Tentacle) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckRadosgwIAMAccountDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccRadosgwIAMAccountQuotaConfig(accountID, accountName, "bucket", true, 536870912, 500),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeBucket, true, 536870912, 500),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "account_id", accountID),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "type", "bucket"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "enabled", "true"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_size", "536870912"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_objects", "500"),
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
			{
				ResourceName:                         "radosgw_iam_account_quota.test",
				ImportState:                          true,
				ImportStateVerify:                    true,
				ImportStateId:                        accountID + ":bucket",
				ImportStateVerifyIdentifierAttribute: "account_id",
			},
			{
				Config: testAccRadosgwIAMAccountQuotaConfig(accountID, accountName, "bucket", true, -1, 2000),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeBucket, true, -1, 2000),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_size", "-1"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.test", "max_objects", "2000"),
				),
			},
		},
	})
}

func TestAccRadosgwIAMAccountQuota_bothTypes(t *testing.T) {
	t.Parallel()

	accountID := "RGW" + randomAccountID()
	accountName := randomName("acct-bothq")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheckSkipForVersion(t, CephVersion_Tentacle) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckRadosgwIAMAccountDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccRadosgwIAMAccountQuotaConfig_bothTypes(accountID, accountName),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeAccount, true, 10737418240, 10000),
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeBucket, true, 1073741824, 1000),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.account", "type", "account"),
					resource.TestCheckResourceAttr("radosgw_iam_account_quota.bucket", "type", "bucket"),
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
		},
	})
}

func TestAccRadosgwIAMAccountQuota_disappears(t *testing.T) {
	t.Parallel()

	accountID := "RGW" + randomAccountID()
	accountName := randomName("acct-qdis")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheckSkipForVersion(t, CephVersion_Tentacle) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckRadosgwIAMAccountDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccRadosgwIAMAccountQuotaConfig(accountID, accountName, "account", true, 1073741824, 1000),
				Check: resource.ComposeTestCheckFunc(
					testAccCheckRadosgwIAMAccountQuota(accountID, admin.AccountQuotaTypeAccount, true, 1073741824, 1000),
					func(_ *terraform.State) error {
						return testAccAdminClient.DeleteAccount(testCtx, accountID)
					},
				),
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestAccRadosgwIAMAccountQuota_unsupportedVersion(t *testing.T) {
	t.Parallel()

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `
provider "radosgw" {
  ceph_version = "squid"
}

resource "radosgw_iam_account_quota" "test" {
  account_id  = "RGW00000000000000000"
  type        = "account"
  enabled     = true
  max_size    = 1073741824
  max_objects = 1000
}
`,
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`requires Ceph 20 \(Tentacle 20\.2\.2\+\)`),
			},
		},
	})
}

// Helpers

func testAccCheckRadosgwIAMAccountQuota(accountID, quotaType string, wantEnabled bool, wantMaxSize, wantMaxObjects int64) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		account, err := testAccAdminClient.GetAccount(testCtx, accountID)
		if err != nil {
			return fmt.Errorf("error fetching account %s: %w", accountID, err)
		}

		spec := selectAccountQuotaSpec(account, quotaType)
		enabled, maxSize, maxObjects := accountQuotaValuesFromSpec(spec)
		if enabled.ValueBool() != wantEnabled {
			return fmt.Errorf("account %s %s quota enabled = %v, want %v", accountID, quotaType, enabled.ValueBool(), wantEnabled)
		}
		if maxSize.ValueInt64() != wantMaxSize {
			return fmt.Errorf("account %s %s quota max_size = %d, want %d", accountID, quotaType, maxSize.ValueInt64(), wantMaxSize)
		}
		if maxObjects.ValueInt64() != wantMaxObjects {
			return fmt.Errorf("account %s %s quota max_objects = %d, want %d", accountID, quotaType, maxObjects.ValueInt64(), wantMaxObjects)
		}

		return nil
	}
}

// Test configurations

func testAccRadosgwIAMAccountQuotaConfig(accountID, accountName, quotaType string, enabled bool, maxSize, maxObjects int64) string {
	return providerConfig() + fmt.Sprintf(`
resource "radosgw_iam_account" "test" {
  account_id = %[1]q
  name       = %[2]q
}

resource "radosgw_iam_account_quota" "test" {
  account_id  = radosgw_iam_account.test.account_id
  type        = %[3]q
  enabled     = %[4]t
  max_size    = %[5]d
  max_objects = %[6]d
}
`, accountID, accountName, quotaType, enabled, maxSize, maxObjects)
}

func testAccRadosgwIAMAccountQuotaConfig_bothTypes(accountID, accountName string) string {
	return providerConfig() + fmt.Sprintf(`
resource "radosgw_iam_account" "test" {
  account_id = %[1]q
  name       = %[2]q
}

resource "radosgw_iam_account_quota" "account" {
  account_id  = radosgw_iam_account.test.account_id
  type        = "account"
  enabled     = true
  max_size    = 10737418240
  max_objects = 10000
}

resource "radosgw_iam_account_quota" "bucket" {
  account_id  = radosgw_iam_account.test.account_id
  type        = "bucket"
  enabled     = true
  max_size    = 1073741824
  max_objects = 1000
}
`, accountID, accountName)
}
