package provider

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/url"
)

// Shared IAM (account data-plane) helpers used by the radosgw_iam_account_*
// resources and data sources. All operate through the hand-rolled IAMClient.

// iamPaginate executes a paginated IAM Query API call (IsTruncated / Marker),
// invoking parsePage for each page's response body. It stops when IsTruncated
// is false, Marker is empty, or Marker fails to advance.
func iamPaginate(
	ctx context.Context,
	c *IAMClient,
	baseParams url.Values,
	parsePage func(body []byte) (isTruncated bool, nextMarker string, err error),
) error {
	marker := ""
	for {
		params := make(url.Values, len(baseParams)+1)
		for k, v := range baseParams {
			params[k] = v
		}
		if marker != "" {
			params.Set("Marker", marker)
		}

		body, err := c.DoRequest(ctx, params, "iam")
		if err != nil {
			return err
		}

		isTruncated, nextMarker, err := parsePage(body)
		if err != nil {
			return err
		}

		if !isTruncated || nextMarker == "" || nextMarker == marker {
			break
		}
		marker = nextMarker
	}
	return nil
}

// iamAccessKeyMetadataXML is one entry of a ListAccessKeys response.
type iamAccessKeyMetadataXML struct {
	UserName    string `xml:"UserName"`
	AccessKeyId string `xml:"AccessKeyId"`
	Status      string `xml:"Status"`
	CreateDate  string `xml:"CreateDate"`
}

type listAccessKeysResponseXML struct {
	XMLName xml.Name `xml:"ListAccessKeysResponse"`
	Result  struct {
		Members     []iamAccessKeyMetadataXML `xml:"AccessKeyMetadata>member"`
		IsTruncated bool                      `xml:"IsTruncated"`
		Marker      string                    `xml:"Marker"`
	} `xml:"ListAccessKeysResult"`
}

// iamListAccessKeys returns all access key metadata for a user via ListAccessKeys,
// paginating through IsTruncated/Marker.
func iamListAccessKeys(ctx context.Context, c *IAMClient, userName string) ([]iamAccessKeyMetadataXML, error) {
	params := url.Values{}
	params.Set("Action", "ListAccessKeys")
	params.Set("UserName", userName)

	keys := make([]iamAccessKeyMetadataXML, 0)
	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response listAccessKeysResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse ListAccessKeys response: %w", err)
		}
		keys = append(keys, response.Result.Members...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// iamListAccessKeyIDs returns just the access key IDs for a user.
func iamListAccessKeyIDs(ctx context.Context, c *IAMClient, userName string) ([]string, error) {
	keys, err := iamListAccessKeys(ctx, c, userName)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, k.AccessKeyId)
	}
	return ids, nil
}

type listUserPoliciesResponseXML struct {
	XMLName xml.Name `xml:"ListUserPoliciesResponse"`
	Result  struct {
		PolicyNames []string `xml:"PolicyNames>member"`
		IsTruncated bool     `xml:"IsTruncated"`
		Marker      string   `xml:"Marker"`
	} `xml:"ListUserPoliciesResult"`
}

// iamListUserInlinePolicies returns all inline policy names for a user,
// paginating through IsTruncated/Marker.
func iamListUserInlinePolicies(ctx context.Context, c *IAMClient, userName string) ([]string, error) {
	params := url.Values{}
	params.Set("Action", "ListUserPolicies")
	params.Set("UserName", userName)

	policies := make([]string, 0)
	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response listUserPoliciesResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse ListUserPolicies response: %w", err)
		}
		policies = append(policies, response.Result.PolicyNames...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	return policies, nil
}

type listAttachedUserPoliciesResponseXML struct {
	XMLName xml.Name `xml:"ListAttachedUserPoliciesResponse"`
	Result  struct {
		PolicyARNs  []string `xml:"AttachedPolicies>member>PolicyArn"`
		IsTruncated bool     `xml:"IsTruncated"`
		Marker      string   `xml:"Marker"`
	} `xml:"ListAttachedUserPoliciesResult"`
}

