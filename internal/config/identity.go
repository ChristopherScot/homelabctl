package config

// ServiceAccountName returns an empty string without secrets so the pod uses
// its namespace default.
func (c *Config) ServiceAccountName() string {
	if c.Secrets == nil {
		return ""
	}
	return c.Name
}

// VaultRoleName identifies the Vault role the SecretStore uses to log in.
func (c *Config) VaultRoleName() string { return c.Name }

// VaultPolicyName identifies the ACL policy attached to the service's role.
func (c *Config) VaultPolicyName() string { return c.Name }

// SecretStoreName identifies the store the ExternalSecret reads from.
func (c *Config) SecretStoreName() string { return "vault-" + c.Name }

// SecretName identifies the Secret ESO fills for envFrom.
func (c *Config) SecretName() string { return c.Name + "-secrets" }

// AppName returns the Argo CD Application name used by the status command.
func (c *Config) AppName() string { return c.Name }
