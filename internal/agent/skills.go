package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/protocol"
)

// Skills are listed in the system prompt by name and description only. The
// model reads one whole with skill_read when a task needs it, so each costs a
// line per task until then.

// skillsManifest lists the skills this runtime wrote in a folder, by
// version. Only those are its to replace or remove: a workspace's owner may
// keep skills of their own beside them.
const skillsManifest = ".keera-skills.json"

func (c *controlPlane) skill(ctx context.Context, name string) (protocol.Skill, error) {
	var s protocol.Skill
	err := c.do(ctx, http.MethodGet, protocol.SkillPath+"/"+url.PathEscape(name), nil, &s)
	return s, err
}

// skill returns one of the agent's skills whole, fetched once per version.
func (r *runner) skill(ctx context.Context, ref protocol.SkillRef) (protocol.Skill, error) {
	r.mu.RLock()
	s, ok := r.skills[ref.Name]
	r.mu.RUnlock()
	if ok && s.Version == ref.Version {
		return s, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, err := r.cp.skill(ctx, ref.Name)
	if err != nil {
		return s, fmt.Errorf("could not fetch the skill %s: %w", ref.Name, err)
	}
	r.mu.Lock()
	if r.skills == nil {
		r.skills = map[string]protocol.Skill{}
	}
	r.skills[ref.Name] = s
	r.mu.Unlock()
	return s, nil
}

// agentSkillsDir is where an agent with a shell finds its skills' files, to
// run a skill's scripts.
func agentSkillsDir(workspace string) string { return filepath.Join(workspace, ".keera", "skills") }

// workspaceSkillsDir is where pi and Cline both look for skills of their
// user's.
func workspaceSkillsDir(home string) string { return filepath.Join(home, ".agents", "skills") }

// skillsSection lists the skills for the system prompt.
func skillsSection(skills []protocol.SkillRef) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Your skills\n\nA skill holds instructions for one kind of work. When a task matches one, " +
		"read it with skill_read before you start, and follow it.\n\n")
	for _, s := range skills {
		b.WriteString("- " + s.Name + ": " + strings.Join(strings.Fields(s.Description), " ") + "\n")
	}
	return b.String()
}

// skillTool reads a skill, or one of its files. dir is where its files are
// on disk for the shell, or empty.
func (r *runner) skillTool(skills []protocol.SkillRef, dir string) tool {
	names := make([]string, len(skills))
	for i, s := range skills {
		names[i] = s.Name
	}
	enum, _ := json.Marshal(names)
	return tool{
		name: "skill_read",
		description: "Read one of your skills: its instructions, or with file, one of its files. " +
			"Read a skill before a task it covers, and follow it.",
		parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"name":{"type":"string","enum":` + string(enum) + `,"description":"The skill's name."},` +
			`"file":{"type":"string","description":"A file of the skill, by the path its instructions give, ` +
			`such as references/prices.md. Leave it out for the instructions."}},"required":["name"]}`),
		summary: func(args json.RawMessage) string {
			var a struct{ Name, File string }
			_ = json.Unmarshal(args, &a)
			if a.File != "" {
				return "skill_read: " + a.Name + "/" + a.File
			}
			return "skill_read: " + a.Name
		},
		run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var a struct {
				Name string `json:"name"`
				File string `json:"file"`
			}
			if err := decode(args, &a); err != nil {
				return "", err
			}
			i := slices.IndexFunc(skills, func(s protocol.SkillRef) bool { return s.Name == a.Name })
			if i < 0 {
				return "", fmt.Errorf("you have no skill called %q; yours are %s", a.Name, strings.Join(names, ", "))
			}
			s, err := r.skill(ctx, skills[i])
			if err != nil {
				return "", err
			}
			return readSkill(s, strings.TrimPrefix(a.File, "./"), dir)
		},
	}
}

// readSkill is a skill's instructions with a list of its files, or the file
// named.
func readSkill(s protocol.Skill, file, dir string) (string, error) {
	files := slices.Sorted(maps.Keys(s.Files))
	if file != "" && file != protocol.SkillFile {
		content, ok := s.Files[file]
		if !ok {
			if len(files) == 0 {
				return "", fmt.Errorf("the skill %s has no files besides its instructions", s.Name)
			}
			return "", fmt.Errorf("the skill %s has no file %q; its files are %s", s.Name, file, strings.Join(files, ", "))
		}
		return content, nil
	}
	out := s.Body
	if len(files) > 0 {
		out += "\n\n---\nThe skill's files, which skill_read reads with file: " + strings.Join(files, ", ") + "."
		if dir != "" {
			out += " They are also in " + filepath.Join(dir, s.Name) + ", for your shell."
		}
	}
	return out, nil
}

// syncSkills writes the skills into root, a folder each, as the Agent Skills
// format lays them out. A skill is written again only when its version
// changed, and one no longer given is removed. A folder of the same name
// that is not this runtime's is left alone.
func (r *runner) syncSkills(ctx context.Context, root string, skills []protocol.SkillRef) error {
	manifest := filepath.Join(root, skillsManifest)
	had := map[string]string{}
	if raw, err := os.ReadFile(manifest); err == nil {
		_ = json.Unmarshal(raw, &had)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(skills) == 0 && len(had) == 0 {
		return nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	wrote := map[string]string{}
	for _, ref := range skills {
		// The name comes over the wire and becomes a path.
		if !protocol.ValidSkillName(ref.Name) {
			continue
		}
		dir := filepath.Join(root, ref.Name)
		old, ours := had[ref.Name]
		if ours && old == ref.Version && exists(filepath.Join(dir, protocol.SkillFile)) {
			wrote[ref.Name] = old
			continue
		}
		if !ours && exists(dir) {
			r.log.Warn("skills: a skill of the same name is already there; keeping it", "skill", ref.Name, "dir", dir)
			continue
		}
		s, err := r.skill(ctx, ref)
		if err == nil {
			err = writeSkill(root, s)
		}
		if err != nil {
			r.log.Warn("skills: could not write a skill", "skill", ref.Name, "error", err)
			// The old copy stays, and is tried again next time.
			if ours {
				wrote[ref.Name] = old
			}
			continue
		}
		wrote[ref.Name] = ref.Version
	}
	for name := range had {
		if _, keep := wrote[name]; !keep && protocol.ValidSkillName(name) {
			if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
				r.log.Warn("skills: could not remove a skill", "skill", name, "error", err)
				wrote[name] = had[name]
			}
		}
	}
	raw, _ := json.Marshal(wrote)
	return os.WriteFile(manifest, raw, 0o644)
}

// writeSkill writes s into a folder beside its own and then swaps them, so a
// coding agent reading skills never sees half of one.
func writeSkill(root string, s protocol.Skill) error {
	tmp, err := os.MkdirTemp(root, ".keera-"+s.Name+"-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := os.WriteFile(filepath.Join(tmp, protocol.SkillFile), []byte(s.SkillMD()), 0o644); err != nil {
		return err
	}
	for p, content := range s.Files {
		if !protocol.ValidSkillPath(p) {
			continue
		}
		path := filepath.Join(tmp, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		// Scripts are meant to be run.
		mode := os.FileMode(0o644)
		if strings.HasPrefix(content, "#!") {
			mode = 0o755
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			return err
		}
	}
	// MkdirTemp makes it 0700; the coding agent may run as another user.
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	dir := filepath.Join(root, s.Name)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
