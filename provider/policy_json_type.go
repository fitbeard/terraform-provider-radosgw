package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/attr/xattr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

var (
	_ basetypes.StringTypable                    = PolicyDocumentType{}
	_ basetypes.StringValuableWithSemanticEquals = PolicyDocumentValue{}
	_ xattr.ValidateableAttribute                = PolicyDocumentValue{}
	_ planmodifier.String                        = suppressEquivalentPolicyDiff{}
)

// PolicyDocumentType is a custom Terraform string type for JSON policy
// documents (IAM trust/inline policies, S3 bucket policies, SNS topic
// policies). It provides JSON syntax validation at plan/validate time and
// semantic equality so whitespace, key ordering, or single-element array vs.
// scalar differences never cause "inconsistent result after apply" or
// perpetual plan diffs.
type PolicyDocumentType struct {
	basetypes.StringType
}

// Equal returns true if the given type is also a PolicyDocumentType.
func (t PolicyDocumentType) Equal(o attr.Type) bool {
	other, ok := o.(PolicyDocumentType)
	if !ok {
		return false
	}
	return t.StringType.Equal(other.StringType)
}

// String returns a human-readable name for the type.
func (t PolicyDocumentType) String() string {
	return "PolicyDocumentType"
}

// ValueFromString converts a basetypes.StringValue to a PolicyDocumentValue.
func (t PolicyDocumentType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return PolicyDocumentValue{StringValue: in}, nil
}

// ValueFromTerraform converts a tftypes.Value to a PolicyDocumentValue.
func (t PolicyDocumentType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	attrValue, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	stringValue, ok := attrValue.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type of %T", attrValue)
	}
	stringValuable, diags := t.ValueFromString(ctx, stringValue)
	if diags.HasError() {
		return nil, fmt.Errorf("unexpected error converting StringValue to PolicyDocumentValue: %v", diags)
	}
	return stringValuable, nil
}

// ValueType returns the Go value type associated with PolicyDocumentType.
func (t PolicyDocumentType) ValueType(_ context.Context) attr.Value {
	return PolicyDocumentValue{}
}

// PolicyDocumentValue represents a JSON policy document string with semantic
// equality and plan-time JSON validation.
type PolicyDocumentValue struct {
	basetypes.StringValue
}

// NewPolicyDocumentValue creates a known PolicyDocumentValue.
func NewPolicyDocumentValue(value string) PolicyDocumentValue {
	return PolicyDocumentValue{StringValue: basetypes.NewStringValue(value)}
}

// NewPolicyDocumentNull creates a null PolicyDocumentValue.
func NewPolicyDocumentNull() PolicyDocumentValue {
	return PolicyDocumentValue{StringValue: basetypes.NewStringNull()}
}

// NewPolicyDocumentUnknown creates an unknown PolicyDocumentValue.
func NewPolicyDocumentUnknown() PolicyDocumentValue {
	return PolicyDocumentValue{StringValue: basetypes.NewStringUnknown()}
}

// Type returns PolicyDocumentType.
func (v PolicyDocumentValue) Type(_ context.Context) attr.Type {
	return PolicyDocumentType{}
}

// Equal returns true if the given value is a PolicyDocumentValue with the exact
// same string value.
func (v PolicyDocumentValue) Equal(o attr.Value) bool {
	other, ok := o.(PolicyDocumentValue)
	if !ok {
		return false
	}
	return v.StringValue.Equal(other.StringValue)
}

// StringSemanticEquals returns true if two known policy JSON strings are
// semantically equivalent (ignoring whitespace, JSON key ordering, single-object
// vs array Statement, and single-element array vs scalar Action/Resource/Principal).
func (v PolicyDocumentValue) StringSemanticEquals(_ context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics

	newValue, ok := newValuable.(PolicyDocumentValue)
	if !ok {
		diags.AddError(
			"Semantic Equality Check Error",
			"An unexpected value type was received while performing semantic equality checks. "+
				"Please report this to the provider developers.\n\n"+
				"Expected Value Type: "+fmt.Sprintf("%T", v)+"\n"+
				"Got Value Type: "+fmt.Sprintf("%T", newValuable),
		)
		return false, diags
	}

	if v.IsNull() || v.IsUnknown() || newValue.IsNull() || newValue.IsUnknown() {
		return false, diags
	}

	if v.ValueString() == newValue.ValueString() {
		return true, diags
	}

	equivalent, err := arePoliciesEquivalent(v.ValueString(), newValue.ValueString())
	if err != nil {
		// Invalid JSON is surfaced by ValidateAttribute / Create / Update.
		return false, diags
	}
	return equivalent, diags
}

