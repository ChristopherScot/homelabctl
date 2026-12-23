# go-cli

Use `go-cli` for a command you can run from a shell or a script.
The generated project uses [Cobra](https://github.com/spf13/cobra),
as does `homelabctl` itself. For a full-screen interface, see
[go-tui](go-tui.md).

```sh
homelabctl init mytool --runtime go-cli
cd mytool
go run . --help
make test
make build
./mytool version
```

`make test` checks for direct use of `api.NewClient`, runs `go vet`
and tests with the race detector. `make build` writes `./mytool`. To pass arguments
through Make, use `make run ARGS='--help'`.

## Adding a command

Define commands in `main.go`. Add `"strings"` to the imports for this
example. The file already imports `fmt` and `cobra`.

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

Keep the starter tests in `scaffold_test.go` and put command tests in
a separate file. `make regen` runs `go mod tidy` to refresh `go.mod`
and `go.sum`. The tool has no service config or Kubernetes manifests.
To adopt a newer template, review the diff from
[`init --overwrite`](../../README.md#refreshing-project-files).

## Releasing

Put the next tag on the first line of `VERSION`. The remaining lines
are your changelog.

```text
v0.2.0

v0.2.0 add the greet command
v0.1.0 Initial release
```

Commit the file with the code you want to ship. The generated workflow
tests and builds on pull requests and pushes to `main`. In a monorepo,
both triggers filter on the project directory and its workflow. Include
any sibling modules the tool builds against in both path lists.

On a successful push or manual run on `main`, CI checks GitHub Releases
for `v0.2.0`, or `mytool/v0.2.0` in a monorepo. If the release exists,
CI skips publication. If it's missing, CI builds archives for macOS
and Linux on amd64 and arm64, then publishes them with `checksums.txt`.
You can rerun a failed release without editing `VERSION` again.

Keep the archive name `mytool_<os>_<arch>.tar.gz` and put `mytool` at
its root. The downloader in `update.go` looks for both names. Update
the workflow and downloader together if you change them.

## Installing a release

This example installs a tool from a public standalone repository on an
Apple Silicon Mac. Replace `owner` and choose your platform's archive.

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
directory and exits with instructions for writing the script.

## Automatic updates

Before running a command, a release build looks for a newer stable
release on GitHub. It searches the first 100 releases. A monorepo tool
prefers its tag prefix and can fall back to an older naming scheme by
matching the archive. The updater uses unauthenticated requests, so it
needs public access to the release.

After installing an update, the process restarts with the same arguments,
working directory and terminal streams. A one-use environment marker
prevents another check on restart. The new binary runs your command.

The check times out after 5 seconds and the download after 2 minutes.
A failed check or install prints a warning to stderr and the current
binary continues. A failed restart stops the command.

```sh
mytool update --check    # report a newer version without installing
mytool update            # install it now
```

CI sets the version at link time. A `go install` build can use its
embedded module version. Builds that report `dev` skip updates, including
those built from untagged commits or modified checkouts.
