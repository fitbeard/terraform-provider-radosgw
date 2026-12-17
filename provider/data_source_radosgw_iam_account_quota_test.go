package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func TestAccRadosgwIAMAccountQuotaDataSource_basic(t *testing.T) {
	t.Parallel()

	accountID := "RGW" + randomAccountID()
	accountName := randomName("acct-qds")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckRadosgwIAMAccountDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccRadosgwIAMAccountQuotaDataSourceConfig_basic(accountID, accountName),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "account_id", accountID),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "type", "account"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "id", accountID+":account"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "enabled", "false"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "max_size", "-1"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "max_objects", "-1"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "account_id", accountID),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "type", "bucket"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "id", accountID+":bucket"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "enabled", "false"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "max_size", "-1"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "max_objects", "-1"),
				),
			},
		},
	})
}

func TestAccRadosgwIAMAccountQuotaDataSource_withQuota(t *testing.T) {
	t.Parallel()

	accountID := "RGW" + randomAccountID()
	accountName := randomName("acct-qdsv")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheckSkipForVersion(t, CephVersion_Tentacle) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckRadosgwIAMAccountDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccRadosgwIAMAccountQuotaDataSourceConfig_withQuota(accountID, accountName),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "id", accountID+":account"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "enabled", "true"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "max_size", "10737418240"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.account", "max_objects", "10000"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "id", accountID+":bucket"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "enabled", "true"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "max_size", "1073741824"),
					resource.TestCheckResourceAttr("data.radosgw_iam_account_quota.bucket", "max_objects", "1000"),
				),
			},
		},
	})
}

func testAccRadosgwIAMAccountQuotaDataSourceConfig_basic(accountID, accountName string) string {
	return providerConfig() + fmt.Sprintf(`
resource "radosgw_iam_account" "test" {
  account_id = %[1]q
  name       = %[2]q
}

data "radosgw_iam_account_quota" "account" {
  account_id = radosgw_iam_account.test.account_id
  type       = "account"
}

data "radosgw_iam_account_quota" "bucket" {
  account_id = radosgw_iam_account.test.account_id
  type       = "bucket"
}
`, accountID, accountName)
}

func testAccRadosgwIAMAccountQuotaDataSourceConfig_withQuota(accountID, accountName string) string {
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

data "radosgw_iam_account_quota" "account" {
  account_id = radosgw_iam_account.test.account_id
  type       = "account"

  depends_on = [radosgw_iam_account_quota.account]
}

data "radosgw_iam_account_quota" "bucket" {
  account_id = radosgw_iam_account.test.account_id
  type       = "bucket"

  depends_on = [radosgw_iam_account_quota.bucket]
}
`, accountID, accountName)
}
