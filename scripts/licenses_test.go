package scripts

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// allowedLicenses may ship in the programs of Knoll. Any other license (GPL, AGPL, SSPL, unknown) needs a decision first.
var allowedLicenses = map[string]bool{
	"Apache-2.0": true, "MIT": true, "BSD-2-Clause": true, "BSD-3-Clause": true, "ISC": true,
	"MPL-2.0": true, "Unlicense": true, "0BSD": true, "Zlib": true, "CC0-1.0": true, "BlueOak-1.0.0": true,
}

// component is one entry of THIRD_PARTY_LICENSES.
type component struct {
	kind, name, version, license string
	notice                       bool // it has a NOTICE file
}

func readComponents(t *testing.T) []component {
	t.Helper()
	b, err := os.ReadFile("../THIRD_PARTY_LICENSES")
	if err != nil {
		t.Fatal(err)
	}
	var out []component
	for i, e := range strings.Split(string(b), strings.Repeat("=", 80)+"\n")[1:] {
		lines := strings.Split(e, "\n")
		kind, rest, ok := strings.Cut(lines[0], ": ")
		lic, ok2 := strings.CutPrefix(lines[1], "License: ")
		if !ok || !ok2 {
			t.Fatalf("entry %d of THIRD_PARTY_LICENSES has no kind or license:\n%s", i+1, strings.Join(lines[:2], "\n"))
		}
		c := component{kind: kind, license: lic}
		c.name, c.version, _ = strings.Cut(rest, " ")
		for j := 1; j < len(lines); j++ {
			if lines[j-1] == strings.Repeat("-", 80) && strings.HasPrefix(strings.ToUpper(lines[j]), "NOTICE") {
				c.notice = true
			}
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		t.Fatal("THIRD_PARTY_LICENSES has no entries")
	}
	return out
}

// licenseAllowed reports whether an SPDX license, or one choice of an "A OR B" expression, is allowed.
func licenseAllowed(lic string) bool {
	for alt := range strings.SplitSeq(strings.Trim(lic, "()"), " OR ") {
		if allowedLicenses[strings.TrimSpace(alt)] {
			return true
		}
	}
	return false
}

// TestThirdPartyLicensesAllowed: every component of THIRD_PARTY_LICENSES has a known license that
// Knoll may ship, and NOTICE has the NOTICE file of each component that has one.
func TestThirdPartyLicensesAllowed(t *testing.T) {
	notice, err := os.ReadFile("../NOTICE")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range readComponents(t) {
		if !licenseAllowed(c.license) {
			t.Errorf("%s %s %s: license %q is unknown or not allowed (see allowedLicenses in scripts/licenses_test.go)",
				c.kind, c.name, c.version, c.license)
		}
		if c.notice && !bytes.Contains(notice, []byte("--- "+c.name+" "+c.version+" ---\n")) {
			t.Errorf("%s %s %s has a NOTICE file that NOTICE does not have: run scripts/third-party-licenses.sh", c.kind, c.name, c.version)
		}
	}
	for _, lic := range []string{"AGPL-3.0-only", "GPL-3.0-or-later", "SSPL-1.0", "see the text", "(LGPL-2.1 OR SSPL-1.0)"} {
		if licenseAllowed(lic) {
			t.Errorf("license %q must not be allowed", lic)
		}
	}
	if !licenseAllowed("(MIT OR GPL-3.0-or-later)") {
		t.Error(`"(MIT OR GPL-3.0-or-later)" gives the choice of MIT: it must be allowed`)
	}
}

// listed returns the "name version" of the components of one kind.
func listed(t *testing.T, kind string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, c := range readComponents(t) {
		if c.kind == kind {
			out[c.name+" "+c.version] = true
		}
	}
	return out
}

// compareSets fails for each module that the programs use and THIRD_PARTY_LICENSES does not list,
// and for each listed module that they no longer use.
func compareSets(t *testing.T, kind string, used, have map[string]bool) {
	t.Helper()
	for _, m := range slices.Sorted(maps.Keys(used)) {
		if !have[m] {
			t.Errorf("%s %s is in the programs but not in THIRD_PARTY_LICENSES: run scripts/third-party-licenses.sh", kind, m)
		}
	}
	for _, m := range slices.Sorted(maps.Keys(have)) {
		if !used[m] {
			t.Errorf("%s %s is in THIRD_PARTY_LICENSES but no longer in the programs: run scripts/third-party-licenses.sh", kind, m)
		}
	}
}

// TestThirdPartyLicensesGoModules: THIRD_PARTY_LICENSES lists exactly the Go modules that the release
// builds link, with their versions. The build targets come from scripts/third-party-licenses.sh.
func TestThirdPartyLicensesGoModules(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	script, err := os.ReadFile("third-party-licenses.sh")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\ntargets=\((.*?)\n\)`).FindSubmatch(script)
	if block == nil {
		t.Fatal("no targets=( ... ) in third-party-licenses.sh")
	}
	targets := regexp.MustCompile(`"([^"]*)"`).FindAllSubmatch(block[1], -1)
	if len(targets) == 0 {
		t.Fatal("no targets in third-party-licenses.sh")
	}
	main, err := exec.Command("go", "list", "-m").Output()
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, m := range targets {
		f := strings.Fields(string(m[1]))
		tags, pkg := "", "./cmd/knoll"
		if len(f) == 4 {
			tags, pkg = f[3], "./desktop"
		}
		cmd := exec.Command("go", "list", "-deps", "-tags", tags,
			"-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}", pkg)
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), "CGO_ENABLED="+f[0], "GOOS="+f[1], "GOARCH="+f[2], "GOFLAGS=-mod=mod")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %q: %v", m[1], err)
		}
		for l := range strings.Lines(string(out)) {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, strings.TrimSpace(string(main))+" ") {
				used[l] = true
			}
		}
	}
	compareSets(t, "Go module", used, listed(t, "Go module"))
}

