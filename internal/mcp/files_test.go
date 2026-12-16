package mcp_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func lastFSCall(t *testing.T, hub *apiclienttest.Hub) apiclienttest.FSCall {
	t.Helper()
	calls := hub.FSCalls()
	if len(calls) == 0 {
		t.Fatal("no file calls")
	}
	return calls[len(calls)-1]
}

func toolError(res *sdk.CallToolResult) string {
	if !res.IsError {
		return ""
	}
	return text(res)
}

func TestFileTools(t *testing.T) {
	hub, cs, ctx := setup(t)
	const id = "aaaaaaaaaaaa"
	hub.SetFile("n1", id, "/home/knoll/a.txt", []byte("hello"))
	hub.SetFile("n1", id, "/home/knoll/.rc", nil)
	hub.SetLink("n1", id, "/home/knoll/ln", "a.txt")
	hub.SetDir("n1", id, "/home/knoll/docs")

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	for _, want := range []string{"list_files", "stat_file", "make_dir", "move_path", "delete_path"} {
		if !slices.Contains(names, want) {
			t.Errorf("missing tool %s", want)
		}
	}

	res := call(t, ctx, cs, "list_files", map[string]any{"den": "desk"})
	out := text(res)
	if res.IsError || !strings.HasPrefix(out, "/home/knoll: 3 entries\n") || !strings.Contains(out, "dir 0755 4096") || !strings.Contains(out, " docs/\n") ||
		!strings.Contains(out, "file 0644 5 ") || !strings.Contains(out, " ln -> a.txt\n") || strings.Contains(out, ".rc") {
		t.Fatalf("list_files: %s", out)
	}
	res = call(t, ctx, cs, "list_files", map[string]any{"den": "desk", "path": "/home/knoll", "hidden": true, "json": true})
	var list model.FileList
	if err := json.Unmarshal([]byte(text(res)), &list); err != nil || len(list.Entries) != 4 {
		t.Fatalf("list_files json: %v %s", err, text(res))
	}
	if res = call(t, ctx, cs, "list_files", map[string]any{"den": "desk", "path": "home"}); !strings.Contains(toolError(res), "not absolute") {
		t.Fatalf("relative path: %s", text(res))
	}

	res = call(t, ctx, cs, "stat_file", map[string]any{"den": "desk", "path": "/home/knoll/ln"})
	var st model.FileStat
	if err := json.Unmarshal([]byte(text(res)), &st); err != nil || st.Type != model.FileTypeLink || st.LinkTarget != "a.txt" || st.LinkType != model.FileTypeFile {
		t.Fatalf("stat_file: %v %s", err, text(res))
	}

	if res = call(t, ctx, cs, "make_dir", map[string]any{"den": "desk", "path": "/tmp/new/deep"}); res.IsError || !strings.Contains(text(res), "Made folder /tmp/new/deep") {
		t.Fatalf("make_dir: %s", text(res))
	}
	if res = call(t, ctx, cs, "make_dir", map[string]any{"den": "desk", "path": "/tmp/new/deep"}); !strings.Contains(toolError(res), "exists") {
		t.Fatalf("make_dir twice: %s", text(res))
	}

	if res = call(t, ctx, cs, "move_path", map[string]any{"den": "desk", "from": "/home/knoll/a.txt", "to": "/tmp/new/a.txt"}); res.IsError {
		t.Fatalf("move_path: %s", text(res))
	}
	if got, ok := hub.File("n1", id, "/tmp/new/a.txt"); !ok || string(got) != "hello" {
		t.Fatal("move_path did not move")
	}
	hub.SetFile("n1", id, "/tmp/b", []byte("b"))
	res = call(t, ctx, cs, "move_path", map[string]any{"den": "desk", "from": "/tmp/b", "to": "/tmp/new/a.txt"})
	if e := toolError(res); !strings.Contains(e, "exists") || !strings.Contains(e, "overwrite") {
		t.Fatalf("move_path onto a file: %s", text(res))
	}
	if res = call(t, ctx, cs, "move_path", map[string]any{"den": "desk", "from": "/tmp/b", "to": "/tmp/new/a.txt", "overwrite": true}); res.IsError {
		t.Fatalf("move_path overwrite: %s", text(res))
	}

	res = call(t, ctx, cs, "delete_path", map[string]any{"den": "desk", "paths": []string{"/tmp/new"}})
	if e := toolError(res); !strings.Contains(e, "recursive") {
		t.Fatalf("delete_path of a full folder: %s", text(res))
	}
	if res = call(t, ctx, cs, "delete_path", map[string]any{"den": "desk", "paths": []string{"/tmp/new", "/home/knoll/ln"}, "recursive": true}); res.IsError {
		t.Fatalf("delete_path: %s", text(res))
	}
	if call := lastFSCall(t, hub); call.Body != `{"paths":["/tmp/new","/home/knoll/ln"],"recursive":true}` {
		t.Fatalf("delete body %s", call.Body)
	}
	if _, ok := hub.Stat("n1", id, "/tmp/new"); ok {
		t.Fatal("delete_path left the folder")
	}
}

func TestFileToolsAsRoot(t *testing.T) {
	hub, cs, ctx := setup(t)
	const id = "aaaaaaaaaaaa"
	hub.SetFile("n1", id, "/root/key", []byte("secret"))
	hub.SetRootOnly("n1", id, "/root")

	res := call(t, ctx, cs, "list_files", map[string]any{"den": "desk", "path": "/root"})
	if e := toolError(res); !strings.Contains(e, "as_root") || strings.Contains(e, "team") {
		t.Fatalf("permission hint: %s", text(res))
	}
	if res = call(t, ctx, cs, "list_files", map[string]any{"den": "desk", "path": "/root", "as_root": true}); res.IsError || !strings.Contains(text(res), " key\n") {
		t.Fatalf("list_files as root: %s", text(res))
	}
	if q := lastFSCall(t, hub).Query; q.Get("as") != "root" {
		t.Fatalf("as_root query %v", q)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"stat_file", map[string]any{"path": "/root/key"}},
		{"make_dir", map[string]any{"path": "/root/d"}},
		{"move_path", map[string]any{"from": "/root/d", "to": "/root/e"}},
		{"delete_path", map[string]any{"paths": []string{"/root/e"}}},
		{"write_file", map[string]any{"path": "/root/w", "content": "hi"}},
		{"read_file", map[string]any{"path": "/root/w"}},
	} {
		tc.args["den"] = "desk"
		if res := call(t, ctx, cs, tc.tool, tc.args); !res.IsError {
			t.Fatalf("%s without as_root must fail: %s", tc.tool, text(res))
		}
		tc.args["as_root"] = true
		if res := call(t, ctx, cs, tc.tool, tc.args); res.IsError {
			t.Fatalf("%s as root: %s", tc.tool, text(res))
		}
		if q := lastFSCall(t, hub).Query; q.Get("as") != "root" {
			t.Fatalf("%s as_root query %v", tc.tool, q)
		}
	}
	if res = call(t, ctx, cs, "read_file", map[string]any{"den": "desk", "path": "/root/w", "as_root": true}); text(res) != "hi" {
		t.Fatalf("read_file as root: %s", text(res))
	}
}
