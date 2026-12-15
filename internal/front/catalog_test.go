package front

import (
	"strings"
	"testing"
)

func TestWithServices(t *testing.T) {
	t.Parallel()
	c := Catalog{Abilities: []Ability{{ID: "lookup", Summary: "fresh information"}}}
	if got := c.WithServices(nil); len(got.Abilities) != 1 {
		t.Errorf("no services: %v", got.Abilities)
	}
	got := c.WithServices([]Service{{Name: "playhead", Summary: "Spotify playback"}, {Name: "orbit"}})
	a, ok := got.Ability(ServicesAbility)
	if !ok || !strings.Contains(a.Summary, "playhead (Spotify playback), orbit") || !strings.Contains(a.Example, "playhead") {
		t.Fatalf("services ability: %+v", a)
	}
	if len(c.Abilities) != 1 {
		t.Error("WithServices changed the catalog it was called on")
	}
	// A setup's own services ability wins.
	own := Catalog{Abilities: []Ability{{ID: ServicesAbility, Summary: "mine"}}}
	if a, _ := own.WithServices([]Service{{Name: "x"}}).Ability(ServicesAbility); a.Summary != "mine" {
		t.Errorf("own ability replaced: %+v", a)
	}
}

// TestWithGeneral: the general ability comes last, so anything that needs
// doing can be handed over, and the prompt names it.
func TestWithGeneral(t *testing.T) {
	t.Parallel()
	c := Catalog{Abilities: []Ability{{ID: "lookup", Summary: "fresh information"}}}
	got := c.WithGeneral()
	if len(got.Abilities) != 2 || got.Abilities[1].ID != GeneralAbility || len(c.Abilities) != 1 {
		t.Fatalf("abilities: %+v", got.Abilities)
	}
	if !strings.Contains(got.promptAbilities(), "| `general` |") {
		t.Errorf("prompt: %s", got.promptAbilities())
	}
	own := Catalog{Abilities: []Ability{{ID: GeneralAbility, Summary: "mine"}}}
	if a := own.WithGeneral().Abilities; len(a) != 1 || a[0].Summary != "mine" {
		t.Errorf("own ability replaced: %+v", a)
	}
}
