package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/protocol"
)

// skillServer serves skills as the control plane does, and counts fetches.
type skillServer struct {
	mu      sync.Mutex
	skills  map[string]protocol.Skill
	fetches int
}

func newSkillRunner(t *testing.T, skills ...protocol.Skill) (*runner, *skillServer) {
	t.Helper()
	ss := &skillServer{skills: map[string]protocol.Skill{}}
	for _, s := range skills {
		ss.skills[s.Name] = s
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.URL.Path, protocol.SkillPath+"/")
		if !ok || r.Header.Get("Authorization") != "Bearer "+runtimeToken {
			http.NotFound(w, r)
			return
		}
		ss.mu.Lock()
		defer ss.mu.Unlock()
		s, ok := ss.skills[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		ss.fetches++
		_ = json.NewEncoder(w).Encode(s)
	}))
	t.Cleanup(srv.Close)
	return &runner{
		cfg: config{Workspace: t.TempDir()},
		log: slog.New(slog.DiscardHandler),
		cp:  &controlPlane{base: srv.URL, token: runtimeToken, http: srv.Client()},
		ws:  newWorkspace(t),
		now: time.Now,
	}, ss
}

func (ss *skillServer) set(s protocol.Skill) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.skills[s.Name] = s
}

func (ss *skillServer) count() int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.fetches
}

var offers = protocol.Skill{
	SkillRef: protocol.SkillRef{Name: "write-offers", Description: "Write offers.\nIn CHF.", Version: "v1"},
	Body:     "# Offers\n\nSee references/prices.md.",
	Files: map[string]string{
		"references/prices.md": "# Prices\n",
		"scripts/total.sh":     "#!/bin/sh\necho 42\n",
	},
}

func TestThePromptListsTheSkills(t *testing.T) {
	r := &runner{cfg: config{Workspace: "/workspace"}, ws: newWorkspace(t), now: time.Now}
	boot := protocol.Bootstrap{
		Agent:  protocol.Agent{Name: "Scout"},
		Skills: []protocol.SkillRef{offers.SkillRef},
	}
	got := r.systemPrompt(boot)
	if !strings.Contains(got, "## Your skills") || !strings.Contains(got, "- write-offers: Write offers. In CHF.\n") ||
		strings.Contains(got, "# Offers") {
		t.Errorf("prompt:\n%s", got)
	}
	boot.Skills = nil
	if got := r.systemPrompt(boot); strings.Contains(got, "skill") {
		t.Errorf("prompt without skills:\n%s", got)
	}
}

func TestSkillReadReadsASkillAndItsFiles(t *testing.T) {
	r, ss := newSkillRunner(t, offers)
	tl := r.skillTool([]protocol.SkillRef{offers.SkillRef}, "/workspace/.keera/skills")
	call := func(args string) (string, error) {
		return tl.run(context.Background(), json.RawMessage(args))
	}

	got, err := call(`{"name":"write-offers"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Offers", "references/prices.md, scripts/total.sh", "/workspace/.keera/skills/write-offers"} {
		if !strings.Contains(got, want) {
			t.Errorf("instructions lack %q:\n%s", want, got)
		}
	}
	if got, err := call(`{"name":"write-offers","file":"./references/prices.md"}`); err != nil || got != "# Prices\n" {
		t.Errorf("file = %q, %v", got, err)
	}
	if _, err := call(`{"name":"write-offers","file":"nope.md"}`); err == nil || !strings.Contains(err.Error(), "references/prices.md") {
		t.Errorf("a missing file = %v", err)
	}
	if _, err := call(`{"name":"other"}`); err == nil || !strings.Contains(err.Error(), "write-offers") {
		t.Errorf("a skill it lacks = %v", err)
	}
	// Fetched once per version.
	if n := ss.count(); n != 1 {
		t.Errorf("fetched %d times", n)
	}
	v2 := offers
	v2.Version, v2.Body = "v2", "# Offers, new"
	ss.set(v2)
	tl = r.skillTool([]protocol.SkillRef{v2.SkillRef}, "")
	if got, _ := tl.run(context.Background(), json.RawMessage(`{"name":"write-offers"}`)); !strings.HasPrefix(got, "# Offers, new") ||
		strings.Contains(got, "for your shell") {
		t.Errorf("after an edit: %q", got)
	}
}

func TestSyncSkillsWritesOnlyItsOwnFolders(t *testing.T) {
	triage := protocol.Skill{SkillRef: protocol.SkillRef{Name: "triage", Description: "Sort.", Version: "v1"}, Body: "# Triage"}
	r, ss := newSkillRunner(t, offers, triage)
	root := filepath.Join(t.TempDir(), "skills")
	ctx := context.Background()

	// The owner's own skill, of a name the agent is given too.
	mine := filepath.Join(root, "triage")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(mine, "SKILL.md"), []byte("mine"), 0o644)

	bad := protocol.SkillRef{Name: "../escape", Version: "v1"}
	if err := r.syncSkills(ctx, root, []protocol.SkillRef{offers.SkillRef, triage.SkillRef, bad}); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(root, "write-offers", "SKILL.md"))
	if err != nil || !strings.HasPrefix(string(md), "---\nname: write-offers\ndescription: \"Write offers.\\nIn CHF.\"\n---\n\n# Offers") {
		t.Fatalf("SKILL.md = %q, %v", md, err)
	}
	if info, err := os.Stat(filepath.Join(root, "write-offers", "scripts", "total.sh")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the script = %v, %v", info, err)
	}
	if got, _ := os.ReadFile(filepath.Join(mine, "SKILL.md")); string(got) != "mine" {
		t.Errorf("the owner's skill was replaced: %q", got)
	}
	if exists(filepath.Join(filepath.Dir(root), "escape")) {
		t.Error("a bad name reached outside")
	}

	// Unchanged, nothing is fetched again.
	n := ss.count()
	if err := r.syncSkills(ctx, root, []protocol.SkillRef{offers.SkillRef}); err != nil {
		t.Fatal(err)
	}
	if ss.count() != n {
		t.Error("an unchanged skill was fetched again")
	}

	// A new version replaces the folder; a file it no longer has goes.
	v2 := offers
	v2.Version, v2.Files = "v2", map[string]string{"references/prices.md": "# New prices\n"}
	ss.set(v2)
	if err := r.syncSkills(ctx, root, []protocol.SkillRef{v2.SkillRef}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "write-offers", "references", "prices.md")); string(got) != "# New prices\n" {
		t.Errorf("prices = %q", got)
	}
	if exists(filepath.Join(root, "write-offers", "scripts")) {
		t.Error("a removed file stayed")
	}

	// Taken away, its folder goes; the owner's stays.
	if err := r.syncSkills(ctx, root, nil); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(root, "write-offers")) || !exists(mine) {
		t.Error("after taking the skills away, the folders are wrong")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".keera-write") {
			t.Errorf("a temporary folder stayed: %s", e.Name())
		}
	}
}
