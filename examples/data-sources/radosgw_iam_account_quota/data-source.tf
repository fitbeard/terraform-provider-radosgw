# Reference account resource
resource "radosgw_iam_account" "example" {
  name = "quota-example-account"
}

# Get account quota (total limit across all buckets owned by the account)
data "radosgw_iam_account_quota" "account_quota" {
  account_id = radosgw_iam_account.example.account_id
  type       = "account"
}

# Get default bucket quota (per-bucket limit for all buckets owned by the account)
data "radosgw_iam_account_quota" "bucket_quota" {
  account_id = radosgw_iam_account.example.account_id
  type       = "bucket"
}

output "account_quota" {
  description = "Account's total quota across all buckets"
  value = {
    enabled     = data.radosgw_iam_account_quota.account_quota.enabled
    max_size    = data.radosgw_iam_account_quota.account_quota.max_size
    max_objects = data.radosgw_iam_account_quota.account_quota.max_objects
  }
}

output "bucket_quota" {
  description = "Default per-bucket quota for account's buckets"
  value = {
    enabled     = data.radosgw_iam_account_quota.bucket_quota.enabled
    max_size    = data.radosgw_iam_account_quota.bucket_quota.max_size
    max_objects = data.radosgw_iam_account_quota.bucket_quota.max_objects
  }
}