// bunLock is the part of ui/bun.lock that the bundle needs: the dependencies of the app, and for each
// package its "name@version" and dependencies.
type bunLock struct {
	Workspaces map[string]struct {
		Dependencies map[string]string `json:"dependencies"`
	} `json:"workspaces"`
	Packages map[string][]json.RawMessage `json:"packages"`
}

// TestThirdPartyLicensesNpm: THIRD_PARTY_LICENSES lists exactly the npm packages of the UI bundle in ui/bun.lock,
// chosen as scripts/third-party-licenses.sh does.
func TestThirdPartyLicensesNpm(t *testing.T) {
	b, err := os.ReadFile("../ui/bun.lock")
	if err != nil {
		t.Fatal(err)
	}
	// bun.lock is JSON with trailing commas.
	b = regexp.MustCompile(`,(\s*[}\]])`).ReplaceAll(b, []byte("$1"))
	var lock bunLock
	if err := json.Unmarshal(b, &lock); err != nil {
		t.Fatalf("ui/bun.lock: %v", err)
	}
	type info struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	used := map[string]bool{}
	seen := map[string]bool{}
	// resolve finds the lock key of dep for parent: bun nests a package under its parent when the parent needs another version.
	resolve := func(parent, dep string) string {
		for p := parent; ; {
			if p != "" {
				if _, ok := lock.Packages[p+"/"+dep]; ok {
					return p + "/" + dep
				}
			}
			if p == "" {
				break
			}
			i := strings.LastIndex(p, "/")
			if i > 0 && strings.HasPrefix(p[strings.LastIndex(p[:i], "/")+1:], "@") {
				i = strings.LastIndex(p[:i], "/") // a scoped name has two parts
			}
			if i < 0 {
				p = ""
			} else {
				p = p[:i]
			}
		}
		return dep
	}
	var visit func(key string, deep bool)
	visit = func(key string, deep bool) {
		if seen[key] {
			return
		}
		seen[key] = true
		pkg, ok := lock.Packages[key]
		if !ok || len(pkg) == 0 {
			t.Fatalf("ui/bun.lock has no package %q", key)
		}
		var id string
		if err := json.Unmarshal(pkg[0], &id); err != nil {
			t.Fatalf("ui/bun.lock %s: %v", key, err)
		}
		at := strings.LastIndex(id, "@")
		used[id[:at]+" "+id[at+1:]] = true
		if !deep || len(pkg) < 3 {
			return
		}
		var meta info
		if err := json.Unmarshal(pkg[2], &meta); err != nil {
			t.Fatalf("ui/bun.lock %s: %v", key, err)
		}
		for _, d := range slices.Sorted(maps.Keys(meta.Dependencies)) {
			visit(resolve(key, d), true)
		}
	}
	app, ok := lock.Workspaces[""]
	if !ok || len(app.Dependencies) == 0 {
		t.Fatal("ui/bun.lock has no dependencies of the app")
	}
	for _, d := range slices.Sorted(maps.Keys(app.Dependencies)) {
		visit(resolve("", d), true)
	}
	for _, d := range []string{"vite", "rolldown"} {
		visit(resolve("", d), false)
	}
	compareSets(t, "npm package", used, listed(t, "npm package"))
}

// TestImageSourcesScriptCopies: each image build context has the same knoll-sources script.
func TestImageSourcesScriptCopies(t *testing.T) {
	want, err := os.ReadFile("../images/shell/knoll-sources")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../images/desktop/knoll-sources", "../deploy/docker/knoll-sources", "../deploy/dind/knoll-sources"} {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is not the same as images/shell/knoll-sources: copy it", p)
		}
	}
}
