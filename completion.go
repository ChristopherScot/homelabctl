package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// completionInstallCmd adds the completion hook to a Bash or Zsh startup file
// if missing. For fish it creates the directory and returns an error with the
// command to run.
func completionInstallCmd(binary string) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:       "install [bash|zsh|fish]",
		Short:     "install Bash or Zsh completion, or show the fish setup command",
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{"bash", "zsh", "fish"},
		RunE: func(_ *cobra.Command, args []string) error {
			return installCompletion(binary, args[0], file)
		},
	}
	// A custom ZDOTDIR can put .zshrc outside the home directory.
	cmd.Flags().StringVar(&file, "file", "", "shell startup file (fish uses only its directory)")
	return cmd
}

func installCompletion(binary, shell, file string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("get home directory: %w", err)
	}

	var rc, line string
	switch shell {
	case "zsh":
		rc = filepath.Join(home, ".zshrc")
		line = fmt.Sprintf("source <(%s completion zsh)", binary)
	case "bash":
		rc = filepath.Join(home, ".bashrc")
		line = fmt.Sprintf("source <(%s completion bash)", binary)
	case "fish":
		// fish loads scripts from its completions directory.
		dir := filepath.Join(home, ".config", "fish", "completions")
		if file != "" {
			dir = filepath.Dir(file)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		return fmt.Errorf("for fish, run: %s completion fish > %s/%s.fish", binary, dir, binary)
	default:
		return fmt.Errorf("unsupported shell %q (use bash, zsh or fish)", shell)
	}

	if file != "" {
		rc = file
		if err := os.MkdirAll(filepath.Dir(rc), 0o755); err != nil {
			return fmt.Errorf("create directory for %s: %w", rc, err)
		}
	}

	if b, err := os.ReadFile(rc); err == nil && strings.Contains(string(b), line) {
		fmt.Printf("completion already installed in %s\n", rc)
		return nil
	}

	f, err := os.OpenFile(rc, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", rc, err)
	}
	defer f.Close()
	if _, err := f.WriteString(fmt.Sprintf("\n# %s shell completion\n%s\n", binary, line)); err != nil {
		return fmt.Errorf("write %s: %w", rc, err)
	}

	fmt.Printf("completion installed in %s\n", rc)
	fmt.Printf("restart your shell, or run: source %s\n", rc)
	return nil
}
