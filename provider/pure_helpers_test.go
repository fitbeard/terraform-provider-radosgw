package provider

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestPolicyDocumentBuildPrincipals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ds := &PolicyDocumentDataSource{}

	mustSet := func(vals ...string) types.Set {
		elems := make([]attr.Value, len(vals))
		for i, v := range vals {
			elems[i] = types.StringValue(v)
		}
		s, diags := types.SetValue(types.StringType, elems)
		if diags.HasError() {
			t.Fatalf("types.SetValue failed: %v", diags)
		}
		return s
	}

	t.Run("wildcard", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		got := ds.buildPrincipals(ctx, []PolicyPrincipalModel{
			{Type: types.StringValue("*"), Identifiers: mustSet("*")},
		}, &diags)
		if diags.HasError() {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		if got != "*" {
			t.Fatalf("got %#v, want \"*\"", got)
		}
	})

	t.Run("single_and_multi_identifiers", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		got := ds.buildPrincipals(ctx, []PolicyPrincipalModel{
			{Type: types.StringValue("AWS"), Identifiers: mustSet("arn:aws:iam:::user/alice")},
			{Type: types.StringValue("Service"), Identifiers: mustSet("s3.amazonaws.com", "sts.amazonaws.com")},
		}, &diags)
		if diags.HasError() {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		m, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("expected map[string]any, got %T", got)
		}
		if m["AWS"] != "arn:aws:iam:::user/alice" {
			t.Fatalf("AWS principal = %#v, want single string", m["AWS"])
		}
		svc, ok := m["Service"].([]string)
		if !ok || len(svc) != 2 {
			t.Fatalf("Service principal = %#v, want 2-element []string", m["Service"])
		}
	})

	t.Run("empty_identifiers_returns_nil", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		got := ds.buildPrincipals(ctx, []PolicyPrincipalModel{
			{Type: types.StringValue("AWS"), Identifiers: mustSet()},
		}, &diags)
		if diags.HasError() {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		if got != nil {
			t.Fatalf("got %#v, want nil", got)
		}
	})
}

