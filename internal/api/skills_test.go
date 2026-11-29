package api

import (
	"testing"

	"github.com/bespinian/keera-agents/internal/store"
)

func TestOnlyTheCreatorAndAdministratorsChangeASkill(t *testing.T) {
	k := store.Skill{OrgID: "org_a", CreatedByID: "usr_ada"}
	for _, tc := range []struct {
		name string
		p    Principal
		want bool
	}{
		{"creator", owner, true},
		{"administrator", admin, true},
		{"operator", operator, true},
		{"member", member, false},
	} {
		if got := viewSkill(tc.p, k).CanEdit; got != tc.want {
			t.Errorf("%s: can edit = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A skill names the agents it is given to, but another member's workspace
// stays private, as on its own routes.
func TestASkillHidesOtherMembersWorkspaces(t *testing.T) {
	k := store.Skill{OrgID: "org_a", Users: []store.SkillUser{
		{ID: "agt_1", Kind: store.KindAgent, OwnerID: "usr_ada"},
		{ID: "wks_ada", Kind: store.KindWorkspace, OwnerID: "usr_ada"},
		{ID: "wks_bob", Kind: store.KindWorkspace, OwnerID: "usr_bob"},
	}}
	for _, tc := range []struct {
		name string
		p    Principal
		want []string
	}{
		{"ada", owner, []string{"agt_1", "wks_ada"}},
		{"bob", member, []string{"agt_1", "wks_bob"}},
		{"administrator", admin, []string{"agt_1", "wks_ada", "wks_bob"}},
	} {
		v := viewSkill(tc.p, k)
		var got []string
		for _, u := range v.Users {
			got = append(got, u.ID)
		}
		if len(got) != len(tc.want) || v.UsedBy != 3 {
			t.Errorf("%s: users %v, used by %d; want %v", tc.name, got, v.UsedBy, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: users %v, want %v", tc.name, got, tc.want)
			}
		}
	}
}
