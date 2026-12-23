# go-tui

Use `go-tui` for a full-screen terminal app with keyboard navigation.
For a command that prints a result and exits, see [go-cli](go-cli.md).

```sh
homelabctl init mytui --runtime go-tui
cd mytui
go run .
```

Move through the list with the arrow keys. Press `/` to filter by name.
While you type a filter, `q` goes into the search text. Outside the
filter editor, `q` quits. `Ctrl+C` quits in either mode.

In `main.go`, Cobra starts the interface when you run `mytui` without
arguments. Subcommands like `mytui version` and
`mytui completion install bash` work without opening the list.

## Editing the list

Start in `model.go`. `newModel` supplies two sample items. Replace them
with your data. Each `item` exposes a title and description for display
and a `FilterValue` for search. The list starts at zero width and height.
The first `tea.WindowSizeMsg` lets `Update` size it to the terminal,
less the padding in `appStyle`.

The scaffold uses [Bubble Tea](https://github.com/charmbracelet/bubbletea)
v2, [Bubbles](https://github.com/charmbracelet/bubbles) for the list and
[Lip Gloss](https://github.com/charmbracelet/lipgloss) for styling.
Match the `charm.land/.../v2` imports in `go.mod` when copying examples.
For older code, check `UPGRADE_GUIDE_V2.md` in the Bubble Tea module.

| Method | How the starter uses it |
| --- | --- |
| `Init() tea.Cmd` | Requests the terminal background color so the list can adapt its styles. |
| `Update(tea.Msg) (tea.Model, tea.Cmd)` | Handles background, resize and key messages, then passes other input to the list. |
| `View() tea.View` | Renders the list with padding and sets `AltScreen` on the returned view. |

The app disables the list's built-in quit bindings. Keep the filter check
ahead of any shortcuts for printable keys. In the `tea.KeyPressMsg`
case, `break` lets the code below the switch pass the key to `m.list.Update`.

```go
case tea.KeyPressMsg:
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	if m.list.FilterState() == list.Filtering {
		break
	}
	if key.Matches(msg, quitKey) {
		return m, tea.Quit
	}
```

For a network request or another slow operation, return a `tea.Cmd`.
Handle its result as a message in `Update` and store the new data in
the model. Waiting inside `Update` would stop keyboard input and redraws.

## Testing and releasing

```sh
make test
make build
./mytui version
```

`scaffold_test.go` covers version selection and release lookup. Add tests
for your messages in a separate file. `make regen` runs `go mod tidy`.
The project has no service config or deployment manifests.

Set the first line of `VERSION` and push to `main`. If that version has
no GitHub release, CI publishes macOS and Linux archives. A release
build checks for updates before starting the interface.
Run `mytui update --check` to check without installing, or `mytui update` to install
a newer version. See [Releasing a Go tool](go-cli.md#releasing) for
monorepo tags and the archive names that `update.go` expects.
