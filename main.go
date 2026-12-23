// Command homelabctl creates starter projects and renders Kubernetes
// manifests for services.
package main

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/spf13/cobra"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// Version holds the release number that CI sets with -ldflags. For go install,
// version falls back to the embedded module version.
var Version string

func version() string {
	var module string
	if bi, ok := debug.ReadBuildInfo(); ok {
		module = bi.Main.Version
	}
	return pickVersion(Version, module)
}

// Trust the linker version first. Treat pseudo-versions and modified
// checkouts as dev so self-update leaves them alone.
func pickVersion(ldflags, modver string) string {
	switch {
	case ldflags != "":
		return ldflags
	case !semver.IsValid(modver),
		semver.Canonical(modver) != modver,
		module.IsPseudoVersion(modver):
		return "dev"
	default:
		return modver
	}
}

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "homelabctl",
		Short:         "scaffold services and render their manifests",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(initCmd(), renderCmd(), regenCmd(), diffCmd(), checkCmd(), statusCmd(), registerCmd(), imageCmd(), vaultCmd(), updateCmd(), versionCmd())

	root.InitDefaultCompletionCmd()
	for _, c := range root.Commands() {
		if c.Name() == "completion" {
			c.AddCommand(completionInstallCmd("homelabctl"))
		}
	}
	return root
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "print the version",
		Args:  cobra.NoArgs,
		Run:   func(_ *cobra.Command, _ []string) { fmt.Println(version()) },
	}
}

func main() {
	root := rootCmd()
	if err := autoUpdate(root); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
