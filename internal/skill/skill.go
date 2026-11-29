// Package skill reads and writes skills in the Agent Skills format
// (agentskills.io): a SKILL.md with front matter, alone or in a zip with the
// files it refers to. Only text files are kept: agents read them as text.
package skill

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bespinian/keera-agents/internal/protocol"
)

// Limits on a skill. A body or a file must fit in one tool result, as an
// agent reads it with one call.
const (
	MaxBody  = 48 << 10
	MaxFile  = 60 << 10
	MaxFiles = 50
	// MaxTotal bounds the body and the files together.
	MaxTotal = 1 << 20
)

// Skill is a skill as people write it.
type Skill struct {
	Name        string
	Description string
	Body        string
	Files       map[string]string
}

// Check reports what is wrong with s, in words for the person.
func (s Skill) Check() error {
	switch {
	case s.Name == "":
		return errors.New("give the skill a name")
	case !protocol.ValidSkillName(s.Name):
		return fmt.Errorf("a skill's name is up to %d lowercase letters, digits and hyphens, such as "+
			"write-offers; %q is not", protocol.MaxSkillName, s.Name)
	case strings.TrimSpace(s.Description) == "":
		return errors.New("describe what the skill does and when to use it: agents choose skills by it")
	case utf8.RuneCountInString(s.Description) > protocol.MaxSkillDescription:
		return fmt.Errorf("the description is longer than %d characters", protocol.MaxSkillDescription)
	case strings.TrimSpace(s.Body) == "":
		return errors.New("write the skill's instructions")
	case len(s.Body) > MaxBody:
		return fmt.Errorf("the instructions are longer than %d KiB; move details into files", MaxBody>>10)
	case len(s.Files) > MaxFiles:
		return fmt.Errorf("a skill has at most %d files", MaxFiles)
	}
	total := len(s.Body)
	for _, p := range slices.Sorted(maps.Keys(s.Files)) {
		if err := checkFile(p, []byte(s.Files[p])); err != nil {
			return err
		}
		total += len(s.Files[p])
	}
	if total > MaxTotal {
		return fmt.Errorf("the skill is larger than %d KiB in all", MaxTotal>>10)
	}
	return nil
}

func checkFile(p string, content []byte) error {
	switch {
	case !protocol.ValidSkillPath(p):
		return fmt.Errorf("%q cannot name a file in a skill: use a relative path such as references/prices.md", p)
	case len(content) > MaxFile:
		return fmt.Errorf("%s is larger than %d KiB", p, MaxFile>>10)
	case !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0:
		return fmt.Errorf("%s is not a text file; a skill holds only text files", p)
	}
	return nil
}

// Parse reads a SKILL.md: its front matter's name and description, and the
// rest as the body. Other fields of the front matter are left out.
func Parse(raw string) (Skill, error) {
	raw = strings.TrimPrefix(raw, "\ufeff")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	rest, ok := strings.CutPrefix(raw, "---\n")
	if !ok {
		return Skill{}, errors.New("SKILL.md must start with front matter: a line ---, its name and description, " +
			"and another line ---")
	}
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		front, ok = strings.CutSuffix(rest, "\n---")
		if !ok {
			return Skill{}, errors.New("the front matter of SKILL.md has no closing line ---")
		}
		body = ""
	}
	fields := frontMatter(front)
	return Skill{
		Name:        strings.TrimSpace(fields["name"]),
		Description: strings.TrimSpace(fields["description"]),
		Body:        strings.TrimSpace(body),
	}, nil
}

// frontMatter reads the top-level fields of YAML front matter whose values
// are strings: plain, quoted, or a block (| or >). Nested fields, such as
// metadata's, are skipped. It is enough for SKILL.md, without a YAML parser.
func frontMatter(front string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(front, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		// The lines indented under it belong to it.
		var more []string
		for i+1 < len(lines) && (lines[i+1] == "" || lines[i+1][0] == ' ' || lines[i+1][0] == '\t') {
			i++
			more = append(more, lines[i])
		}
		out[key] = scalar(value, more)
	}
	return out
}

