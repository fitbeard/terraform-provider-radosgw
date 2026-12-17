package provider

import (
	"testing"

	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestBuildIndividualBucketQuotaSpec(t *testing.T) {
	t.Parallel()

	quota := BucketQuotaModel{
		Enabled:    types.BoolValue(true),
		MaxSize:    types.Int64Value(1048576),
		MaxObjects: types.Int64Value(42),
	}

	cases := []struct {
		name        string
		adminBucket string
		info        admin.Bucket
		wantUID     string
		wantBucket  string
	}{
		{
			name:        "untenanted_standalone_user",
			adminBucket: "mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Owner: "alice"},
			wantUID:     "alice",
			wantBucket:  "mybucket",
		},
		{
			name:        "tenanted_standalone_user_qualified_owner",
			adminBucket: "tenant1/mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Tenant: "tenant1", Owner: "tenant1$alice"},
			wantUID:     "tenant1$alice",
			wantBucket:  "mybucket",
		},
		{
			name:        "tenanted_standalone_user_unqualified_owner",
			adminBucket: "tenant1/mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Tenant: "tenant1", Owner: "alice"},
			wantUID:     "tenant1$alice",
			wantBucket:  "mybucket",
		},
		{
			name:        "untenanted_account_owner",
			adminBucket: "mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Owner: "RGW01407388181727410"},
			wantUID:     "",
			wantBucket:  "mybucket",
		},
		{
			name:        "tenanted_account_owner",
			adminBucket: "testacct0/testbucket0",
			info:        admin.Bucket{Bucket: "testbucket0", Tenant: "testacct0", Owner: "RGW01407388181727410"},
			wantUID:     "",
			wantBucket:  "testacct0/testbucket0",
		},
		{
			name:        "tenanted_account_owner_tenant_from_bucket_info",
			adminBucket: "testbucket0",
			info:        admin.Bucket{Bucket: "testbucket0", Tenant: "testacct0", Owner: "RGW01407388181727410"},
			wantUID:     "",
			wantBucket:  "testacct0/testbucket0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := buildIndividualBucketQuotaSpec(tc.adminBucket, tc.info, quota)
			if spec.UID != tc.wantUID {
				t.Fatalf("UID = %q, want %q", spec.UID, tc.wantUID)
			}
			if spec.Bucket != tc.wantBucket {
				t.Fatalf("Bucket = %q, want %q", spec.Bucket, tc.wantBucket)
			}
			if spec.Enabled == nil || !*spec.Enabled {
				t.Fatalf("Enabled = %v, want true", spec.Enabled)
			}
			if spec.MaxSize == nil || *spec.MaxSize != 1048576 {
				t.Fatalf("MaxSize = %v, want 1048576", spec.MaxSize)
			}
			if spec.MaxObjects == nil || *spec.MaxObjects != 42 {
				t.Fatalf("MaxObjects = %v, want 42", spec.MaxObjects)
			}
		})
	}
}
