package runtime

import "testing"

// Android uses the application ID across releases, so changes to the
// conversion can leave users with a second app.
func TestAppID(t *testing.T) {
	for _, tc := range []struct {
		name   string
		module string
		want   string
	}{
		{"single repo", "github.com/owner/pokedex", "com.github.owner.pokedex"},
		{"monorepo path", "github.com/owner/pokemon/services/dex", "com.github.owner.pokemon.services.dex"},
		{"hyphen becomes underscore", "github.com/owner/pokedex-tui", "com.github.owner.pokedex_tui"},
		{"leading digit is prefixed", "github.com/owner/2fa", "com.github.owner.a2fa"},
		{"uppercase is lowered", "github.com/ChristopherScot/Pokemon", "com.github.christopherscot.pokemon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Params{Module: tc.module, Name: "x"}
			if got := p.AppID(); got != tc.want {
				t.Errorf("AppID() = %q, want %q", got, tc.want)
			}
		})
	}
}

// A project without a module still needs a dotted ID.
func TestAppIDWithoutAModule(t *testing.T) {
	p := Params{Name: "pokedex"}
	if got := p.AppID(); got != "app.pokedex" {
		t.Errorf("AppID() = %q, want app.pokedex", got)
	}
}

func TestTitle(t *testing.T) {
	for name, want := range map[string]string{
		"pokedex":        "Pokedex",
		"pokedex-tui":    "Pokedex Tui",
		"my_cool_app":    "My Cool App",
		"pokedex-mobile": "Pokedex Mobile",
	} {
		if got := (Params{Name: name}).Title(); got != want {
			t.Errorf("Title(%q) = %q, want %q", name, got, want)
		}
	}
}
