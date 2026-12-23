package main

// TestScaffoldedTUIQuitsOnlyOnItsOwnKeys runs these tests inside a generated
// go-tui project.

import (
	"testing"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
)

var ctrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

func sized() model {
	m, _ := newModel().Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return m.(model)
}

func press(m model, k tea.KeyPressMsg) (model, tea.Cmd) {
	got, cmd := m.Update(k)
	return got.(model), cmd
}

// quits looks for tea.QuitMsg in a command or nested batch. It runs commands
// in sequence, so use commands that return at once. tea.Sequence hides its
// messages behind an unexported type.
func quits(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	switch msg := cmd().(type) {
	case tea.QuitMsg:
		return true
	case tea.BatchMsg:
		for _, c := range msg {
			if quits(c) {
				return true
			}
		}
	}
	return false
}

func TestQuitKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  tea.KeyPressMsg
		want bool
	}{
		{"q", tea.KeyPressMsg{Code: 'q', Text: "q"}, true},
		{"ctrl+c", ctrlC, true},
		// Update forwards v and Esc to the list.
		{"v", tea.KeyPressMsg{Code: 'v', Text: "v"}, false},
		{"esc", tea.KeyPressMsg{Code: tea.KeyEscape}, false},
	} {
		_, cmd := press(sized(), tc.key)
		if got := quits(cmd); got != tc.want {
			t.Errorf("Update(%s) quits = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestQuitKeysWhileFiltering(t *testing.T) {
	m, _ := press(sized(), tea.KeyPressMsg{Code: '/', Text: "/"})
	if m.list.FilterState() != list.Filtering {
		t.Fatal("/ did not open the filter")
	}
	m, _ = press(m, tea.KeyPressMsg{Code: 'q', Text: "q"})
	if got := m.list.FilterInput.Value(); got != "q" {
		t.Errorf("filter is %q after typing q: q was taken as a command", got)
	}
	if _, cmd := press(m, ctrlC); !quits(cmd) {
		t.Error("ctrl+c did not quit while a filter was being typed")
	}
}