func scalar(value string, more []string) string {
	switch {
	case strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">"):
		var kept []string
		for _, l := range more {
			kept = append(kept, strings.TrimSpace(l))
		}
		if value[0] == '|' {
			return strings.Join(kept, "\n")
		}
		// Folded: lines join with spaces, and an empty line is a break.
		var b strings.Builder
		for i, l := range kept {
			switch {
			case l == "":
				b.WriteString("\n")
			case i > 0 && kept[i-1] != "":
				b.WriteString(" " + l)
			default:
				b.WriteString(l)
			}
		}
		return b.String()
	case strings.HasPrefix(value, `"`):
		full := strings.Join(append([]string{value}, trimAll(more)...), " ")
		var s string
		if json.Unmarshal([]byte(full), &s) == nil {
			return s
		}
		return strings.Trim(full, `"`)
	case strings.HasPrefix(value, "'"):
		full := strings.Join(append([]string{value}, trimAll(more)...), " ")
		full = strings.TrimSuffix(strings.TrimPrefix(full, "'"), "'")
		return strings.ReplaceAll(full, "''", "'")
	}
	// A plain value may go on over indented lines.
	return strings.TrimSpace(strings.Join(append([]string{value}, trimAll(more)...), " "))
}

func trimAll(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// maxEntries bounds the entries of a zip read, files and folders alike.
const maxEntries = 500

// Read reads an upload: a SKILL.md, or a zip of a skill's folder with its
// SKILL.md at the top or in one folder.
func Read(raw []byte) (Skill, error) {
	if !bytes.HasPrefix(raw, []byte("PK")) {
		if !utf8.Valid(raw) {
			return Skill{}, errors.New("upload a SKILL.md, or a zip of a skill's folder")
		}
		return Parse(string(raw))
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return Skill{}, errors.New("the zip cannot be read: " + err.Error())
	}
	if len(zr.File) > maxEntries {
		return Skill{}, fmt.Errorf("the zip holds more than %d entries", maxEntries)
	}
	// The folder holding SKILL.md is the skill; what lies outside it, such
	// as macOS's __MACOSX, is left out.
	base := ""
	found := false
	for _, f := range zr.File {
		dir, file := path.Split(f.Name)
		if file != protocol.SkillFile || strings.Count(dir, "/") > 1 || ignored(f.Name) {
			continue
		}
		if found {
			return Skill{}, errors.New("the zip holds more than one SKILL.md; upload one skill at a time")
		}
		base, found = dir, true
	}
	if !found {
		return Skill{}, errors.New("the zip holds no SKILL.md, at its top or in one folder")
	}
	var s Skill
	files := map[string]string{}
	total := 0
	for _, f := range zr.File {
		name, ok := strings.CutPrefix(f.Name, base)
		if !ok || name == "" || f.FileInfo().IsDir() || ignored(f.Name) {
			continue
		}
		// Read one byte past the limit, so a file that claims less than it
		// holds is caught too.
		limit := MaxFile
		if name == protocol.SkillFile {
			limit = MaxBody + 4<<10
		}
		content, err := readZipped(f, limit)
		if err != nil {
			return Skill{}, err
		}
		if total += len(content); total > MaxTotal {
			return Skill{}, fmt.Errorf("the skill is larger than %d KiB in all", MaxTotal>>10)
		}
		if name == protocol.SkillFile {
			if s, err = Parse(string(content)); err != nil {
				return Skill{}, err
			}
			continue
		}
		if err := checkFile(name, content); err != nil {
			return Skill{}, err
		}
		files[name] = string(content)
	}
	s.Files = files
	return s, nil
}

// ignored is what an archiver adds that is not the skill's.
func ignored(name string) bool {
	return strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store"
}

func readZipped(f *zip.File, limit int) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	content, err := io.ReadAll(io.LimitReader(rc, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", f.Name, err)
	}
	if len(content) > limit {
		return nil, fmt.Errorf("%s is larger than %d KiB", f.Name, limit>>10)
	}
	return content, nil
}

// Zip writes s as a zip of its folder, which Read, pi, Cline and Claude
// read.
func Zip(s Skill) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name, content string) error {
		w, err := zw.Create(s.Name + "/" + name)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, content)
		return err
	}
	md := protocol.Skill{SkillRef: protocol.SkillRef{Name: s.Name, Description: s.Description}, Body: s.Body}
	if err := write(protocol.SkillFile, md.SkillMD()); err != nil {
		return nil, err
	}
	for _, p := range slices.Sorted(maps.Keys(s.Files)) {
		if err := write(p, s.Files[p]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