// ValidateAttribute validates that a known policy value is valid JSON.
func (v PolicyDocumentValue) ValidateAttribute(_ context.Context, req xattr.ValidateAttributeRequest, resp *xattr.ValidateAttributeResponse) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	if _, err := normalizeJSONPolicy(v.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Policy JSON",
			fmt.Sprintf("The policy document is not valid JSON: %s", err.Error()),
		)
	}
}

// suppressEquivalentPolicyDiff preserves the prior state value during planning
// when the configured policy JSON is semantically equivalent to the prior state.
// Terraform Plugin Framework runs StringValuableWithSemanticEquals on Create,
// Read, and Update, but not on PlanResourceChange, so this plan modifier closes
// the gap when a user reformats their HCL policy without changing its meaning.
type suppressEquivalentPolicyDiff struct{}

func (m suppressEquivalentPolicyDiff) Description(_ context.Context) string {
	return "Suppresses diffs when the policy JSON is semantically equivalent to the prior state."
}

func (m suppressEquivalentPolicyDiff) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m suppressEquivalentPolicyDiff) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() || req.PlanValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}
	if req.StateValue.ValueString() == req.PlanValue.ValueString() {
		return
	}
	equivalent, err := arePoliciesEquivalent(req.StateValue.ValueString(), req.PlanValue.ValueString())
	if err == nil && equivalent {
		resp.PlanValue = req.StateValue
	}
}

// normalizeJSONPolicy parses and re-encodes JSON to normalize whitespace and
// key ordering without altering IAM field shapes (scalar vs single-element
// array).
func normalizeJSONPolicy(policy string) (string, error) {
	var parsed any
	if err := json.Unmarshal([]byte(policy), &parsed); err != nil {
		return "", err
	}

	normalized, err := json.Marshal(parsed)
	if err != nil {
		return "", err
	}

	return string(normalized), nil
}

// normalizeIAMPolicyJSON parses an IAM-style policy JSON document and
// re-encodes it in a canonical form so that semantically equivalent policies
// produce identical strings.
//
// RadosGW may collapse single-element arrays in Principal, Action, and Resource
// to scalar strings when storing a policy, whereas radosgw_iam_policy_document
// keeps Action and Resource as arrays (collapsing single-element Principal
// identifiers). Canonicalizing both sides handles both directions consistently:
//   - Statement: always an array
//   - Action, NotAction, Resource, NotResource: always arrays
//   - Principal/NotPrincipal identifiers: scalar for single value, array for multiple
func normalizeIAMPolicyJSON(policyJSON string) (string, error) {
	var parsed any
	if err := json.Unmarshal([]byte(policyJSON), &parsed); err != nil {
		return "", err
	}

	if doc, ok := parsed.(map[string]any); ok {
		if stmts, ok := doc["Statement"]; ok {
			switch v := stmts.(type) {
			case []any:
				for _, s := range v {
					if stmt, ok := s.(map[string]any); ok {
						normalizePolicyStatement(stmt)
					}
				}
			case map[string]any:
				normalizePolicyStatement(v)
				doc["Statement"] = []any{v}
			}
		}
	}

	normalized, err := json.Marshal(parsed)
	if err != nil {
		return "", err
	}
	return string(normalized), nil
}

// normalizePolicyStatement normalizes a single IAM policy statement.
func normalizePolicyStatement(stmt map[string]any) {
	for _, key := range []string{"Action", "NotAction", "Resource", "NotResource"} {
		if v, ok := stmt[key]; ok {
			stmt[key] = ensureSlice(v)
		}
	}

	for _, key := range []string{"Principal", "NotPrincipal"} {
		if v, ok := stmt[key]; ok {
			if p, ok := v.(map[string]any); ok {
				for pk, pv := range p {
					p[pk] = collapseSingleElementSlice(pv)
				}
			}
		}
	}
}

// ensureSlice converts a scalar value to a single-element []any slice.
// If the value is already a slice, it is returned as-is.
func ensureSlice(v any) any {
	if _, ok := v.([]any); ok {
		return v
	}
	return []any{v}
}

// collapseSingleElementSlice converts a single-element []any slice to
// its contained value. Multi-element slices and non-slices are returned as-is.
func collapseSingleElementSlice(v any) any {
	if arr, ok := v.([]any); ok && len(arr) == 1 {
		return arr[0]
	}
	return v
}

// arePoliciesEquivalent compares two IAM policy JSON strings for semantic
// equivalence.
func arePoliciesEquivalent(policy1, policy2 string) (bool, error) {
	normalized1, err := normalizeIAMPolicyJSON(policy1)
	if err != nil {
		return false, err
	}
	normalized2, err := normalizeIAMPolicyJSON(policy2)
	if err != nil {
		return false, err
	}
	return normalized1 == normalized2, nil
}
