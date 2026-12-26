# go-cli

Build shell commands with [Cobra](https://github.com/spf13/cobra).
For a full-screen terminal app, see [go-tui](go-tui.md).

```sh
homelabctl init mytool --runtime go-cli
cd mytool
go run . --help
make test
make build
./mytool version
```

`make test` flags direct calls to `api.NewClient`, runs `go vet` and
tests with the race detector. To pass arguments through Make, use
`make run ARGS='--help'`.

## Adding a command

Add `"strings"` to the imports in `main.go` and define `greetCmd`
alongside the other commands. The file already imports `fmt` and `cobra`.

```go
func greetCmd() *cobra.Command {
	var loud bool
	cmd := &cobra.Command{
		Use:   "greet <name>",
		Short: "say hello",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			msg := "hello, " + args[0]
			if loud {
				msg = strings.ToUpper(msg)
			}
			fmt.Println(msg)
			return nil
		},
	}
	cmd.Flags().BoolVar(&loud, "loud", false, "shout it")
	return cmd
}
```

In `rootCmd`, add `greetCmd()` to the existing registration.

```go
root.AddCommand(updateCmd(), versionCmd(), greetCmd())
```

```sh
go run . greet --help
go run . greet world --loud   # HELLO, WORLD
go test ./...
```

Keep command tests separate from `scaffold_test.go`. This project has
no service config or manifests. `make regen` runs `go mod tidy`.
To refresh the starter files, review the diff from
[`init --overwrite`](../../README.md#refreshing-project-files).

## Releasing

Put the next tag on the first line of `VERSION`. The remaining lines
are your changelog.

```text
v0.2.0

v0.2.0 add the greet command
v0.1.0 Initial release
```

Commit `VERSION` with the code. CI tests and builds pull requests and
pushes to `main`. In a monorepo, the jobs run only when the project or
its workflow changes. Add sibling module paths, such as `go.mod` replace
targets, to `SIBLINGS` in the workflow's `changes` job. When a sibling
changes, CI runs the tests and does not release.

On `main`, CI checks for a GitHub release tagged `v0.2.0`
(`mytool/v0.2.0` in a monorepo). It publishes only if the release is
missing. If a release fails after its tag is pushed, rerun the workflow
run that pushed the tag. If that run can no longer be rerun, or a later
`VERSION` has already released, delete the tag instead, and bump
`VERSION` if it still names that version.

Each release includes `checksums.txt` and archives for macOS and Linux
on amd64 and arm64. The downloader in `update.go` expects `mytool` at
the root of `mytool_<os>_<arch>.tar.gz`. Change the workflow and
downloader together if you rename either.

## Installing a release

For a public standalone repo on an Apple Silicon Mac, replace `owner`
below. On another platform, choose the matching archive.

```sh
mkdir -p "$HOME/bin"
curl -fsSL https://github.com/owner/mytool/releases/latest/download/mytool_darwin_arm64.tar.gz | tar -xz -C "$HOME/bin"
export PATH="$HOME/bin:$PATH"
mytool version
mytool completion install zsh
```

In a monorepo, choose the release tagged for this tool. The repository's
latest release can belong to a sibling. See the
[installation guide](../../README.md#install) for shell setup and
macOS download checks.

`completion.go` can add a hook to `~/.bashrc` or `~/.zshrc`. Pass
`bash` or `zsh` after `install`, or use `--file` for another startup file.
For fish, `mytool completion install fish` creates the completion
directory, prints the setup command to stderr and exits with status 1.
Run that command to write the script.

## Automatic updates

Release builds look for a newer stable version among the first 100
GitHub releases. The updater needs public access because it sends no
credentials. In a monorepo it prefers the tool's tag prefix and can
find older releases by archive name.

After an update, the new binary runs your command with the same
arguments, working directory and terminal streams. A one-use environment
variable prevents a second check.

The check times out after 5 seconds and the download after 2 minutes.
If the check or install fails, the current binary warns on stderr and
continues. A failed restart stops the command.

```sh
mytool update --check    # report a newer version without installing
mytool update            # install it now
```

CI sets the version at link time. A `go install` build can use its
embedded module version. Builds that report `dev` skip updates, including
those built from untagged commits or modified checkouts.
