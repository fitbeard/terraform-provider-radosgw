package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func newMockIAMServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *IAMClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	return NewIAMClient(srv.URL, "ak", "sk", "", srv.Client())
}

func TestIAMListAccessKeysPagination(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("Action") != "ListAccessKeys" || q.Get("UserName") != "alice" {
			t.Errorf("unexpected query: %v", q)
		}
		w.WriteHeader(http.StatusOK)
		switch q.Get("Marker") {
		case "":
			_, _ = w.Write([]byte(`
<ListAccessKeysResponse>
  <ListAccessKeysResult>
    <AccessKeyMetadata>
      <member>
        <UserName>alice</UserName>
        <AccessKeyId>AKIA1</AccessKeyId>
        <Status>Active</Status>
        <CreateDate>2026-01-01T00:00:00Z</CreateDate>
      </member>
    </AccessKeyMetadata>
    <IsTruncated>true</IsTruncated>
    <Marker>m1</Marker>
  </ListAccessKeysResult>
</ListAccessKeysResponse>`))
		case "m1":
			_, _ = w.Write([]byte(`
<ListAccessKeysResponse>
  <ListAccessKeysResult>
    <AccessKeyMetadata>
      <member>
        <UserName>alice</UserName>
        <AccessKeyId>AKIA2</AccessKeyId>
        <Status>Inactive</Status>
        <CreateDate>2026-01-02T00:00:00Z</CreateDate>
      </member>
    </AccessKeyMetadata>
    <IsTruncated>false</IsTruncated>
  </ListAccessKeysResult>
</ListAccessKeysResponse>`))
		default:
			t.Errorf("unexpected marker %q", q.Get("Marker"))
		}
	})

	keys, err := iamListAccessKeys(context.Background(), client, "alice")
	if err != nil {
		t.Fatalf("iamListAccessKeys failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	want := []iamAccessKeyMetadataXML{
		{UserName: "alice", AccessKeyId: "AKIA1", Status: "Active", CreateDate: "2026-01-01T00:00:00Z"},
		{UserName: "alice", AccessKeyId: "AKIA2", Status: "Inactive", CreateDate: "2026-01-02T00:00:00Z"},
	}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %+v, want %+v", keys, want)
	}

	ids, err := iamListAccessKeyIDs(context.Background(), client, "alice")
	if err != nil {
		t.Fatalf("iamListAccessKeyIDs failed: %v", err)
	}
	if !reflect.DeepEqual(ids, []string{"AKIA1", "AKIA2"}) {
		t.Fatalf("ids = %v, want [AKIA1 AKIA2]", ids)
	}
}

func TestIAMListUserInlinePoliciesPagination(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("Action") != "ListUserPolicies" || q.Get("UserName") != "alice" {
			t.Errorf("unexpected query: %v", q)
		}
		w.WriteHeader(http.StatusOK)
		if q.Get("Marker") == "" {
			_, _ = w.Write([]byte(`
<ListUserPoliciesResponse>
  <ListUserPoliciesResult>
    <PolicyNames><member>p1</member></PolicyNames>
    <IsTruncated>true</IsTruncated>
    <Marker>m1</Marker>
  </ListUserPoliciesResult>
</ListUserPoliciesResponse>`))
			return
		}
		if q.Get("Marker") != "m1" {
			t.Errorf("unexpected marker %q", q.Get("Marker"))
		}
		_, _ = w.Write([]byte(`
<ListUserPoliciesResponse>
  <ListUserPoliciesResult>
    <PolicyNames><member>p2</member></PolicyNames>
    <IsTruncated>false</IsTruncated>
  </ListUserPoliciesResult>
</ListUserPoliciesResponse>`))
	})

	got, err := iamListUserInlinePolicies(context.Background(), client, "alice")
	if err != nil {
		t.Fatalf("iamListUserInlinePolicies failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	if !reflect.DeepEqual(got, []string{"p1", "p2"}) {
		t.Fatalf("got = %v, want [p1 p2]", got)
	}
}