// iamListAttachedUserPolicyARNs returns all attached (managed) policy ARNs for
// a user, paginating through IsTruncated/Marker.
func iamListAttachedUserPolicyARNs(ctx context.Context, c *IAMClient, userName string) ([]string, error) {
	params := url.Values{}
	params.Set("Action", "ListAttachedUserPolicies")
	params.Set("UserName", userName)

	arns := make([]string, 0)
	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response listAttachedUserPoliciesResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse ListAttachedUserPolicies response: %w", err)
		}
		arns = append(arns, response.Result.PolicyARNs...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	return arns, nil
}

type listGroupsForUserResponseXML struct {
	XMLName xml.Name `xml:"ListGroupsForUserResponse"`
	Result  struct {
		GroupNames  []string `xml:"Groups>member>GroupName"`
		IsTruncated bool     `xml:"IsTruncated"`
		Marker      string   `xml:"Marker"`
	} `xml:"ListGroupsForUserResult"`
}

// iamListGroupsForUser returns all IAM group names a user belongs to,
// paginating through IsTruncated/Marker.
func iamListGroupsForUser(ctx context.Context, c *IAMClient, userName string) ([]string, error) {
	params := url.Values{}
	params.Set("Action", "ListGroupsForUser")
	params.Set("UserName", userName)

	groups := make([]string, 0)
	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response listGroupsForUserResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse ListGroupsForUser response: %w", err)
		}
		groups = append(groups, response.Result.GroupNames...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	return groups, nil
}

// iamGetUser fetches a single IAM user via GetUser.
func iamGetUser(ctx context.Context, c *IAMClient, userName string) (iamUserXML, error) {
	params := url.Values{}
	params.Set("Action", "GetUser")
	params.Set("UserName", userName)

	body, err := c.DoRequest(ctx, params, "iam")
	if err != nil {
		return iamUserXML{}, err
	}
	var response getUserResponseXML
	if err := xml.Unmarshal(body, &response); err != nil {
		return iamUserXML{}, fmt.Errorf("could not parse GetUser response: %w", err)
	}
	return response.Result.User, nil
}

type getGroupResponseXML struct {
	XMLName xml.Name `xml:"GetGroupResponse"`
	Result  struct {
		Group       iamGroupXML `xml:"Group"`
		Users       []string    `xml:"Users>member>UserName"`
		IsTruncated bool        `xml:"IsTruncated"`
		Marker      string      `xml:"Marker"`
	} `xml:"GetGroupResult"`
}

// iamGetGroup fetches a single IAM group's metadata via GetGroup without
// paginating through its member list.
func iamGetGroup(ctx context.Context, c *IAMClient, name string) (iamGroupXML, error) {
	params := url.Values{}
	params.Set("Action", "GetGroup")
	params.Set("GroupName", name)

	body, err := c.DoRequest(ctx, params, "iam")
	if err != nil {
		return iamGroupXML{}, err
	}
	var response getGroupResponseXML
	if err := xml.Unmarshal(body, &response); err != nil {
		return iamGroupXML{}, fmt.Errorf("could not parse GetGroup response: %w", err)
	}
	return response.Result.Group, nil
}

// iamGetGroupWithMembers fetches an IAM group's metadata and all member user
// names via GetGroup, paginating through IsTruncated/Marker.
func iamGetGroupWithMembers(ctx context.Context, c *IAMClient, groupName string) (iamGroupXML, []string, error) {
	params := url.Values{}
	params.Set("Action", "GetGroup")
	params.Set("GroupName", groupName)

	var group iamGroupXML
	hasGroup := false
	members := make([]string, 0)

	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response getGroupResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse GetGroup response: %w", err)
		}
		if !hasGroup {
			group = response.Result.Group
			hasGroup = true
		}
		members = append(members, response.Result.Users...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return iamGroupXML{}, nil, err
	}
	return group, members, nil
}

// listUsersResponseXML is used by the account users data source.
type listUsersResponseXML struct {
	XMLName xml.Name `xml:"ListUsersResponse"`
	Result  struct {
		Users       []iamUserXML `xml:"Users>member"`
		IsTruncated bool         `xml:"IsTruncated"`
		Marker      string       `xml:"Marker"`
	} `xml:"ListUsersResult"`
}

// iamListUsers returns all IAM users in the account, optionally filtered by path
// prefix (RGW's ListUsers honors PathPrefix), paginating through IsTruncated/Marker.
func iamListUsers(ctx context.Context, c *IAMClient, pathPrefix string) ([]iamUserXML, error) {
	params := url.Values{}
	params.Set("Action", "ListUsers")
	if pathPrefix != "" {
		params.Set("PathPrefix", pathPrefix)
	}

	users := make([]iamUserXML, 0)
	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response listUsersResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse ListUsers response: %w", err)
		}
		users = append(users, response.Result.Users...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	return users, nil
}

