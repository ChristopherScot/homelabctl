package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/vault"
	"github.com/spf13/cobra"
)

// vaultCmd previews or applies the policy and Kubernetes auth role that the
// generated SecretStore needs.
func vaultCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "vault",
		Short: "print or apply the Vault policy and role a service needs",
		Long: "Preview Vault CLI commands for the secrets in config.yaml.\n" +
			"With --apply, write the policy and role to Vault and verify the role.",
		Args: cobra.NoArgs,
	}
	var apply bool
	cmd.Flags().BoolVar(&apply, "apply", false, "write to Vault instead of printing")
	cmd.RunE = func(*cobra.Command, []string) error {
		path, err := findConfig()
		if err != nil {
			return err
		}
		c, err := config.Load(path)
		if err != nil {
			return err
		}
		if c.Secrets == nil {
			return fmt.Errorf("%s declares no secrets, so it needs no Vault role", path)
		}
		if apply {
			return applyVault(c)
		}
		fmt.Print(vaultCommands(c))
		return nil
	}
	return cmd
}

// vaultPolicy grants read access to the KV data at each base path and its
// descendants. It grants read and list access to the corresponding metadata.
func vaultPolicy(c *config.Config) string {
	var b strings.Builder
	for _, base := range vaultPolicyPaths(c) {
		fmt.Fprintf(&b, `path "kv/data/%s" {
  capabilities = ["read"]
}
path "kv/data/%s/*" {
  capabilities = ["read"]
}
path "kv/metadata/%s" {
  capabilities = ["read", "list"]
}
path "kv/metadata/%s/*" {
  capabilities = ["read", "list"]
}
`, base, base, base, base)
	}
	return b.String()
}

// vaultPolicyPaths returns the sorted, distinct paths from vaultPath and the
// per-key overrides. A key can point outside the default path. Granting access
// to a common ancestor such as shared/ could expose credentials from other
// services.
func vaultPolicyPaths(c *config.Config) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.Trim(p, "/")
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(c.Secrets.VaultPath)
	for _, k := range c.Secrets.Keys {
		add(k.Path)
	}
	slices.Sort(out)
	return out
}

// serviceRole supplies the bindings, policy name and token TTL for both the
// preview and the API request.
func serviceRole(c *config.Config) vault.Role {
	return vault.Role{
		ServiceAccounts: []string{c.ServiceAccountName()},
		Namespaces:      []string{c.Namespace},
		Policies:        []string{c.VaultPolicyName()},
		TTLSeconds:      3600,
	}
}

// vaultCommands shows the Vault CLI equivalent of the policy and role writes.
func vaultCommands(c *config.Config) string {
	r := serviceRole(c)
	return fmt.Sprintf(`# Vault policy and Kubernetes auth role for %s.
# Run homelabctl vault --apply to write both and verify the role.

vault policy write %s - <<'POLICY'
%sPOLICY

vault write auth/kubernetes/role/%s \
  bound_service_account_names=%s \
  bound_service_account_namespaces=%s \
  policies=%s \
  ttl=%s
`, c.Name, c.VaultPolicyName(), vaultPolicy(c), c.VaultRoleName(),
		strings.Join(r.ServiceAccounts, ","), strings.Join(r.Namespaces, ","),
		strings.Join(r.Policies, ","), fmt.Sprintf("%ds", r.TTLSeconds))
}

// applyVault writes the policy first, then the Kubernetes auth role. It reads
// the role back to verify the result.
func applyVault(c *config.Config) error {
	token, err := vault.Token()
	if err != nil {
		return err
	}
	cl, err := vault.New(token)
	if err != nil {
		return err
	}
	ctx := context.Background()

	if err := cl.WritePolicy(ctx, c.VaultPolicyName(), vaultPolicy(c)); err != nil {
		return err
	}
	fmt.Printf("wrote policy %s\n", c.VaultPolicyName())

	want := serviceRole(c)
	if err := cl.WriteRole(ctx, c.VaultRoleName(), want); err != nil {
		return err
	}

	// Compare the bindings and policy names too. A pod can authenticate
	// with a role that still lacks the policy it needs to read secrets.
	got, err := cl.ReadRole(ctx, c.VaultRoleName())
	if err != nil {
		return fmt.Errorf("role was written but could not be read back: %w", err)
	}
	if diff := roleDiff(want, *got); diff != "" {
		return fmt.Errorf("role %s does not match the config after writing:\n%s",
			c.VaultRoleName(), diff)
	}

	fmt.Printf("wrote role auth/kubernetes/role/%s (sa=%s ns=%s) at %s\n",
		c.VaultRoleName(), c.ServiceAccountName(), c.Namespace, cl.Address())
	fmt.Println("verified: reads back as written")
	return nil
}

// roleDiff lists differences in the role bindings, policies and TTL. It
// returns an empty string if they match.
func roleDiff(want, got vault.Role) string {
	var b strings.Builder
	cmp := func(field string, w, g []string) {
		if !slices.Equal(w, g) {
			fmt.Fprintf(&b, "  %s: want %v, got %v\n", field, w, g)
		}
	}
	cmp("bound_service_account_names", want.ServiceAccounts, got.ServiceAccounts)
	cmp("bound_service_account_namespaces", want.Namespaces, got.Namespaces)
	cmp("token_policies", want.Policies, got.Policies)
	if want.TTLSeconds != got.TTLSeconds {
		fmt.Fprintf(&b, "  token_ttl: want %ds, got %ds\n", want.TTLSeconds, got.TTLSeconds)
	}
	return b.String()
}