func TestIAMListAttachedPoliciesPagination(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		action    string
		entityKey string
		entityVal string
		respTag   string
		resultTag string
		call      func(ctx context.Context, c *IAMClient, entity string) ([]string, error)
	}{
		{
			name:      "user",
			action:    "ListAttachedUserPolicies",
			entityKey: "UserName",
			entityVal: "alice",
			respTag:   "ListAttachedUserPoliciesResponse",
			resultTag: "ListAttachedUserPoliciesResult",
			call:      iamListAttachedUserPolicyARNs,
		},
		{
			name:      "role",
			action:    "ListAttachedRolePolicies",
			entityKey: "RoleName",
			entityVal: "reader",
			respTag:   "ListAttachedRolePoliciesResponse",
			resultTag: "ListAttachedRolePoliciesResult",
			call:      iamListRoleAttachedPolicyARNs,
		},
		{
			name:      "group",
			action:    "ListAttachedGroupPolicies",
			entityKey: "GroupName",
			entityVal: "devs",
			respTag:   "ListAttachedGroupPoliciesResponse",
			resultTag: "ListAttachedGroupPoliciesResult",
			call:      iamListGroupAttachedPolicyARNs,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				q := r.URL.Query()
				if q.Get("Action") != tc.action || q.Get(tc.entityKey) != tc.entityVal {
					t.Errorf("unexpected query: %v", q)
				}
				w.WriteHeader(http.StatusOK)
				if q.Get("Marker") == "" {
					_, _ = w.Write([]byte(`<` + tc.respTag + `><` + tc.resultTag + `>` +
						`<AttachedPolicies><member><PolicyArn>arn:aws:iam::aws:policy/P1</PolicyArn></member></AttachedPolicies>` +
						`<IsTruncated>true</IsTruncated><Marker>next</Marker>` +
						`</` + tc.resultTag + `></` + tc.respTag + `>`))
					return
				}
				if q.Get("Marker") != "next" {
					t.Errorf("unexpected marker %q", q.Get("Marker"))
				}
				_, _ = w.Write([]byte(`<` + tc.respTag + `><` + tc.resultTag + `>` +
					`<AttachedPolicies><member><PolicyArn>arn:aws:iam::aws:policy/P2</PolicyArn></member></AttachedPolicies>` +
					`<IsTruncated>false</IsTruncated>` +
					`</` + tc.resultTag + `></` + tc.respTag + `>`))
			})

			got, err := tc.call(context.Background(), client, tc.entityVal)
			if err != nil {
				t.Fatalf("call failed: %v", err)
			}
			if calls.Load() != 2 {
				t.Fatalf("calls = %d, want 2", calls.Load())
			}
			want := []string{"arn:aws:iam::aws:policy/P1", "arn:aws:iam::aws:policy/P2"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
		})
	}
}

