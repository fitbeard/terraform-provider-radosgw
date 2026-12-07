package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr/xattr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestPolicyDocumentType_ValueConversions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	typ := PolicyDocumentType{}

	if !typ.Equal(PolicyDocumentType{}) {
		t.Fatal("PolicyDocumentType should equal itself")
	}
	if typ.Equal(types.StringType) {
		t.Fatal("PolicyDocumentType must not equal plain types.StringType")
	}
	if typ.String() != "PolicyDocumentType" {
		t.Fatalf("String() = %q, want PolicyDocumentType", typ.String())
	}

	knownVal, err := typ.ValueFromTerraform(ctx, tftypes.NewValue(tftypes.String, `{"Version":"2012-10-17"}`))
	if err != nil {
		t.Fatalf("ValueFromTerraform(known) failed: %v", err)
	}
	if !knownVal.Equal(NewPolicyDocumentValue(`{"Version":"2012-10-17"}`)) {
		t.Fatalf("got %v, want known PolicyDocumentValue", knownVal)
	}

	nullVal, err := typ.ValueFromTerraform(ctx, tftypes.NewValue(tftypes.String, nil))
	if err != nil {
		t.Fatalf("ValueFromTerraform(null) failed: %v", err)
	}
	if !nullVal.Equal(NewPolicyDocumentNull()) {
		t.Fatalf("got %v, want null PolicyDocumentValue", nullVal)
	}

	unknownVal, err := typ.ValueFromTerraform(ctx, tftypes.NewValue(tftypes.String, tftypes.UnknownValue))
	if err != nil {
		t.Fatalf("ValueFromTerraform(unknown) failed: %v", err)
	}
	if !unknownVal.Equal(NewPolicyDocumentUnknown()) {
		t.Fatalf("got %v, want unknown PolicyDocumentValue", unknownVal)
	}
}