func TestPolicyDocumentBuildConditions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ds := &PolicyDocumentDataSource{}

	mustList := func(vals ...string) types.List {
		elems := make([]attr.Value, len(vals))
		for i, v := range vals {
			elems[i] = types.StringValue(v)
		}
		l, diags := types.ListValue(types.StringType, elems)
		if diags.HasError() {
			t.Fatalf("types.ListValue failed: %v", diags)
		}
		return l
	}

	var emptyDiags diag.Diagnostics
	if got := ds.buildConditions(ctx, nil, &emptyDiags); got != nil {
		t.Fatalf("empty conditions = %#v, want nil", got)
	}

	var diags diag.Diagnostics
	got := ds.buildConditions(ctx, []PolicyConditionModel{
		{
			Test:     types.StringValue("StringEquals"),
			Variable: types.StringValue("s3:prefix"),
			Values:   mustList("logs/"),
		},
		{
			Test:     types.StringValue("StringEquals"),
			Variable: types.StringValue("aws:PrincipalTag/env"),
			Values:   mustList("prod", "staging"),
		},
		{
			Test:     types.StringValue("IpAddress"),
			Variable: types.StringValue("aws:SourceIp"),
			Values:   mustList("10.0.0.0/8"),
		},
	}, &diags)
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}

	want := map[string]any{
		"IpAddress": map[string]any{
			"aws:SourceIp": "10.0.0.0/8",
		},
		"StringEquals": map[string]any{
			"s3:prefix":            "logs/",
			"aws:PrincipalTag/env": []string{"prod", "staging"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildConditions =\n%#v\nwant\n%#v", got, want)
	}
}

func TestMapGrantsToCannedAcl(t *testing.T) {
	t.Parallel()

	owner := &s3types.Owner{ID: aws.String("owner-1")}
	ownerGrant := s3types.Grant{
		Grantee:    &s3types.Grantee{Type: s3types.TypeCanonicalUser, ID: aws.String("owner-1")},
		Permission: s3types.PermissionFullControl,
	}
	allUsersRead := s3types.Grant{
		Grantee:    &s3types.Grantee{Type: s3types.TypeGroup, URI: aws.String("http://acs.amazonaws.com/groups/global/AllUsers")},
		Permission: s3types.PermissionRead,
	}
	allUsersWrite := s3types.Grant{
		Grantee:    &s3types.Grantee{Type: s3types.TypeGroup, URI: aws.String("http://acs.amazonaws.com/groups/global/AllUsers")},
		Permission: s3types.PermissionWrite,
	}
	authUsersRead := s3types.Grant{
		Grantee:    &s3types.Grantee{Type: s3types.TypeGroup, URI: aws.String("http://acs.amazonaws.com/groups/global/AuthenticatedUsers")},
		Permission: s3types.PermissionRead,
	}

	cases := []struct {
		name   string
		owner  *s3types.Owner
		grants []s3types.Grant
		want   string
	}{
		{name: "nil_owner", owner: nil, grants: []s3types.Grant{ownerGrant}, want: "private"},
		{name: "no_owner_full_control", owner: owner, grants: []s3types.Grant{allUsersRead}, want: "private"},
		{name: "private", owner: owner, grants: []s3types.Grant{ownerGrant}, want: "private"},
		{name: "public_read", owner: owner, grants: []s3types.Grant{ownerGrant, allUsersRead}, want: "public-read"},
		{name: "public_read_write", owner: owner, grants: []s3types.Grant{ownerGrant, allUsersRead, allUsersWrite}, want: "public-read-write"},
		{name: "authenticated_read", owner: owner, grants: []s3types.Grant{ownerGrant, authUsersRead}, want: "authenticated-read"},
		{name: "mixed_groups_defaults_private", owner: owner, grants: []s3types.Grant{ownerGrant, allUsersRead, authUsersRead}, want: "private"},
		{name: "ignores_nil_grantee_and_uri", owner: owner, grants: []s3types.Grant{
			{Grantee: nil, Permission: s3types.PermissionRead},
			{Grantee: &s3types.Grantee{Type: s3types.TypeGroup, URI: nil}, Permission: s3types.PermissionRead},
			ownerGrant,
			allUsersRead,
		}, want: "public-read"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mapGrantsToCannedAcl(tc.owner, tc.grants); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	if isBucketNotFoundS3Error(nil) {
		t.Fatal("nil error should not match bucket not found")
	}
	if !isBucketNotFoundS3Error(errors.New("NoSuchBucket: missing")) {
		t.Fatal("NoSuchBucket should match")
	}
	if !isBucketNotFoundS3Error(errors.New("status code 404")) {
		t.Fatal("404 should match")
	}
	if isBucketNotFoundS3Error(errors.New("AccessDenied")) {
		t.Fatal("AccessDenied should not match bucket not found")
	}
}

func TestS3BucketNotificationBuildAndFlattenRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	res := &S3BucketNotificationResource{}

	// Null topic list -> empty configuration.
	emptyCfg, diags := res.buildNotificationConfiguration(ctx, S3BucketNotificationResourceModel{
		Topic: types.ListNull(topicConfigurationObjectType()),
	})
	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if len(emptyCfg.TopicConfigurations) != 0 {
		t.Fatalf("expected 0 topic configs, got %d", len(emptyCfg.TopicConfigurations))
	}

	// Empty flatten -> null list.
	nullList, diags := flattenTopicConfigurations(ctx, nil)
	if diags.HasError() || !nullList.IsNull() {
		t.Fatalf("expected null list for empty slice, got %v (diags=%v)", nullList, diags)
	}

	events1, _ := types.SetValue(types.StringType, []attr.Value{types.StringValue("s3:ObjectCreated:*")})
	events2, _ := types.SetValue(types.StringType, []attr.Value{types.StringValue("s3:ObjectRemoved:Delete")})

	obj1, _ := types.ObjectValue(topicConfigurationAttrTypes(), map[string]attr.Value{
		"id":            types.StringValue("custom-id"),
		"topic_arn":     types.StringValue("arn:aws:sns:default::topic1"),
		"events":        events1,
		"filter_prefix": types.StringValue("uploads/"),
		"filter_suffix": types.StringValue(".jpg"),
	})
	obj2, _ := types.ObjectValue(topicConfigurationAttrTypes(), map[string]attr.Value{
		"id":            types.StringNull(),
		"topic_arn":     types.StringValue("arn:aws:sns:default::topic2"),
		"events":        events2,
		"filter_prefix": types.StringNull(),
		"filter_suffix": types.StringNull(),
	})
	topicList, _ := types.ListValue(topicConfigurationObjectType(), []attr.Value{obj1, obj2})

	cfg, diags := res.buildNotificationConfiguration(ctx, S3BucketNotificationResourceModel{Topic: topicList})
	if diags.HasError() {
		t.Fatalf("buildNotificationConfiguration diagnostics: %v", diags)
	}
	if len(cfg.TopicConfigurations) != 2 {
		t.Fatalf("got %d topic configs, want 2", len(cfg.TopicConfigurations))
	}
	if aws.ToString(cfg.TopicConfigurations[0].Id) != "custom-id" {
		t.Fatalf("first ID = %q, want custom-id", aws.ToString(cfg.TopicConfigurations[0].Id))
	}
	if aws.ToString(cfg.TopicConfigurations[1].Id) != "tf-s3-topic-1" {
		t.Fatalf("second auto ID = %q, want tf-s3-topic-1", aws.ToString(cfg.TopicConfigurations[1].Id))
	}
	if cfg.TopicConfigurations[0].Filter == nil || len(cfg.TopicConfigurations[0].Filter.Key.FilterRules) != 2 {
		t.Fatalf("expected 2 filter rules on first topic config, got %+v", cfg.TopicConfigurations[0].Filter)
	}
	if cfg.TopicConfigurations[1].Filter != nil {
		t.Fatalf("expected nil filter on second topic config, got %+v", cfg.TopicConfigurations[1].Filter)
	}

	flattened, diags := flattenTopicConfigurations(ctx, cfg.TopicConfigurations)
	if diags.HasError() {
		t.Fatalf("flattenTopicConfigurations diagnostics: %v", diags)
	}
	var models []TopicConfigurationModel
	if d := flattened.ElementsAs(ctx, &models, false); d.HasError() {
		t.Fatalf("ElementsAs failed: %v", d)
	}
	if len(models) != 2 {
		t.Fatalf("flattened len = %d, want 2", len(models))
	}
	if models[0].FilterPrefix.ValueString() != "uploads/" || models[0].FilterSuffix.ValueString() != ".jpg" {
		t.Fatalf("unexpected filters after round-trip: prefix=%v suffix=%v", models[0].FilterPrefix, models[0].FilterSuffix)
	}
	if !models[1].FilterPrefix.IsNull() || !models[1].FilterSuffix.IsNull() {
		t.Fatalf("expected null filters on second item, got prefix=%v suffix=%v", models[1].FilterPrefix, models[1].FilterSuffix)
	}
}

func TestRateLimitHelpers(t *testing.T) {
	t.Parallel()

	if got := rateLimitBucketID("", "b"); got != "b" {
		t.Fatalf("got %q, want b", got)
	}
	if got := rateLimitBucketID("tenant1", "b"); got != "tenant1/b" {
		t.Fatalf("got %q, want tenant1/b", got)
	}
	if got := rateLimitBucketID("tenant1", "other/b"); got != "other/b" {
		t.Fatalf("got %q, want other/b", got)
	}

	model := S3BucketRateLimitResourceModel{
		Enabled:       types.BoolValue(true),
		MaxReadOps:    types.Int64Value(10),
		MaxWriteOps:   types.Int64Value(20),
		MaxReadBytes:  types.Int64Value(1024),
		MaxWriteBytes: types.Int64Null(),
		MaxListOps:    types.Int64Value(5),
		MaxDeleteOps:  types.Int64Value(3),
	}

	oldSpec := buildRateLimitSpec("b", model, false)
	if oldSpec.MaxListOps != nil || oldSpec.MaxDeleteOps != nil {
		t.Fatalf("expected nil list/delete ops when unsupported, got %+v", oldSpec)
	}
	if oldSpec.MaxWriteBytes != nil || *oldSpec.MaxReadOps != 10 || !*oldSpec.Enabled {
		t.Fatalf("unexpected spec fields: %+v", oldSpec)
	}

	newSpec := buildRateLimitSpec("b", model, true)
	if newSpec.MaxListOps == nil || *newSpec.MaxListOps != 5 || newSpec.MaxDeleteOps == nil || *newSpec.MaxDeleteOps != 3 {
		t.Fatalf("expected list/delete ops when supported, got %+v", newSpec)
	}

	var out S3BucketRateLimitResourceModel
	flattenRateLimit(admin.RateLimitSpec{}, &out)
	if out.Enabled.ValueBool() || out.MaxReadOps.ValueInt64() != 0 || out.MaxListOps.ValueInt64() != 0 {
		t.Fatalf("nil pointers should flatten to false/0, got %+v", out)
	}
	flattenRateLimit(newSpec, &out)
	if !out.Enabled.ValueBool() || out.MaxReadOps.ValueInt64() != 10 || out.MaxListOps.ValueInt64() != 5 || out.MaxDeleteOps.ValueInt64() != 3 {
		t.Fatalf("unexpected flattened rate limit: %+v", out)
	}

	deniedMsg := rateLimitErrorDetail("read rate limit for", "b", admin.ErrAccessDenied)
	if !strings.Contains(deniedMsg, "ratelimit=*") {
		t.Fatalf("expected ratelimit cap hint in AccessDenied error, got %q", deniedMsg)
	}
	otherMsg := rateLimitErrorDetail("read rate limit for", "b", errors.New("boom"))
	if strings.Contains(otherMsg, "ratelimit=*") || !strings.Contains(otherMsg, "boom") {
		t.Fatalf("unexpected generic error message: %q", otherMsg)
	}
}

func TestPublicAccessBlockHelpers(t *testing.T) {
	t.Parallel()

	var state S3BucketPublicAccessBlockModel
	flattenPublicAccessBlock(nil, &state)
	if state.BlockPublicAcls.ValueBool() || state.BlockPublicPolicy.ValueBool() || state.IgnorePublicAcls.ValueBool() || state.RestrictPublicBuckets.ValueBool() {
		t.Fatalf("nil config should map to all false, got %+v", state)
	}

	flattenPublicAccessBlock(&s3types.PublicAccessBlockConfiguration{
		BlockPublicAcls:       aws.Bool(true),
		BlockPublicPolicy:     aws.Bool(false),
		IgnorePublicAcls:      nil,
		RestrictPublicBuckets: aws.Bool(true),
	}, &state)
	if !state.BlockPublicAcls.ValueBool() || state.BlockPublicPolicy.ValueBool() || state.IgnorePublicAcls.ValueBool() || !state.RestrictPublicBuckets.ValueBool() {
		t.Fatalf("unexpected flattened public access block: %+v", state)
	}

	if !isS3NoSuchPublicAccessBlock(&smithy.GenericAPIError{Code: "NoSuchPublicAccessBlockConfiguration"}) {
		t.Fatal("expected NoSuchPublicAccessBlockConfiguration to match")
	}
	if isS3NoSuchPublicAccessBlock(&smithy.GenericAPIError{Code: "AccessDenied"}) {
		t.Fatal("AccessDenied should not match")
	}
}

func TestSafeIntConversionsAndErrorHelpers(t *testing.T) {
	t.Parallel()

	if got := safeUint64ToInt64(42); got != 42 {
		t.Fatalf("got %d, want 42", got)
	}
	if got := safeUint64ToInt64(math.MaxUint64); got != math.MaxInt64 {
		t.Fatalf("got %d, want MaxInt64", got)
	}

	if got := safeInt64ToInt32(123); got != 123 {
		t.Fatalf("got %d, want 123", got)
	}
	if got := safeInt64ToInt32(math.MaxInt64); got != math.MaxInt32 {
		t.Fatalf("got %d, want MaxInt32", got)
	}
	if got := safeInt64ToInt32(math.MinInt64); got != math.MinInt32 {
		t.Fatalf("got %d, want MinInt32", got)
	}

	if isAccountNotFoundError(nil) {
		t.Fatal("nil should not match account not found")
	}
	if !isAccountNotFoundError(admin.ErrNoSuchKey) {
		t.Fatal("admin.ErrNoSuchKey should match")
	}
	if !isAccountNotFoundError(errors.New("NoSuchAccount: gone")) {
		t.Fatal("NoSuchAccount should match")
	}
	if isAccountNotFoundError(errors.New("AccessDenied")) {
		t.Fatal("AccessDenied should not match")
	}
}

func TestRetryWrappers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// retryOnDeleteConflict retries DeleteConflict and succeeds.
	dcAttempts := 0
	if err := retryOnDeleteConflict(ctx, "DeleteGroup test", func() error {
		dcAttempts++
		if dcAttempts == 1 {
			return &IAMError{StatusCode: 409, Code: "DeleteConflict"}
		}
		return nil
	}); err != nil {
		t.Fatalf("retryOnDeleteConflict failed: %v", err)
	}
	if dcAttempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", dcAttempts)
	}

	// Non-retryable error stops immediately.
	nonRetryAttempts := 0
	if err := retryOnDeleteConflict(ctx, "DeleteGroup denied", func() error {
		nonRetryAttempts++
		return &IAMError{StatusCode: 403, Code: "AccessDenied"}
	}); err == nil {
		t.Fatal("expected error")
	}
	if nonRetryAttempts != 1 {
		t.Fatalf("expected 1 attempt for AccessDenied, got %d", nonRetryAttempts)
	}

	// retryOnTransientSNSError retries smithy NoSuchKey and succeeds.
	snsAttempts := 0
	if err := retryOnTransientSNSError(ctx, "PutBucketNotification test", func() error {
		snsAttempts++
		if snsAttempts == 1 {
			return &smithy.GenericAPIError{Code: "NoSuchKey"}
		}
		return nil
	}); err != nil {
		t.Fatalf("retryOnTransientSNSError failed: %v", err)
	}
	if snsAttempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", snsAttempts)
	}
}
