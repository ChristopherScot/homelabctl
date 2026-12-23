package config

// Render, Vault provisioning and preflight must agree on the identities a
// service uses.

// ServiceAccountName returns the pod account bound to the Vault role. Without
// a secrets block, render omits the account and uses the namespace default.
func (c *Config) ServiceAccountName() string {
	if c.Secrets == nil {
		return ""
	}
	return c.Name
}

// VaultRoleName returns the Kubernetes auth role for this service.
func (c *Config) VaultRoleName() string { return c.Name }

// VaultPolicyName returns the policy name for the service's role.
func (c *Config) VaultPolicyName() string { return c.Name }

// SecretStoreName returns the SecretStore that the ExternalSecret references.
func (c *Config) SecretStoreName() string { return "vault-" + c.Name }

// SecretName names the Secret that ESO populates and the pod reads through
// envFrom.
func (c *Config) SecretName() string { return c.Name + "-secrets" }

// AppName returns the Argo CD Application name used by the status command.
func (c *Config) AppName() string { return c.Name }