func TestIAMListUsersPagination(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("Action") != "ListUsers" || q.Get("PathPrefix") != "/eng/" {
			t.Errorf("unexpected query: %v", q)
		}
		w.WriteHeader(http.StatusOK)
		switch q.Get("Marker") {
		case "":
			_, _ = w.Write([]byte(`
<ListUsersResponse>
  <ListUsersResult>
    <Users><member><UserName>u1</UserName><Path>/eng/</Path><Arn>arn:aws:iam::1:user/eng/u1</Arn><UserId>id1</UserId></member></Users>
    <IsTruncated>true</IsTruncated>
    <Marker>m1</Marker>
  </ListUsersResult>
</ListUsersResponse>`))
		case "m1":
			_, _ = w.Write([]byte(`
<ListUsersResponse>
  <ListUsersResult>
    <Users><member><UserName>u2</UserName><Path>/eng/</Path><Arn>arn:aws:iam::1:user/eng/u2</Arn><UserId>id2</UserId></member></Users>
    <IsTruncated>true</IsTruncated>
    <Marker>m2</Marker>
  </ListUsersResult>
</ListUsersResponse>`))
		case "m2":
			_, _ = w.Write([]byte(`
<ListUsersResponse>
  <ListUsersResult>
    <Users><member><UserName>u3</UserName><Path>/eng/</Path><Arn>arn:aws:iam::1:user/eng/u3</Arn><UserId>id3</UserId></member></Users>
    <IsTruncated>false</IsTruncated>
  </ListUsersResult>
</ListUsersResponse>`))
		default:
			t.Errorf("unexpected marker %q", q.Get("Marker"))
		}
	})

	users, err := iamListUsers(context.Background(), client, "/eng/")
	if err != nil {
		t.Fatalf("iamListUsers failed: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
	if len(users) != 3 || users[0].UserName != "u1" || users[1].UserName != "u2" || users[2].UserName != "u3" {
		t.Fatalf("users = %+v, want u1, u2, u3", users)
	}
}

func TestIAMGetGroupWithMembersPagination(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("Action") != "GetGroup" || q.Get("GroupName") != "devs" {
			t.Errorf("unexpected query: %v", q)
		}
		w.WriteHeader(http.StatusOK)
		if q.Get("Marker") == "" {
			_, _ = w.Write([]byte(`
<GetGroupResponse>
  <GetGroupResult>
    <Group>
      <Path>/eng/</Path>
      <GroupName>devs</GroupName>
      <GroupId>grp-123</GroupId>
      <Arn>arn:aws:iam::1:group/eng/devs</Arn>
    </Group>
    <Users>
      <member><UserName>alice</UserName></member>
    </Users>
    <IsTruncated>true</IsTruncated>
    <Marker>p2</Marker>
  </GetGroupResult>
</GetGroupResponse>`))
			return
		}
		if q.Get("Marker") != "p2" {
			t.Errorf("unexpected marker %q", q.Get("Marker"))
		}
		_, _ = w.Write([]byte(`
<GetGroupResponse>
  <GetGroupResult>
    <Group>
      <Path>/eng/</Path>
      <GroupName>devs</GroupName>
      <GroupId>grp-123</GroupId>
      <Arn>arn:aws:iam::1:group/eng/devs</Arn>
    </Group>
    <Users>
      <member><UserName>bob</UserName></member>
    </Users>
    <IsTruncated>false</IsTruncated>
  </GetGroupResult>
</GetGroupResponse>`))
	})

	group, members, err := iamGetGroupWithMembers(context.Background(), client, "devs")
	if err != nil {
		t.Fatalf("iamGetGroupWithMembers failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	wantGroup := iamGroupXML{
		Path:      "/eng/",
		GroupName: "devs",
		GroupId:   "grp-123",
		Arn:       "arn:aws:iam::1:group/eng/devs",
	}
	if group != wantGroup {
		t.Fatalf("group = %+v, want %+v", group, wantGroup)
	}
	if !reflect.DeepEqual(members, []string{"alice", "bob"}) {
		t.Fatalf("members = %v, want [alice bob]", members)
	}

	onlyMembers, err := iamGetGroupMembers(context.Background(), client, "devs")
	if err != nil {
		t.Fatalf("iamGetGroupMembers failed: %v", err)
	}
	if !reflect.DeepEqual(onlyMembers, []string{"alice", "bob"}) {
		t.Fatalf("onlyMembers = %v, want [alice bob]", onlyMembers)
	}
}

func TestIAMGetGroupWithMembersEmptyIsNonNil(t *testing.T) {
	t.Parallel()

	client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`
<GetGroupResponse>
  <GetGroupResult>
    <Group>
      <Path>/</Path>
      <GroupName>empty</GroupName>
      <GroupId>grp-0</GroupId>
      <Arn>arn:aws:iam::1:group/empty</Arn>
    </Group>
    <Users/>
    <IsTruncated>false</IsTruncated>
  </GetGroupResult>
</GetGroupResponse>`))
	})

	group, members, err := iamGetGroupWithMembers(context.Background(), client, "empty")
	if err != nil {
		t.Fatalf("iamGetGroupWithMembers failed: %v", err)
	}
	if group.GroupName != "empty" {
		t.Fatalf("group.GroupName = %q, want empty", group.GroupName)
	}
	if members == nil || len(members) != 0 {
		t.Fatalf("members = %#v, want non-nil empty slice", members)
	}

	usersList, diags := types.ListValueFrom(context.Background(), types.StringType, members)
	if diags.HasError() {
		t.Fatalf("ListValueFrom failed: %v", diags)
	}
	if usersList.IsNull() {
		t.Fatal("expected empty list, got null")
	}
	if len(usersList.Elements()) != 0 {
		t.Fatalf("expected 0 elements, got %d", len(usersList.Elements()))
	}
}

func TestIAMPaginateInfiniteLoopGuards(t *testing.T) {
	t.Parallel()

	t.Run("truncated with empty marker stops after first page", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<ok/>`))
		})

		params := url.Values{"Action": {"TestList"}}
		err := iamPaginate(context.Background(), client, params, func([]byte) (bool, string, error) {
			return true, "", nil
		})
		if err != nil {
			t.Fatalf("iamPaginate failed: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}
	})

	t.Run("truncated with repeated marker stops instead of looping", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		client := newMockIAMServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<ok/>`))
		})

		params := url.Values{"Action": {"TestList"}}
		err := iamPaginate(context.Background(), client, params, func([]byte) (bool, string, error) {
			return true, "stuck-marker", nil
		})
		if err != nil {
			t.Fatalf("iamPaginate failed: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("calls = %d, want 2", calls.Load())
		}
	})
}
