package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/id"
)

func TestSkillsAreGivenToAgents(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	scout := newAgent(t, st, "org_a", "Scout")
	writer := newAgent(t, st, "org_a", "Writer")
	offers, err := st.CreateSkill(ctx, Skill{
		ID: id.New("skl"), OrgID: "org_a", Name: "write-offers", Description: "Write offers.", Body: "# Offers",
		Files: map[string]string{"references/prices.md": "# Prices"}, CreatedBy: "ada@example.com", CreatedByID: "usr_ada",
	})
	if err != nil {
		t.Fatal(err)
	}
	if offers.Files["references/prices.md"] != "# Prices" || offers.UpdatedBy != "ada@example.com" {
		t.Fatalf("CreateSkill = %+v", offers)
	}
	// Names are unique in an organisation, not across them.
	if _, err := st.CreateSkill(ctx, Skill{ID: id.New("skl"), OrgID: "org_a", Name: "write-offers", Description: "x", Body: "x", CreatedBy: "ada", CreatedByID: "usr_ada"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second write-offers = %v", err)
	}
	theirs, err := st.CreateSkill(ctx, Skill{ID: id.New("skl"), OrgID: "org_b", Name: "write-offers", Description: "x", Body: "x", CreatedBy: "bob", CreatedByID: "usr_bob"})
	if err != nil {
		t.Fatal(err)
	}
	triage, _ := st.CreateSkill(ctx, Skill{ID: id.New("skl"), OrgID: "org_a", Name: "triage", Description: "Sort mail.", Body: "# Triage", CreatedBy: "ada", CreatedByID: "usr_ada"})

	if err := st.SetAgentSkills(ctx, scout.ID, []string{offers.ID, triage.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAgentSkills(ctx, writer.ID, []string{offers.ID}); err != nil {
		t.Fatal(err)
	}
	mine, err := st.AgentSkills(ctx, scout.ID)
	if err != nil || len(mine) != 2 || mine[0].Name != "triage" || mine[1].Body != "" {
		t.Fatalf("AgentSkills = %+v, %v", mine, err)
	}
	got, err := st.Skill(ctx, offers.ID)
	if err != nil || len(got.Users) != 2 || got.Users[0].Name != "Scout" {
		t.Fatalf("Skill = %+v, %v", got, err)
	}
	list, _ := st.Skills(ctx, "org_a")
	if len(list) != 2 || list[1].Name != "write-offers" || list[1].Body != "" || len(list[1].Users) != 2 {
		t.Fatalf("Skills = %+v", list)
	}

	whole, err := st.AgentSkill(ctx, scout.ID, "write-offers")
	if err != nil || whole.Body != "# Offers" || whole.Files["references/prices.md"] != "# Prices" {
		t.Fatalf("AgentSkill = %+v, %v", whole, err)
	}
	if _, err := st.AgentSkill(ctx, writer.ID, "triage"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a skill Writer was not given = %v", err)
	}
	// Another organisation's skill never counts, even if a row names it.
	if err := st.SetAgentSkills(ctx, writer.ID, []string{offers.ID, theirs.ID}); err != nil {
		t.Fatal(err)
	}
	if mine, _ := st.AgentSkills(ctx, writer.ID); len(mine) != 1 || mine[0].ID != offers.ID {
		t.Fatalf("Writer's skills: %+v", mine)
	}

	// An edit changes the version.
	before := got.Version()
	time.Sleep(time.Millisecond)
	got.Body, got.UpdatedBy = "# Offers, in CHF", "bob@example.com"
	edited, err := st.UpdateSkill(ctx, got)
	if err != nil || edited.Body != "# Offers, in CHF" || edited.Version() == before || edited.CreatedBy != "ada@example.com" {
		t.Fatalf("UpdateSkill = %+v, %v", edited, err)
	}

	// Taking one away, and deleting one, leaves the rest.
	if err := st.SetAgentSkills(ctx, scout.ID, []string{triage.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSkill(ctx, triage.ID); err != nil {
		t.Fatal(err)
	}
	if mine, _ := st.AgentSkills(ctx, scout.ID); len(mine) != 0 {
		t.Fatalf("Scout's skills: %+v", mine)
	}
	if got, _ := st.Skill(ctx, offers.ID); len(got.Users) != 1 || got.Users[0].ID != writer.ID {
		t.Fatalf("write-offers' users: %+v", got.Users)
	}
}
