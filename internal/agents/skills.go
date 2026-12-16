package agents

import (
	"bufio"
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed skills
var skillsFS embed.FS

// MarkerFile is in every skill folder that Knoll installs. It holds the
// Knoll version of the skill.
const MarkerFile = ".knoll-skill"

// SkillPrefix starts the folder name of every Knoll skill.
const SkillPrefix = "knoll"

// Skill is one embedded skill.
type Skill struct {
	Name        string
	Description string
	Files       map[string][]byte // relative path (slash separated) → content
}

// Skills returns the embedded skills, sorted by name.
func Skills() []Skill {
	dirs, err := fs.ReadDir(skillsFS, "skills")
	if err != nil {
		panic(err)
	}
	var out []Skill
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		s := Skill{Name: d.Name(), Files: map[string][]byte{}}
		root := path.Join("skills", d.Name())
		err := fs.WalkDir(skillsFS, root, func(p string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return err
			}
			b, err := skillsFS.ReadFile(p)
			s.Files[strings.TrimPrefix(p, root+"/")] = b
			return err
		})
		if err != nil {
			panic(err)
		}
		meta := frontMatter(s.Files["SKILL.md"])
		s.Description = meta["description"]
		if meta["name"] != s.Name {
			panic(fmt.Sprintf("skill %s: front matter name %q", s.Name, meta["name"]))
		}
		out = append(out, s)
	}
	return out
}

// frontMatter reads the "key: value" lines between the --- lines at the top.
func frontMatter(b []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	if !sc.Scan() || sc.Text() != "---" {
		return out
	}
	for sc.Scan() {
		l := sc.Text()
		if l == "---" {
			break
		}
		if k, v, ok := strings.Cut(l, ":"); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// installedSkill is a skill folder with the Knoll marker.
type installedSkill struct {
	Name, Dir, Version string
}

// scanSkills lists the folders in dir that have the Knoll marker.
func scanSkills(dir string) []installedSkill {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []installedSkill
	for _, d := range entries {
		if !strings.HasPrefix(d.Name(), SkillPrefix) {
			continue
		}
		p := filepath.Join(dir, d.Name())
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			continue
		}
		v, err := os.ReadFile(filepath.Join(p, MarkerFile))
		if err != nil {
			continue
		}
		out = append(out, installedSkill{Name: d.Name(), Dir: p, Version: strings.TrimSpace(string(v))})
	}
	return out
}

// installSkill writes s into dir/<name> with the marker. A folder of that
// name without the marker is not Knoll's: it stays and the call fails.
func installSkill(dir string, s Skill, version string) error {
	dst := filepath.Join(dir, s.Name)
	if _, err := os.Lstat(dst); err == nil {
		if _, err := os.Stat(filepath.Join(dst, MarkerFile)); err != nil {
			return fmt.Errorf("%s exists and Knoll did not install it: remove or rename it first", dst)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, "."+s.Name+".knoll-tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	names := make([]string, 0, len(s.Files))
	for n := range s.Files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		p := filepath.Join(tmp, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, s.Files[n], 0o644); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, MarkerFile), []byte(version+"\n"), 0o644); err != nil {
		return err
	}
	old := ""
	if _, err := os.Lstat(dst); err == nil {
		old = tmp + ".old"
		if err := os.Rename(dst, old); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		if old != "" {
			_ = os.Rename(old, dst)
		}
		return err
	}
	if old != "" {
		return os.RemoveAll(old)
	}
	return nil
}

// removeSkill deletes a skill folder, but only when it has the marker.
func removeSkill(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, MarkerFile)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.RemoveAll(dir)
}
