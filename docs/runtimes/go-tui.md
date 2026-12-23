# go-tui

Build a full-screen terminal app with keyboard navigation. For commands
that print a result and exit, see [go-cli](go-cli.md).

```sh
homelabctl init mytui --runtime go-tui
cd mytui
go run .
```

Use the arrow keys to move and `/` to filter by name. Outside the filter editor, `q` quits. In
the editor, it types the letter. `Ctrl+C` quits in either mode.

In `main.go`, Cobra opens the list only when you run `mytui` without
arguments. Try `mytui version` or `mytui completion install bash`
without starting the interface.

## Editing the list

Replace the two items in `newModel` in `model.go`. Each `item` supplies a
title and description for display and a `FilterValue` for search.
The list starts at zero size. On the first `tea.WindowSizeMsg`, `Update`
fits it to the terminal after subtracting the padding in `appStyle`.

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

The app disables the list's quit bindings. Check for filtering before
handling printable shortcuts. Here `break` passes the key on to
`m.list.Update` below the switch.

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

Return a `tea.Cmd` for slow work and handle its result in `Update`.
Waiting inside `Update` blocks keyboard input and redraws.

## Testing and releasing

```sh
make test
make build
./mytui version
```

`scaffold_test.go` covers version selection and release lookup. Add tests
for your messages in a separate file. `make regen` runs `go mod tidy`.
The project has no service config or deployment manifests.

Set the first line of `VERSION` and push to `main`. CI publishes macOS
and Linux archives if the release is missing. See
[Releasing a Go tool](go-cli.md#releasing) for monorepo tags and archive names.

Release builds check for updates before opening the list. Run
`mytui update --check` to check without installing or `mytui update`
to install a newer version.
