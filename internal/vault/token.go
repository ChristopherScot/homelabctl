package vault

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Token checks VAULT_TOKEN, the file named by VAULT_TOKEN_FILE, then
// ~/.vault-token (the default location for vault login). It skips empty tokens
// and missing files. Other errors reading the explicit file stop the search.
func Token() (string, error) {
	if t := strings.TrimSpace(os.Getenv("VAULT_TOKEN")); t != "" {
		return t, nil
	}
	if p := strings.TrimSpace(os.Getenv("VAULT_TOKEN_FILE")); p != "" {
		t, err := readTokenFile(p)
		if err != nil {
			return "", err
		}
		if t != "" {
			return t, nil
		}
	}
	home, err := os.UserHomeDir()
	if err == nil {
		t, err := readTokenFile(filepath.Join(home, ".vault-token"))
		if err == nil && t != "" {
			return t, nil
		}
	}
	return "", fmt.Errorf("no Vault token: set VAULT_TOKEN, or run `vault login` " +
		"(which writes ~/.vault-token), or point VAULT_TOKEN_FILE at one")
}

func readTokenFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	return strings.TrimSpace(string(b)), nil
}
