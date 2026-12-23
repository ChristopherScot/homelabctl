// Package vault manages Vault's Kubernetes auth roles and ACL policies.
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/vault-client-go"
	"github.com/hashicorp/vault-client-go/schema"
)

// Client reads and writes Vault ACL policies and Kubernetes auth roles.
type Client struct {
	api  *vault.Client
	addr string
}

// ErrNoAddress guards against writing roles to the wrong server when
// VAULT_ADDR is empty.
var ErrNoAddress = errors.New("VAULT_ADDR is not set")

// ErrNotFound means Vault returned 404 for a role or policy lookup.
var ErrNotFound = errors.New("not found")

// New uses VAULT_ADDR and the supplied token. A missing or blank address
// returns [ErrNoAddress].
func New(token string) (*Client, error) {
	addr := strings.TrimSpace(os.Getenv("VAULT_ADDR"))
	if addr == "" {
		return nil, ErrNoAddress
	}
	api, err := vault.New(
		vault.WithAddress(addr),
		vault.WithRequestTimeout(15*time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("vault client for %s: %w", addr, err)
	}
	if token != "" {
		if err := api.SetToken(token); err != nil {
			return nil, fmt.Errorf("setting vault token: %w", err)
		}
	}
	return &Client{api: api, addr: addr}, nil
}

// Address returns VAULT_ADDR as it was when the client was created.
func (c *Client) Address() string { return c.addr }

// Role binds Kubernetes service accounts and namespaces to Vault policies.
// Compare TTLs in seconds because Vault returns "1h" as 3600.
type Role struct {
	ServiceAccounts []string
	Namespaces      []string
	Policies        []string
	TTLSeconds      int
}

// ReadRole wraps [ErrNotFound] on a 404.
func (c *Client) ReadRole(ctx context.Context, name string) (*Role, error) {
	resp, err := c.api.Auth.KubernetesReadAuthRole(ctx, name)
	if err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("role %s: %w", name, ErrNotFound)
		}
		return nil, fmt.Errorf("reading role %s: %w", name, err)
	}
	r := &Role{}
	if r.ServiceAccounts, err = strs(resp.Data["bound_service_account_names"]); err != nil {
		return nil, fmt.Errorf("role %s: bound_service_account_names: %w", name, err)
	}
	if r.Namespaces, err = strs(resp.Data["bound_service_account_namespaces"]); err != nil {
		return nil, fmt.Errorf("role %s: bound_service_account_namespaces: %w", name, err)
	}
	if r.Policies, err = strs(resp.Data["token_policies"]); err != nil {
		return nil, fmt.Errorf("role %s: token_policies: %w", name, err)
	}
	if n, ok := resp.Data["token_ttl"].(json.Number); ok {
		i, err := n.Int64()
		if err != nil {
			return nil, fmt.Errorf("role %s: token_ttl %q: %w", name, n, err)
		}
		r.TTLSeconds = int(i)
	}
	return r, nil
}

// WriteRole creates or replaces a Kubernetes auth role.
func (c *Client) WriteRole(ctx context.Context, name string, r Role) error {
	_, err := c.api.Auth.KubernetesWriteAuthRole(ctx, name,
		schema.KubernetesWriteAuthRoleRequest{
			BoundServiceAccountNames:      r.ServiceAccounts,
			BoundServiceAccountNamespaces: r.Namespaces,
			TokenPolicies:                 r.Policies,
			TokenTtl:                      strconv.Itoa(r.TTLSeconds) + "s",
		})
	if err != nil {
		return fmt.Errorf("writing role %s: %w", name, err)
	}
	return nil
}

// ReadPolicy wraps [ErrNotFound] on a 404.
func (c *Client) ReadPolicy(ctx context.Context, name string) (string, error) {
	resp, err := c.api.System.PoliciesReadAclPolicy(ctx, name)
	if err != nil {
		if isNotFound(err) {
			return "", fmt.Errorf("policy %s: %w", name, ErrNotFound)
		}
		return "", fmt.Errorf("reading policy %s: %w", name, err)
	}
	return resp.Data.Policy, nil
}

// WritePolicy creates or replaces an ACL policy.
func (c *Client) WritePolicy(ctx context.Context, name, document string) error {
	_, err := c.api.System.PoliciesWriteAclPolicy(ctx, name,
		schema.PoliciesWriteAclPolicyRequest{Policy: document})
	if err != nil {
		return fmt.Errorf("writing policy %s: %w", name, err)
	}
	return nil
}

func isNotFound(err error) bool {
	return vault.IsErrorStatus(err, http.StatusNotFound)
}

// A missing field means no bindings. Treating malformed data the same way
// could hide drift.
func strs(v any) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("expected a list, got %T", v)
	}
	out := make([]string, 0, len(items))
	for _, i := range items {
		s, ok := i.(string)
		if !ok {
			return nil, fmt.Errorf("expected a list of strings, found %T", i)
		}
		out = append(out, s)
	}
	return out, nil
}
