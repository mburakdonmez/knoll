package main

import (
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestCommandLine(t *testing.T) {
	for _, c := range []struct {
		goos, file, want string
		missing          string
	}{
		{"linux", "dev.den.tar.zst", "dev.den.tar.zst", ""},
		{"linux", "my $(id).zst", `'my $(id).zst'`, ""},
		{"linux", "it's.zst", "FILE", "FILE"}, // sh, fish and PowerShell have no common form for a quote
		{"darwin", "it\u2018s.zst", "FILE", "FILE"},
		{"darwin", "it\u2019s.zst", "FILE", "FILE"},
		{"darwin", "it\u201as.zst", "FILE", "FILE"},
		{"darwin", "it\u201bs.zst", "FILE", "FILE"},
		{"linux", `a\b`, "FILE", "FILE"},
		{"linux", `a\`, "FILE", "FILE"},         // in fish, 'a\' does not end: the next value is outside the quotes
		{"linux", "=ls", "'=ls'", ""},           // zsh reads =ls as the path of ls
		{"linux", `x\'; CMD #`, "FILE", "FILE"}, // fish reads \' as a quote
		{"linux", "a\nb", "", ""},
		{"linux", "a\u200bb", "", ""},
		{"windows", `C:\dens\dev.den.tar.zst`, `C:\dens\dev.den.tar.zst`, ""},
		{"windows", "a&calc&.zst", `"a&calc&.zst"`, ""},
		{"windows", "a';calc;'.zst", `"a';calc;'.zst"`, ""},
		{"windows", "@a.zst", `"@a.zst"`, ""},
		{"windows", `C:\my dens\`, "FILE", "FILE"},
		{"windows", `a".zst`, "FILE", "FILE"},
		{"windows", "a\u201d;calc.zst", "FILE", "FILE"},
		{"windows", "a\u201e;calc.zst", "FILE", "FILE"},
		{"windows", "$(calc).zst", "FILE", "FILE"},
		{"windows", "a`b.zst", "FILE", "FILE"},
		{"windows", "%PATH%.zst", "FILE", "FILE"},
		{"windows", "a!b.zst", "FILE", "FILE"},
		{"windows", "a\u202eb.zst", "", ""},
	} {
		want := "knoll den import " + c.want + " --name dev"
		if c.want == "" {
			want = ""
		}
		got, missing := commandLine(c.goos, "knoll den import", [][2]string{{"", c.file}, {"--home", ""}, {"--name", "dev"}})
		if c.missing != "" {
			c.missing = "\nPut the value from your own command in place of " + c.missing + "."
		}
		if got != want || missing != c.missing {
			t.Errorf("%s %q: %q %q, want %q %q", c.goos, c.file, got, missing, want, c.missing)
		}
	}
	if got, missing := commandLine("windows", "knoll den import", [][2]string{{"--name", "50%"}}); got != "knoll den import --name NAME" || !strings.HasSuffix(missing, " in place of NAME.") {
		t.Fatalf("flag value: %q %q", got, missing)
	}
}

// The commands never show the token, name the flag that a plain http relay needs, and a file name is no flag.
func TestImportNextCommands(t *testing.T) {
	setup := func(t *testing.T, goos string) string {
		t.Helper()
		cli = clientFlags{token: "s3cret", url: "http://ann:hunter2@127.0.0.1:7000", home: "/srv/my knoll"}
		t.Cleanup(func() { cli = clientFlags{} })
		pl := &placer{placeWords: importWords, cmd: denImportCmd(), goos: goos, file: "-dev%.den.tar.zst"}
		pl.AddLinks([]model.NodeLink{{RelayURL: "http://relay.example.com", TeamID: "t1", TeamName: "Acme"}})
		_, err := pl.problem(pl.Teams[0])
		if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("the error shows the token or the password: %v", err)
		}
		return err.Error()
	}
	t.Setenv("KNOLL_PROFILE", "p")
	common := []string{"plain HTTP. Sign in only on a network that you trust.", "the Knoll home of the hub", "Add your --token", "Add the user name and the password to --url"}
	for goos, want := range map[string][]string{
		"linux": {
			"\n  KNOLL_PROFILE= knoll login --relay http://relay.example.com --home '/srv/my knoll' --insecure-relay\n",
			"\n  knoll den import './-dev%.den.tar.zst' --home '/srv/my knoll' --url http://127.0.0.1:7000 --team t1\n",
		},
		"windows": {
			"\n  knoll login --relay http://relay.example.com --home \"/srv/my knoll\" --insecure-relay\n",
			"\n  knoll den import FILE --home \"/srv/my knoll\" --url http://127.0.0.1:7000 --team t1\n",
			"in place of FILE", "unset the environment variable KNOLL_PROFILE",
		},
	} {
		got := setup(t, goos)
		for _, w := range append(want, common...) {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q\nhas no %q", goos, got, w)
			}
		}
	}
	t.Setenv("KNOLL_PROFILE", "")
	if got := setup(t, "linux"); strings.Contains(got, "KNOLL_PROFILE") {
		t.Errorf("no profile is set: %q", got)
	}
}
