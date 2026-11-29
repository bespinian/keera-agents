package skill

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func TestParseReadsTheFrontMatter(t *testing.T) {
	for name, tc := range map[string]struct {
		raw, desc string
	}{
		"plain": {"---\nname: write-offers\ndescription: Write offers.\n---\n\n# Offers\n", "Write offers."},
		"double quoted": {
			"---\nname: write-offers\ndescription: \"Write offers: in CHF.\"\n---\n# Offers\n",
			"Write offers: in CHF.",
		},
		"single quoted": {"---\nname: write-offers\ndescription: 'It''s for offers.'\n---\n# Offers\n", "It's for offers."},
		"folded": {
			"---\nname: write-offers\ndescription: >\n  Write offers\n  for customers.\nlicense: MIT\n---\n# Offers\n",
			"Write offers for customers.",
		},
		"literal": {"---\nname: write-offers\ndescription: |\n  One.\n  Two.\n---\n# Offers\n", "One.\nTwo."},
		"plain over lines": {
			"---\nname: write-offers\ndescription: Write offers\n  for customers.\n---\n# Offers\n",
			"Write offers for customers.",
		},
		"nested fields skipped": {
			"---\nname: write-offers\nmetadata:\n  author: someone\n  description: not this\ndescription: Write offers.\n---\n# Offers\n",
			"Write offers.",
		},
		"windows line ends": {"\ufeff---\r\nname: write-offers\r\ndescription: Write offers.\r\n---\r\n# Offers\r\n", "Write offers."},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Parse(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if s.Name != "write-offers" || s.Description != tc.desc || s.Body != "# Offers" {
				t.Fatalf("got %+v", s)
			}
		})
	}
}

func TestParseRefusesAFileWithoutFrontMatter(t *testing.T) {
	for _, raw := range []string{"# Offers\n", "---\nname: x\n"} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("%q: want an error", raw)
		}
	}
}

func TestCheck(t *testing.T) {
	good := Skill{Name: "write-offers", Description: "Write offers.", Body: "# Offers"}
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Skill){
		"no name":        func(s *Skill) { s.Name = "" },
		"capitals":       func(s *Skill) { s.Name = "Write" },
		"double hyphen":  func(s *Skill) { s.Name = "write--offers" },
		"path":           func(s *Skill) { s.Name = "../x" },
		"no description": func(s *Skill) { s.Description = " " },
		"no body":        func(s *Skill) { s.Body = "" },
		"long body":      func(s *Skill) { s.Body = strings.Repeat("x", MaxBody+1) },
		"escaping file":  func(s *Skill) { s.Files = map[string]string{"../x.md": "x"} },
		"absolute file":  func(s *Skill) { s.Files = map[string]string{"/x.md": "x"} },
		"second SKILL":   func(s *Skill) { s.Files = map[string]string{"SKILL.md": "x"} },
		"binary file":    func(s *Skill) { s.Files = map[string]string{"x.bin": "a\x00b"} },
	} {
		t.Run(name, func(t *testing.T) {
			s := good
			change(&s)
			if err := s.Check(); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestZipAndReadRoundTrip(t *testing.T) {
	in := Skill{
		Name: "write-offers", Description: "Write offers: in CHF,\nwith \"VAT\".", Body: "# Offers\n\nSee references/prices.md.",
		Files: map[string]string{"references/prices.md": "# Prices\n", "scripts/total.py": "print(1)\n"},
	}
	raw, err := Zip(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	if out.Name != in.Name || out.Description != in.Description || out.Body != in.Body ||
		len(out.Files) != 2 || out.Files["references/prices.md"] != "# Prices\n" {
		t.Fatalf("got %+v", out)
	}
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(content))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const md = "---\nname: write-offers\ndescription: Write offers.\n---\n# Offers\n"

func TestReadTakesSKILLAtTheTopOrInOneFolder(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"top":    {"SKILL.md": md, "references/a.md": "a"},
		"folder": {"write-offers/SKILL.md": md, "write-offers/references/a.md": "a", "__MACOSX/write-offers/._SKILL.md": "x", "other.txt": "outside"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Read(zipOf(t, files))
			if err != nil {
				t.Fatal(err)
			}
			if s.Name != "write-offers" || len(s.Files) != 1 || s.Files["references/a.md"] != "a" {
				t.Fatalf("got %+v", s)
			}
		})
	}
}

func TestReadRefuses(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no SKILL.md":  {"README.md": "x"},
		"two skills":   {"a/SKILL.md": md, "b/SKILL.md": md},
		"too deep":     {"a/b/SKILL.md": md},
		"binary file":  {"SKILL.md": md, "logo.png": "\x89PNG\x00"},
		"a large file": {"SKILL.md": md, "big.md": strings.Repeat("x", MaxFile+1)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Read(zipOf(t, files)); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestReadTakesAPlainSKILL(t *testing.T) {
	s, err := Read([]byte(md))
	if err != nil || s.Name != "write-offers" || s.Body != "# Offers" {
		t.Fatalf("got %+v, %v", s, err)
	}
}
