package runtime

import (
	"strings"
	"testing"
)

// `homelabctl regen` starts by finding config.yaml, and init writes one
// only for a Deployable runtime. In any other runtime a regen target can
// only fail ("no config.yaml in ... or any parent up to the repository
// root"), so its Makefile must not offer one.
func TestOnlyRuntimesWithAConfigOfferMakeRegen(t *testing.T) {
	checked := 0
	for _, name := range Names() {
		r, err := Get(name)
		if err != nil {
			t.Fatalf("Get(%q) = %v", name, err)
		}
		if r.Artifacts(testParams()).Deployable {
			continue
		}
		checked++
		if strings.Contains(renderedMakefile(t, name), "\nregen:") {
			t.Errorf("%s writes no config.yaml, so its `make regen` can only fail", name)
		}
	}
	if checked == 0 {
		t.Fatal("no runtime without a config.yaml to check")
	}
}
