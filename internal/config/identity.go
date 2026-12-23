package config

// ServiceAccountName returns an empty string without secrets so the pod uses
// its namespace default.
func (c *Config) ServiceAccountName() string {
	if c.Secrets == nil {
		return ""
	}
	return c.Name
}

func (c *Config) VaultRoleName() string { return c.Name }

func (c *Config) VaultPolicyName() string { return c.Name }

func (c *Config) SecretStoreName() string { return "vault-" + c.Name }

// SecretName identifies the Secret ESO fills for envFrom.
func (c *Config) SecretName() string { return c.Name + "-secrets" }

func (c *Config) AppName() string { return c.Name }
