package protocol

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"regexp"
	"strings"
)

// A skill is know-how an agent reads when a task needs it, in the Agent
// Skills format (agentskills.io): a folder named after the skill, with a
// SKILL.md and the files it refers to. Pi and Cline read the same folders.

// SkillFile is the file that holds a skill's instructions.
const SkillFile = "SKILL.md"

// SkillRef is a skill as an agent's prompt lists it: what it is and when to
// use it.
type SkillRef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Version changes with every edit, so a runtime knows when the copy it
	// fetched is stale.
	Version string `json:"version"`
}

// Skill is a skill whole.
type Skill struct {
	SkillRef
	// Body is SKILL.md without its front matter.
	Body string `json:"body"`
	// Files are its other files, by path in its folder, such as
	// references/prices.md.
	Files map[string]string `json:"files,omitempty"`
}

// MaxSkillName and MaxSkillDescription are the format's own limits.
const (
	MaxSkillName        = 64
	MaxSkillDescription = 1024
)

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidSkillName reports whether name is lowercase letters, digits and single
// hyphens, as the format asks. It names a folder, so this also keeps it from
// reaching outside one.
func ValidSkillName(name string) bool {
	return len(name) <= MaxSkillName && skillName.MatchString(name)
}

// ValidSkillPath reports whether p may name a file in a skill's folder:
// relative, inside it, and not SKILL.md itself.
func ValidSkillPath(p string) bool {
	if len(p) > 255 || !fs.ValidPath(p) || p == "." || p == SkillFile || strings.ContainsAny(p, "\\:") {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// SkillMD is the skill's SKILL.md: front matter with its name and
// description, then its body.
func (s Skill) SkillMD() string {
	var b strings.Builder
	b.WriteString("---\nname: " + s.Name + "\ndescription: " + yamlString(s.Description) + "\n---\n\n")
	b.WriteString(strings.TrimSpace(s.Body) + "\n")
	return b.String()
}

// yamlString quotes s for YAML. A JSON string is a valid YAML one, and keeps
// a description with a colon or a line break from breaking the front matter.
func yamlString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}
