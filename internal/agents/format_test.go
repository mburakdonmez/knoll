package agents

import (
	"strings"
	"testing"
)

var testEntry = entry{{"type", "stdio"}, {"command", `/opt/knoll "x"\bin/knoll`}, {"args", []string{"mcp"}}}

func roundTrip(t *testing.T, f format, src string, keys []string) string {
	t.Helper()
	out, err := f.set([]byte(src), keys, ServerName, testEntry)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := checkEdit(f, []byte(src), out, keys, ServerName, testEntry); err != nil {
		t.Fatalf("check set: %v\n%s", err, out)
	}
	again, err := f.set(out, keys, ServerName, testEntry)
	if err != nil || string(again) != string(out) {
		t.Fatalf("second set changed the file (%v):\n%s\n---\n%s", err, out, again)
	}
	back, err := f.remove(out, keys, ServerName)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := checkEdit(f, out, back, keys, ServerName, nil); err != nil {
		t.Fatalf("check remove: %v\n%s", err, back)
	}
	return string(out) + "\n=====\n" + string(back)
}

func TestJSONCKeepsBytes(t *testing.T) {
	cases := map[string]struct{ src, wantSet string }{
		"existing servers": {
			src: "{\n  // my servers\n  \"mcpServers\": {\n    \"other\": { \"command\": \"x\" } // keep\n  },\n  \"theme\": \"dark\",\n}\n",
			wantSet: "{\n  // my servers\n  \"mcpServers\": {\n    \"other\": { \"command\": \"x\" },\n    \"knoll\": {\n" +
				"      \"type\": \"stdio\",\n      \"command\": \"/opt/knoll \\\"x\\\"\\\\bin/knoll\",\n      \"args\": [\n        \"mcp\"\n      ]\n    } // keep\n  },\n  \"theme\": \"dark\",\n}\n",
		},
		"tabs, no parent": {
			src: "{\n\t\"a\": 1\n}",
		},
		"empty file":   {src: ""},
		"empty object": {src: "{}\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := roundTrip(t, jsonFormat{}, c.src, []string{"mcpServers"})
			set, back, _ := strings.Cut(got, "\n=====\n")
			if c.wantSet != "" && set != c.wantSet {
				t.Errorf("set:\n%s\nwant:\n%s", set, c.wantSet)
			}
			if name == "existing servers" && back != c.src {
				t.Errorf("remove did not restore the file:\n%s", back)
			}
			if name == "tabs, no parent" && !strings.Contains(set, "\n\t\"mcpServers\": {\n\t\t\"knoll\": {\n\t\t\t\"type\"") {
				t.Errorf("tab indent not kept:\n%s", set)
			}
		})
	}
}

func TestJSONCRemoveMiddleKeepsComments(t *testing.T) {
	src := "{\"s\": {\n  \"knoll\": {\"command\": \"w\"},\n  // about b\n  \"b\": 2\n}}"
	out, err := jsonFormat{}.remove([]byte(src), []string{"s"}, ServerName)
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\"s\": {\n  // about b\n  \"b\": 2\n}}"; string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

func TestDottedKey(t *testing.T) {
	src := "{\n  \"amp.mcpServers\": {}\n}\n"
	out, err := jsonFormat{}.set([]byte(src), []string{"amp.mcpServers"}, ServerName, testEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "\"amp.mcpServers\": {\n    \"knoll\": {") {
		t.Errorf("got\n%s", out)
	}
}

func TestBadFilesAreRefused(t *testing.T) {
	for name, c := range map[string]struct {
		f   format
		src string
	}{
		"json":      {jsonFormat{}, "{\"mcpServers\": {,}"},
		"json list": {jsonFormat{}, "[1]"},
		"not obj":   {jsonFormat{}, "{\"mcpServers\": 3}"},
		"toml":      {tomlFormat{}, "[mcp_servers\nx="},
		"yaml":      {yamlFormat{}, "extensions: [\n"},
	} {
		keys := []string{"mcpServers"}
		if _, ok := c.f.(jsonFormat); !ok {
			keys = []string{"extensions"}
		}
		if _, err := c.f.set([]byte(c.src), keys, ServerName, testEntry); err == nil {
			t.Errorf("%s: set accepted a bad file", name)
		}
	}
}

func TestTOML(t *testing.T) {
	src := "model = \"o3\"\n\n[mcp_servers.other]\ncommand = \"x\"\n\n# profiles\n[profiles.a]\nmodel = \"b\"\n"
	got := roundTrip(t, tomlFormat{}, src, []string{"mcp_servers"})
	set, back, _ := strings.Cut(got, "\n=====\n")
	if back != src {
		t.Errorf("remove did not restore the file:\n%q", back)
	}
	if !strings.HasSuffix(set, "\n[mcp_servers.knoll]\ntype = \"stdio\"\ncommand = \"/opt/knoll \\\"x\\\"\\\\bin/knoll\"\nargs = [\"mcp\"]\n") {
		t.Errorf("set:\n%s", set)
	}

	// Replace in place, with a sub-table, before another table and its comment.
	src = "[mcp_servers.knoll]\ncommand = \"old\"\n[mcp_servers.knoll.env]\nA = \"1\"\n\n# next\n[x]\ny = 1\n"
	out, err := tomlFormat{}.set([]byte(src), []string{"mcp_servers"}, ServerName, testEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(out), "args = [\"mcp\"]\n\n# next\n[x]\ny = 1\n") || strings.Contains(string(out), "old") {
		t.Errorf("replace:\n%s", out)
	}

	// An inline definition is refused.
	if _, err := (tomlFormat{}).set([]byte("mcp_servers = { knoll = { command = \"x\" } }\n"), []string{"mcp_servers"}, ServerName, testEntry); err == nil {
		t.Error("inline table accepted")
	}
}

func TestYAML(t *testing.T) {
	src := "GOOSE_MODEL: gpt\nextensions:\n  developer:\n    enabled: true\n    type: builtin\n# tail\nother: 1\n"
	got := roundTrip(t, yamlFormat{}, src, []string{"extensions"})
	set, back, _ := strings.Cut(got, "\n=====\n")
	if back != src {
		t.Errorf("remove did not restore the file:\n%s", back)
	}
	if !strings.Contains(set, "    type: builtin\n  knoll:\n    type: \"stdio\"\n") {
		t.Errorf("set:\n%s", set)
	}
	for _, src := range []string{"", "a: 1\n", "extensions: {}\n", "extensions:\nb: 2\n"} {
		roundTrip(t, yamlFormat{}, src, []string{"extensions"})
	}
}
