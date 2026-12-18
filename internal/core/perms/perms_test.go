package perms

import (
	"slices"
	"testing"
)

func TestSeededGroupsHoldTheirSets(t *testing.T) {
	for key, want := range map[string]Set{"admins": SeedAdmins, "developers": SeedDevelopers, "viewers": SeedViewers} {
		if got := SeedGroup(key); got != want {
			t.Errorf("%s: its roles hold %b, the set %b", key, got, want)
		}
	}
}

func TestKinds(t *testing.T) {
	for _, names := range [][]string{{"production"}, {"other", "previews"}, nil} {
		k, err := KindBits(names)
		if err != nil {
			t.Fatal(err)
		}
		if got := KindNames(uint8(k)); !slices.Equal(got, names) {
			t.Errorf("%v came back as %v", names, got)
		}
	}
	if _, err := KindBits([]string{"staging"}); err == nil {
		t.Error("an unknown kind passed")
	}
}
