package files

import "testing"

// only the owner may modify a space; the administrator role adds nothing.
func TestActorCanModify(t *testing.T) {
	const alice, bob, root = "alice-id", "bob-id", "admin-id"
	cases := []struct {
		name  string
		actor Actor
		owner string
		want  bool
	}{
		{"owner modifies own", Actor{ID: alice}, alice, true},
		{"user cannot modify another user's", Actor{ID: bob}, alice, false},
		{"admin cannot modify anyone else's", Actor{ID: root, Admin: true}, alice, false},
		{"admin modifies own", Actor{ID: root, Admin: true}, root, true},
		{"anonymous (no id) modifies nothing", Actor{}, alice, false},
		{"anonymous admin flag is not enough", Actor{Admin: true}, alice, false},
		{"empty owner is nobody's", Actor{ID: bob}, "", false},
	}
	for _, c := range cases {
		if got := c.actor.CanModify(c.owner); got != c.want {
			t.Errorf("%s: CanModify = %v, want %v", c.name, got, c.want)
		}
		if p := c.actor.Permissions(c.owner); p.CanModify != c.want || p.CanUpload != c.want {
			t.Errorf("%s: Permissions = %+v, want both %v", c.name, p, c.want)
		}
	}
}
