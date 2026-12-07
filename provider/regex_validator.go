package provider

import (
	"context"
	"fmt"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

var _ validator.String = validRegexValidator{}

// validRegexValidator validates that a string attribute compiles as a Go
// regular expression (RE2) at validate/plan time.
type validRegexValidator struct{}

func (v validRegexValidator) Description(_ context.Context) string {
	return "value must be a valid regular expression"
}

func (v validRegexValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v validRegexValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	pattern := req.ConfigValue.ValueString()
	if pattern == "" {
		return
	}
	if _, err := regexp.Compile(pattern); err != nil {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Regular Expression",
			fmt.Sprintf("The value %q is not a valid regular expression: %s", pattern, err.Error()),
		)
	}
}