type listAttachedRolePoliciesResponseXML struct {
	XMLName xml.Name `xml:"ListAttachedRolePoliciesResponse"`
	Result  struct {
		PolicyARNs  []string `xml:"AttachedPolicies>member>PolicyArn"`
		IsTruncated bool     `xml:"IsTruncated"`
		Marker      string   `xml:"Marker"`
	} `xml:"ListAttachedRolePoliciesResult"`
}

// iamListRoleAttachedPolicyARNs returns all attached (managed) policy ARNs for
// a role, paginating through IsTruncated/Marker.
func iamListRoleAttachedPolicyARNs(ctx context.Context, c *IAMClient, roleName string) ([]string, error) {
	params := url.Values{}
	params.Set("Action", "ListAttachedRolePolicies")
	params.Set("RoleName", roleName)

	arns := make([]string, 0)
	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response listAttachedRolePoliciesResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse ListAttachedRolePolicies response: %w", err)
		}
		arns = append(arns, response.Result.PolicyARNs...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	return arns, nil
}

type listAttachedGroupPoliciesResponseXML struct {
	XMLName xml.Name `xml:"ListAttachedGroupPoliciesResponse"`
	Result  struct {
		PolicyARNs  []string `xml:"AttachedPolicies>member>PolicyArn"`
		IsTruncated bool     `xml:"IsTruncated"`
		Marker      string   `xml:"Marker"`
	} `xml:"ListAttachedGroupPoliciesResult"`
}

// iamListGroupAttachedPolicyARNs returns all attached (managed) policy ARNs for
// a group, paginating through IsTruncated/Marker.
func iamListGroupAttachedPolicyARNs(ctx context.Context, c *IAMClient, groupName string) ([]string, error) {
	params := url.Values{}
	params.Set("Action", "ListAttachedGroupPolicies")
	params.Set("GroupName", groupName)

	arns := make([]string, 0)
	err := iamPaginate(ctx, c, params, func(body []byte) (bool, string, error) {
		var response listAttachedGroupPoliciesResponseXML
		if err := xml.Unmarshal(body, &response); err != nil {
			return false, "", fmt.Errorf("could not parse ListAttachedGroupPolicies response: %w", err)
		}
		arns = append(arns, response.Result.PolicyARNs...)
		return response.Result.IsTruncated, response.Result.Marker, nil
	})
	if err != nil {
		return nil, err
	}
	return arns, nil
}

// iamGetGroupMembers returns all user names that are members of a group via
// GetGroup, paginating through IsTruncated/Marker.
func iamGetGroupMembers(ctx context.Context, c *IAMClient, groupName string) ([]string, error) {
	_, members, err := iamGetGroupWithMembers(ctx, c, groupName)
	return members, err
}

// iamAttachPolicy attaches a managed policy to an entity (Attach{User,Role,Group}Policy).
func iamAttachPolicy(ctx context.Context, c *IAMClient, action, entityKey, entityName, policyARN string) error {
	params := url.Values{}
	params.Set("Action", action)
	params.Set(entityKey, entityName)
	params.Set("PolicyArn", policyARN)
	_, err := c.DoRequest(ctx, params, "iam")
	return err
}

// iamDetachPolicy detaches a managed policy from an entity (Detach{User,Role,Group}Policy).
func iamDetachPolicy(ctx context.Context, c *IAMClient, action, entityKey, entityName, policyARN string) error {
	params := url.Values{}
	params.Set("Action", action)
	params.Set(entityKey, entityName)
	params.Set("PolicyArn", policyARN)
	_, err := c.DoRequest(ctx, params, "iam")
	return err
}

// newAccountIAMClient returns the provider's shared IAMClient, constructing one
// lazily if a test built a RadosgwClient without populating IAM.
func newAccountIAMClient(client *RadosgwClient) *IAMClient {
	if client.IAM != nil {
		return client.IAM
	}
	return NewIAMClient(
		client.Endpoint,
		client.AccessKey,
		client.SecretKey,
		client.SessionToken,
		client.HTTPClient,
	)
}
