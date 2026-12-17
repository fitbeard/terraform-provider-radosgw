# Import an account quota (total quota across all buckets owned by the account)
# Format: account_id:type (type is "account" or "bucket")
terraform import radosgw_iam_account_quota.account_quota RGW01234567890123456:account

# Import an account default bucket quota (per-bucket quota for all account buckets)
terraform import radosgw_iam_account_quota.bucket_quota RGW01234567890123456:bucket
