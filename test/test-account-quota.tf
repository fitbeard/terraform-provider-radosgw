# =============================================================================
# Account Quota Resource and Data Source Tests
# =============================================================================
# Purpose: Test radosgw_iam_account_quota resource and data source
# Resources: 1 account, 2 account quotas (account + bucket), 2 data sources
# Dependencies: main.tf (provider configuration)
# Requires: Ceph Tentacle (20.2.2+) or later and the `accounts=*` capability.
# =============================================================================

resource "radosgw_iam_account" "quota_test" {
  name  = "terraform-quota-account"
  email = "quota-account@example.com"
}

resource "radosgw_iam_account_quota" "account_total" {
  account_id  = radosgw_iam_account.quota_test.account_id
  type        = "account"
  enabled     = true
  max_size    = 10737418240 # 10 GiB
  max_objects = 10000
}

resource "radosgw_iam_account_quota" "account_bucket_default" {
  account_id  = radosgw_iam_account.quota_test.account_id
  type        = "bucket"
  enabled     = true
  max_size    = 1073741824 # 1 GiB
  max_objects = 1000
}

data "radosgw_iam_account_quota" "account_total" {
  account_id = radosgw_iam_account.quota_test.account_id
  type       = "account"

  depends_on = [radosgw_iam_account_quota.account_total]
}

data "radosgw_iam_account_quota" "account_bucket_default" {
  account_id = radosgw_iam_account.quota_test.account_id
  type       = "bucket"

  depends_on = [radosgw_iam_account_quota.account_bucket_default]
}

# =============================================================================
# Outputs
# =============================================================================

output "account_quota_total" {
  value = {
    id          = data.radosgw_iam_account_quota.account_total.id
    enabled     = data.radosgw_iam_account_quota.account_total.enabled
    max_size    = data.radosgw_iam_account_quota.account_total.max_size
    max_objects = data.radosgw_iam_account_quota.account_total.max_objects
  }
}

output "account_quota_bucket_default" {
  value = {
    id          = data.radosgw_iam_account_quota.account_bucket_default.id
    enabled     = data.radosgw_iam_account_quota.account_bucket_default.enabled
    max_size    = data.radosgw_iam_account_quota.account_bucket_default.max_size
    max_objects = data.radosgw_iam_account_quota.account_bucket_default.max_objects
  }
}
