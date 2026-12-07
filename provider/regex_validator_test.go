package provider

import (
	"context"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestValidRegexValidator(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	v := validRegexValidator{}

	if v.Description(ctx) == "" {
		t.Fatal("Description must be non-empty")
	}
	if v.MarkdownDescription(ctx) == "" {
		t.Fatal("MarkdownDescription must be non-empty")
	}

	cases := []struct {
		name      string
		val       types.String
		wantError bool
	}{
		{name: "null", val: types.StringNull(), wantError: false},
		{name: "unknown", val: types.StringUnknown(), wantError: false},
		{name: "empty", val: types.StringValue(""), wantError: false},
		{name: "match_all", val: types.StringValue(".*"), wantError: false},
		{name: "anchored_prefix", val: types.StringValue("^app-[a-z0-9]+$"), wantError: false},
		{name: "unclosed_bracket", val: types.StringValue("[unclosed"), wantError: true},
		{name: "unclosed_group", val: types.StringValue("(abc"), wantError: true},
		{name: "dangling_quantifier", val: types.StringValue("*invalid"), wantError: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := validator.StringRequest{
				Path:        path.Root("name_regex"),
				ConfigValue: tc.val,
			}
			var resp validator.StringResponse
			v.ValidateString(ctx, req, &resp)

			if tc.wantError && !resp.Diagnostics.HasError() {
				t.Fatalf("expected error for %q, got none", tc.val.ValueString())
			}
			if !tc.wantError && resp.Diagnostics.HasError() {
				t.Fatalf("expected no error for %v, got %v", tc.val, resp.Diagnostics)
			}
		})
	}
}

func TestNameRegexDataSourceSchemasUseValidRegexValidator(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sources := []struct {
		name string
		ds   datasource.DataSource
	}{
		{name: "radosgw_iam_roles", ds: NewIAMRolesDataSource()},
		{name: "radosgw_iam_users", ds: NewIAMUsersDataSource()},
		{name: "radosgw_iam_account_users", ds: NewIAMAccountUsersDataSource()},
	}

	for _, tc := range sources {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var resp datasource.SchemaResponse
			tc.ds.Schema(ctx, datasource.SchemaRequest{}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Schema returned error diagnostics: %v", resp.Diagnostics)
			}

			attr, ok := resp.Schema.Attributes["name_regex"].(schema.StringAttribute)
			if !ok {
				t.Fatalf("%s schema missing StringAttribute name_regex", tc.name)
			}

			found := false
			for _, v := range attr.Validators {
				if _, ok := v.(validRegexValidator); ok {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s name_regex attribute does not attach validRegexValidator", tc.name)
			}
		})
	}
}

func TestNewAccountIAMClientReusesSharedIAMClient(t *testing.T) {
	t.Parallel()

	shared := NewIAMClient("http://rgw.example", "ak", "sk", "tok", http.DefaultClient)
	client := &RadosgwClient{
		Endpoint:     "http://rgw.example",
		AccessKey:    "ak",
		SecretKey:    "sk",
		SessionToken: "tok",
		HTTPClient:   http.DefaultClient,
		IAM:          shared,
	}

	if got := newAccountIAMClient(client); got != shared {
		t.Fatalf("expected newAccountIAMClient to return shared IAMClient pointer %p, got %p", shared, got)
	}

	// Fallback when IAM is nil (e.g. unit test constructing RadosgwClient directly).
	clientWithoutIAM := &RadosgwClient{
		Endpoint:     "http://rgw.example",
		AccessKey:    "ak",
		SecretKey:    "sk",
		SessionToken: "tok",
		HTTPClient:   http.DefaultClient,
	}
	fallback := newAccountIAMClient(clientWithoutIAM)
	if fallback == nil {
		t.Fatal("expected non-nil fallback IAMClient when client.IAM is nil")
	}
	if fallback.Endpoint != "http://rgw.example" || fallback.AccessKey != "ak" || fallback.SecretKey != "sk" || fallback.SessionToken != "tok" {
		t.Fatalf("unexpected fallback IAMClient fields: %+v", fallback)
	}
}
