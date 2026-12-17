# Reference account resource
resource "radosgw_iam_account" "example" {
  name  = "quota-example-account"
  email = "quota-example@example.com"
}

# Account quota - limits total storage across ALL buckets owned by the account
resource "radosgw_iam_account_quota" "account_quota" {
  account_id  = radosgw_iam_account.example.account_id
  type        = "account"
  enabled     = true
  max_size    = 10737418240 # 10 GiB in bytes
  max_objects = 10000
}

# Bucket quota - default per-bucket limit applied to EACH bucket owned by the account
resource "radosgw_iam_account_quota" "bucket_quota" {
  account_id  = radosgw_iam_account.example.account_id
  type        = "bucket"
  enabled     = true
  max_size    = 5368709120 # 5 GiB in bytes
  max_objects = 5000
}
