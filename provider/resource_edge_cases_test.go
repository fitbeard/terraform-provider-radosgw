package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestS3BucketRateLimitModifyPlan_NilClientAndVersionGating(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := &S3BucketRateLimitResource{}
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("Schema failed: %v", schemaResp.Diagnostics)
	}

	planObjType := schemaResp.Schema.Type().TerraformType(ctx)
	planVal := tftypes.NewValue(planObjType, map[string]tftypes.Value{
		"bucket":          tftypes.NewValue(tftypes.String, "mybucket"),
		"tenant":          tftypes.NewValue(tftypes.String, ""),
		"enabled":         tftypes.NewValue(tftypes.Bool, true),
		"max_read_ops":    tftypes.NewValue(tftypes.Number, 0),
		"max_read_bytes":  tftypes.NewValue(tftypes.Number, 0),
		"max_write_ops":   tftypes.NewValue(tftypes.Number, 0),
		"max_write_bytes": tftypes.NewValue(tftypes.Number, 0),
		"max_list_ops":    tftypes.NewValue(tftypes.Number, 100),
		"max_delete_ops":  tftypes.NewValue(tftypes.Number, 50),
	})

	t.Run("nil client skips version gating", func(t *testing.T) {
		t.Parallel()
		res := &S3BucketRateLimitResource{client: nil}
		var resp resource.ModifyPlanResponse
		res.ModifyPlan(ctx, resource.ModifyPlanRequest{
			Plan: tfsdk.Plan{Schema: schemaResp.Schema, Raw: planVal},
		}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("expected no diagnostics with nil client, got: %v", resp.Diagnostics)
		}
	})

	t.Run("squid client rejects max_list_ops and max_delete_ops", func(t *testing.T) {
		t.Parallel()
		res := &S3BucketRateLimitResource{client: &RadosgwClient{CephVersion: CephVersion_Squid}}
		var resp resource.ModifyPlanResponse
		res.ModifyPlan(ctx, resource.ModifyPlanRequest{
			Plan: tfsdk.Plan{Schema: schemaResp.Schema, Raw: planVal},
		}, &resp)
		if resp.Diagnostics.ErrorsCount() != 2 {
			t.Fatalf("expected 2 errors on Squid, got %d: %v", resp.Diagnostics.ErrorsCount(), resp.Diagnostics)
		}
	})

	t.Run("umbrella client allows max_list_ops and max_delete_ops", func(t *testing.T) {
		t.Parallel()
		res := &S3BucketRateLimitResource{client: &RadosgwClient{CephVersion: CephVersion_Umbrella}}
		var resp resource.ModifyPlanResponse
		res.ModifyPlan(ctx, resource.ModifyPlanRequest{
			Plan: tfsdk.Plan{Schema: schemaResp.Schema, Raw: planVal},
		}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("expected no diagnostics on Umbrella, got: %v", resp.Diagnostics)
		}
	})
}

func TestFlattenLifecycleFilter_EmptyFilterReturnsNull(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := &BucketLifecycleResource{}

	for _, tc := range []struct {
		name   string
		filter *s3types.LifecycleRuleFilter
		isNull bool
	}{
		{"nil filter", nil, true},
		{"empty filter struct", &s3types.LifecycleRuleFilter{}, true},
		{"empty string prefix", &s3types.LifecycleRuleFilter{Prefix: aws.String("")}, true},
		{"non-empty prefix", &s3types.LifecycleRuleFilter{Prefix: aws.String("logs/")}, false},
		{"tag filter", &s3types.LifecycleRuleFilter{Tag: &s3types.Tag{Key: aws.String("env"), Value: aws.String("dev")}}, false},
		{"and filter", &s3types.LifecycleRuleFilter{And: &s3types.LifecycleRuleAndOperator{Prefix: aws.String("data/")}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := r.flattenLifecycleFilter(ctx, tc.filter)
			if got.IsNull() != tc.isNull {
				t.Fatalf("IsNull() = %v, want %v (value: %v)", got.IsNull(), tc.isNull, got)
			}
		})
	}
}

func TestNormalizeQuotaLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   int64
		want int64
	}{
		{-1024, -1},
		{-1, -1},
		{-999999, -1},
		{0, 0},
		{1048576, 1048576},
	}

	for _, tc := range tests {
		if got := normalizeQuotaLimit(tc.in); got != tc.want {
			t.Errorf("normalizeQuotaLimit(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestIAMUserValidateConfig_EmptyAccountID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := &UserResource{}
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("Schema failed: %v", schemaResp.Diagnostics)
	}

	objType := schemaResp.Schema.Type().TerraformType(ctx)
	makeConfig := func(accountID, displayName, accountRoot tftypes.Value) tfsdk.Config {
		return tfsdk.Config{
			Schema: schemaResp.Schema,
			Raw: tftypes.NewValue(objType, map[string]tftypes.Value{
				"id":                    tftypes.NewValue(tftypes.String, nil),
				"user_id":               tftypes.NewValue(tftypes.String, "alice"),
				"display_name":          displayName,
				"email":                 tftypes.NewValue(tftypes.String, nil),
				"tenant":                tftypes.NewValue(tftypes.String, nil),
				"max_buckets":           tftypes.NewValue(tftypes.Number, nil),
				"suspended":             tftypes.NewValue(tftypes.Bool, nil),
				"op_mask":               tftypes.NewValue(tftypes.String, nil),
				"default_placement":     tftypes.NewValue(tftypes.String, nil),
				"default_storage_class": tftypes.NewValue(tftypes.String, nil),
				"type":                  tftypes.NewValue(tftypes.String, nil),
				"account_id":            accountID,
				"account_root":          accountRoot,
			}),
		}
	}

	tests := []struct {
		name        string
		accountID   tftypes.Value
		displayName tftypes.Value
		accountRoot tftypes.Value
		wantErr     bool
	}{
		{
			name:        "empty account_id allows display_name with spaces",
			accountID:   tftypes.NewValue(tftypes.String, ""),
			displayName: tftypes.NewValue(tftypes.String, "Alice Smith"),
			accountRoot: tftypes.NewValue(tftypes.Bool, false),
			wantErr:     false,
		},
		{
			name:        "empty account_id rejects account_root=true",
			accountID:   tftypes.NewValue(tftypes.String, ""),
			displayName: tftypes.NewValue(tftypes.String, "alice"),
			accountRoot: tftypes.NewValue(tftypes.Bool, true),
			wantErr:     true,
		},
		{
			name:        "non-empty account_id rejects display_name with spaces",
			accountID:   tftypes.NewValue(tftypes.String, "RGW00000000000000001"),
			displayName: tftypes.NewValue(tftypes.String, "Alice Smith"),
			accountRoot: tftypes.NewValue(tftypes.Bool, false),
			wantErr:     true,
		},
		{
			name:        "unknown account_id allows account_root=true with valid display_name",
			accountID:   tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			displayName: tftypes.NewValue(tftypes.String, "alice-root"),
			accountRoot: tftypes.NewValue(tftypes.Bool, true),
			wantErr:     false,
		},
		{
			name:        "unknown account_id still rejects display_name with spaces",
			accountID:   tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			displayName: tftypes.NewValue(tftypes.String, "Alice Root"),
			accountRoot: tftypes.NewValue(tftypes.Bool, true),
			wantErr:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var resp resource.ValidateConfigResponse
			r.ValidateConfig(ctx, resource.ValidateConfigRequest{
				Config: makeConfig(tc.accountID, tc.displayName, tc.accountRoot),
			}, &resp)
			if resp.Diagnostics.HasError() != tc.wantErr {
				t.Fatalf("HasError() = %v, want %v (diagnostics: %v)", resp.Diagnostics.HasError(), tc.wantErr, resp.Diagnostics)
			}
		})
	}
}

func TestFindSNSTopicARNByName(t *testing.T) {
	t.Parallel()

	t.Run("paginates ListTopics and matches non-default zonegroup and tenant ARNs", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if err := r.ParseForm(); err != nil {
				t.Errorf("ParseForm failed: %v", err)
			}
			if r.PostForm.Get("Action") != "ListTopics" {
				t.Errorf("unexpected action %q", r.PostForm.Get("Action"))
			}
			w.WriteHeader(http.StatusOK)
			if r.PostForm.Get("NextToken") == "" {
				_, _ = w.Write([]byte(`
<ListTopicsResponse>
  <ListTopicsResult>
    <Topics>
      <member><TopicArn>arn:aws:sns:us-east-1::other</TopicArn></member>
    </Topics>
    <NextToken>tok2</NextToken>
  </ListTopicsResult>
</ListTopicsResponse>`))
				return
			}
			_, _ = w.Write([]byte(`
<ListTopicsResponse>
  <ListTopicsResult>
    <Topics>
      <member><TopicArn>arn:aws:sns:us-east-1:mytenant:alerts</TopicArn></member>
    </Topics>
  </ListTopicsResult>
</ListTopicsResponse>`))
		}))
		defer srv.Close()

		client := NewIAMClient(srv.URL, "ak", "sk", "", srv.Client())
		arn, found, err := findSNSTopicARNByName(context.Background(), client, "alerts")
		if err != nil {
			t.Fatalf("findSNSTopicARNByName failed: %v", err)
		}
		if !found || arn != "arn:aws:sns:us-east-1:mytenant:alerts" {
			t.Fatalf("got (%q, %v), want (arn:aws:sns:us-east-1:mytenant:alerts, true)", arn, found)
		}
		if calls.Load() != 2 {
			t.Fatalf("calls = %d, want 2", calls.Load())
		}
	})

	t.Run("guards against non-advancing NextToken", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`
<ListTopicsResponse>
  <ListTopicsResult>
    <Topics/>
    <NextToken>stuck</NextToken>
  </ListTopicsResult>
</ListTopicsResponse>`))
		}))
		defer srv.Close()

		client := NewIAMClient(srv.URL, "ak", "sk", "", srv.Client())
		_, found, err := findSNSTopicARNByName(context.Background(), client, "missing")
		if err != nil {
			t.Fatalf("findSNSTopicARNByName failed: %v", err)
		}
		if found {
			t.Fatal("expected found=false")
		}
		if calls.Load() != 2 {
			t.Fatalf("calls = %d, want 2", calls.Load())
		}
	})
}

func TestResolveUserID_PreservesErrNoSuchUserWithoutMetadataCap(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/admin/user":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"Code":"NoSuchUser","RequestId":"tx1","HostId":"h1"}`))
		case "/admin/metadata/user":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"Code":"AccessDenied","RequestId":"tx2","HostId":"h1"}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adminClient, err := admin.New(srv.URL, "ak", "sk", srv.Client())
	if err != nil {
		t.Fatalf("admin.New failed: %v", err)
	}

	_, err = resolveUserID(context.Background(), &RadosgwClient{Admin: adminClient}, "ghost")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, admin.ErrNoSuchUser) {
		t.Fatalf("expected errors.Is(err, admin.ErrNoSuchUser) to be true, got: %v", err)
	}
	if !errors.Is(err, admin.ErrAccessDenied) {
		t.Fatalf("expected errors.Is(err, admin.ErrAccessDenied) to be true, got: %v", err)
	}
}