func TestPolicyDocumentValue_StringSemanticEquals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	tests := []struct {
		name      string
		current   PolicyDocumentValue
		proposed  PolicyDocumentValue
		wantEqual bool
	}{
		{
			name:      "identical compact JSON",
			current:   NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":"*"}]}`),
			proposed:  NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":"*"}]}`),
			wantEqual: true,
		},
		{
			name: "pretty-printed heredoc vs compact reordered JSON",
			current: NewPolicyDocumentValue(`{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": "*",
      "Action": "s3:GetObject",
      "Resource": "arn:aws:s3:::bucket/*"
    }
  ]
}`),
			proposed:  NewPolicyDocumentValue(`{"Statement":[{"Action":["s3:GetObject"],"Effect":"Allow","Principal":"*","Resource":["arn:aws:s3:::bucket/*"]}],"Version":"2012-10-17"}`),
			wantEqual: true,
		},
		{
			name:      "single-element Principal array vs scalar",
			current:   NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["arn:aws:iam:::user/alice"]},"Action":"sts:AssumeRole"}]}`),
			proposed:  NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam:::user/alice"},"Action":["sts:AssumeRole"]}]}`),
			wantEqual: true,
		},
		{
			name:      "single Statement object vs single-element Statement array",
			current:   NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":{"Effect":"Allow","Action":"s3:*","Resource":"*"}}`),
			proposed:  NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["*"]}]}`),
			wantEqual: true,
		},
		{
			name:      "different Effect is not equal",
			current:   NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}]}`),
			proposed:  NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Action":"s3:GetObject","Resource":"*"}]}`),
			wantEqual: false,
		},
		{
			name:      "additional Action is not equal",
			current:   NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":"*"}]}`),
			proposed:  NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject"],"Resource":"*"}]}`),
			wantEqual: false,
		},
		{
			name:      "different Resource is not equal",
			current:   NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::a/*"}]}`),
			proposed:  NewPolicyDocumentValue(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*"}]}`),
			wantEqual: false,
		},
		{
			name:      "null vs known is not semantically equal",
			current:   NewPolicyDocumentNull(),
			proposed:  NewPolicyDocumentValue(`{}`),
			wantEqual: false,
		},
		{
			name:      "unknown vs known is not semantically equal",
			current:   NewPolicyDocumentUnknown(),
			proposed:  NewPolicyDocumentValue(`{}`),
			wantEqual: false,
		},
		{
			name:      "invalid JSON falls back to false without diagnostics",
			current:   NewPolicyDocumentValue(`{not-json`),
			proposed:  NewPolicyDocumentValue(`{"Version":"2012-10-17"}`),
			wantEqual: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, diags := tc.current.StringSemanticEquals(ctx, tc.proposed)
			if diags.HasError() {
				t.Fatalf("unexpected diagnostics: %v", diags)
			}
			if got != tc.wantEqual {
				t.Fatalf("StringSemanticEquals() = %v, want %v", got, tc.wantEqual)
			}
		})
	}

	t.Run("mismatched StringValuable type returns error diagnostic", func(t *testing.T) {
		t.Parallel()
		_, diags := NewPolicyDocumentValue(`{}`).StringSemanticEquals(ctx, basetypes.NewStringValue(`{}`))
		if !diags.HasError() {
			t.Fatal("expected error diagnostic for mismatched StringValuable type")
		}
	})
}

func TestPolicyDocumentValue_ValidateAttribute(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("valid JSON passes", func(t *testing.T) {
		t.Parallel()
		var resp xattr.ValidateAttributeResponse
		NewPolicyDocumentValue("{\n  \"Version\": \"2012-10-17\"\n}").ValidateAttribute(ctx, xattr.ValidateAttributeRequest{
			Path: path.Root("policy"),
		}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("unexpected diagnostics: %v", resp.Diagnostics)
		}
	})

	t.Run("null and unknown pass", func(t *testing.T) {
		t.Parallel()
		for _, val := range []PolicyDocumentValue{NewPolicyDocumentNull(), NewPolicyDocumentUnknown()} {
			var resp xattr.ValidateAttributeResponse
			val.ValidateAttribute(ctx, xattr.ValidateAttributeRequest{
				Path: path.Root("policy"),
			}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("unexpected diagnostics for %v: %v", val, resp.Diagnostics)
			}
		}
	})

	t.Run("invalid JSON fails validation", func(t *testing.T) {
		t.Parallel()
		var resp xattr.ValidateAttributeResponse
		NewPolicyDocumentValue(`{invalid`).ValidateAttribute(ctx, xattr.ValidateAttributeRequest{
			Path: path.Root("policy"),
		}, &resp)
		if !resp.Diagnostics.HasError() {
			t.Fatal("expected error diagnostic for invalid JSON")
		}
	})
}

func TestPolicyResourcesUsePolicyDocumentType(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cases := []struct {
		name     string
		resource resource.Resource
		attr     string
	}{
		{"radosgw_s3_bucket_policy", NewS3BucketPolicyResource(), "policy"},
		{"radosgw_sns_topic_policy", NewSNSTopicPolicyResource(), "policy"},
		{"radosgw_iam_role", NewIAMRoleResource(), "assume_role_policy"},
		{"radosgw_iam_role_policy", NewIAMRolePolicyResource(), "policy"},
		{"radosgw_iam_account_user_policy", NewIAMAccountUserPolicyResource(), "policy"},
		{"radosgw_iam_account_group_policy", NewIAMAccountGroupPolicyResource(), "policy"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var resp resource.SchemaResponse
			tc.resource.Schema(ctx, resource.SchemaRequest{}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Schema() diagnostics: %v", resp.Diagnostics)
			}
			attr, ok := resp.Schema.Attributes[tc.attr]
			if !ok {
				t.Fatalf("attribute %q not found in %s schema", tc.attr, tc.name)
			}
			strAttr, ok := attr.(schema.StringAttribute)
			if !ok {
				t.Fatalf("attribute %q in %s is %T, want schema.StringAttribute", tc.attr, tc.name, attr)
			}
			if _, ok := strAttr.CustomType.(PolicyDocumentType); !ok {
				t.Fatalf("attribute %q in %s CustomType = %T, want PolicyDocumentType", tc.attr, tc.name, strAttr.CustomType)
			}
			hasModifier := false
			for _, pm := range strAttr.PlanModifiers {
				if _, ok := pm.(suppressEquivalentPolicyDiff); ok {
					hasModifier = true
					break
				}
			}
			if !hasModifier {
				t.Fatalf("attribute %q in %s missing suppressEquivalentPolicyDiff plan modifier", tc.attr, tc.name)
			}
		})
	}
}

func TestSuppressEquivalentPolicyDiffPlanModifier(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mod := suppressEquivalentPolicyDiff{}

	stateVal := types.StringValue("{\n  \"Version\": \"2012-10-17\",\n  \"Statement\": [{\"Effect\":\"Allow\",\"Action\":\"s3:GetObject\",\"Resource\":\"*\"}]\n}")
	equivPlan := types.StringValue(`{"Statement":[{"Action":["s3:GetObject"],"Effect":"Allow","Resource":"*"}],"Version":"2012-10-17"}`)
	diffPlan := types.StringValue(`{"Statement":[{"Action":["s3:GetObject","s3:ListBucket"],"Effect":"Allow","Resource":"*"}],"Version":"2012-10-17"}`)

	t.Run("suppresses semantically equivalent plan diff", func(t *testing.T) {
		t.Parallel()
		resp := &planmodifier.StringResponse{PlanValue: equivPlan}
		mod.PlanModifyString(ctx, planmodifier.StringRequest{
			StateValue: stateVal,
			PlanValue:  equivPlan,
		}, resp)
		if !resp.PlanValue.Equal(stateVal) {
			t.Fatalf("PlanValue = %q, want state value %q", resp.PlanValue.ValueString(), stateVal.ValueString())
		}
	})

	t.Run("preserves real semantic diff", func(t *testing.T) {
		t.Parallel()
		resp := &planmodifier.StringResponse{PlanValue: diffPlan}
		mod.PlanModifyString(ctx, planmodifier.StringRequest{
			StateValue: stateVal,
			PlanValue:  diffPlan,
		}, resp)
		if !resp.PlanValue.Equal(diffPlan) {
			t.Fatalf("PlanValue = %q, want plan value %q", resp.PlanValue.ValueString(), diffPlan.ValueString())
		}
	})
}
