package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/agents"
	"github.com/mburakdonmez/knoll/internal/apiclient"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
)

// The skills that Knoll installs into AI agents must name only commands,
// flags and MCP tools that exist.

var (
	inlineCode = regexp.MustCompile("`([^`\n]+)`")
	snakeCase  = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)+$`)
	callRef    = regexp.MustCompile("[Cc]all `([a-z_]+)`")
	jsonTag    = regexp.MustCompile(`json:"([a-z0-9_]+)`)
	constValue = regexp.MustCompile(`= "([a-z0-9_]+)"`)
)

// skillCommand is a knoll command line of a skill. An inline one with no
// arguments may name a command group or a command ("`knoll den exec`").
type skillCommand struct {
	line   string
	inline bool
}

// skillCommands returns the knoll command lines of a skill file: lines in
// code blocks and inline code that start with knoll, also after a pipe.
func skillCommands(md string) []skillCommand {
	var out []skillCommand
	add := func(line string, inline bool) {
		for _, seg := range shellSegments(line) {
			if seg = strings.TrimSpace(seg); strings.HasPrefix(seg, "knoll ") || seg == "knoll" {
				out = append(out, skillCommand{seg, inline})
			}
		}
	}
	inBlock := false
	for _, l := range strings.Split(md, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			inBlock = !inBlock
			continue
		}
		if inBlock {
			add(strings.TrimPrefix(t, "$ "), false)
			continue
		}
		for _, m := range inlineCode.FindAllStringSubmatch(l, -1) {
			add(m[1], true)
		}
	}
	return out
}

// shellSegments splits a line at |, &&, || and ; outside quotes, and drops a # comment.
func shellSegments(line string) []string {
	var out []string
	start, quote := 0, byte(0)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' '):
			return append(out, line[start:i])
		case c == '|' || c == ';' || (c == '&' && i+1 < len(line) && line[i+1] == '&'):
			out = append(out, line[start:i])
			if i+1 < len(line) && (line[i+1] == '|' || line[i+1] == '&') {
				i++
			}
			start = i + 1
		}
	}
	return append(out, line[start:])
}

// shellWords splits a command line like a POSIX shell, without expansion.
func shellWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' || c == '"':
			end := strings.IndexByte(s[i+1:], c)
			if end < 0 {
				return nil, errors.New("unterminated quote")
			}
			cur.WriteString(s[i+1 : i+1+end])
			i += end + 1
			inWord = true
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

func lookupFlag(c *cobra.Command, name string, short bool) *pflag.Flag {
	for _, fs := range []*pflag.FlagSet{c.Flags(), c.InheritedFlags()} {
		var f *pflag.Flag
		if short {
			f = fs.ShorthandLookup(name)
		} else {
			f = fs.Lookup(name)
		}
		if f != nil {
			return f
		}
	}
	return nil
}

// checkCommand resolves line against the command tree: every subcommand and
// flag must exist, and the positional arguments must pass the command's check.
func checkCommand(root *cobra.Command, line string) error {
	words, err := shellWords(line)
	if err != nil {
		return err
	}
	c := root
	var pos []string
	for i := 1; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "--":
			pos = append(pos, words[i+1:]...)
			i = len(words)
		case strings.HasPrefix(w, "--"):
			name, _, hasValue := strings.Cut(w[2:], "=")
			f := lookupFlag(c, name, false)
			if f == nil {
				return errors.New(c.CommandPath() + " has no flag --" + name)
			}
			if !hasValue && f.NoOptDefVal == "" {
				i++
			}
		case strings.HasPrefix(w, "-") && len(w) > 1 && w != "-":
			f := lookupFlag(c, w[1:2], true)
			if f == nil {
				return errors.New(c.CommandPath() + " has no flag " + w[:2])
			}
			if len(w) == 2 && f.NoOptDefVal == "" {
				i++
			}
		default:
			if len(pos) == 0 {
				if sub, _, err := c.Find([]string{w}); err == nil && sub != c && sub.Parent() == c {
					c = sub
					continue
				}
			}
			pos = append(pos, w)
		}
	}
	if !c.Runnable() {
		return errors.New(c.CommandPath() + " is not a runnable command")
	}
	if c.Args != nil {
		if err := c.Args(c, pos); err != nil {
			return errors.New(c.CommandPath() + ": " + err.Error())
		}
	}
	return nil
}

// isCommandPath reports whether every word after knoll names a subcommand:
// a reference to a command in prose, like `knoll den exec`.
func isCommandPath(root *cobra.Command, line string) bool {
	c := root
	for _, w := range strings.Fields(line)[1:] {
		sub, _, err := c.Find([]string{w})
		if err != nil || sub == c || sub.Parent() != c {
			return false
		}
		c = sub
	}
	return true
}

// mcpNames returns the tool names and the input properties of the MCP server.
func mcpNames(t *testing.T) (tools, params map[string]bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	srv := knollmcp.New(knollmcp.Static(apiclient.New("http://127.0.0.1:1", "tok")))
	st, ct := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools = map[string]bool{knollmcp.RevealTool: true}
	params = map[string]bool{}
	for _, tool := range res.Tools {
		tools[tool.Name] = true
		if m, ok := tool.InputSchema.(map[string]any); ok {
			if props, ok := m["properties"].(map[string]any); ok {
				for p := range props {
					params[p] = true
				}
			}
		}
	}
	return tools, params
}

// modelNames are the JSON field names and the string constants of the model.
func modelNames(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "model", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("model sources: %v", err)
	}
	out := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, re := range []*regexp.Regexp{jsonTag, constValue} {
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				out[m[1]] = true
			}
		}
	}
	return out
}

func TestSkillsNameRealCommandsAndTools(t *testing.T) {
	tools, params := mcpNames(t)
	fields := modelNames(t)
	checked := 0
	for _, s := range agents.Skills() {
		for file, b := range s.Files {
			md := string(b)
			where := s.Name + "/" + file
			for _, c := range skillCommands(md) {
				checked++
				err := checkCommand(rootCmd, c.line)
				if err != nil && c.inline && isCommandPath(rootCmd, c.line) {
					err = nil
				}
				if err != nil {
					t.Errorf("%s: %q: %v", where, c.line, err)
				}
			}
			known := func(name string) bool { return tools[name] || params[name] || fields[name] }
			for _, line := range strings.Split(md, "\n") {
				// After "MCP:", up to the end of the sentence, every name is a tool or a parameter.
				if _, rest, ok := strings.Cut(line, "MCP: "); ok {
					if i := strings.IndexAny(rest, ")."); i >= 0 {
						rest = rest[:i]
					}
					for _, m := range inlineCode.FindAllStringSubmatch(rest, -1) {
						if name, _, _ := strings.Cut(m[1], ":"); !known(name) {
							t.Errorf("%s: %q after MCP: is not an MCP tool or parameter", where, name)
						}
					}
				}
			}
			for _, m := range callRef.FindAllStringSubmatch(md, -1) {
				if !tools[m[1]] {
					t.Errorf("%s: %q is not an MCP tool", where, m[1])
				}
			}
			for _, m := range inlineCode.FindAllStringSubmatch(md, -1) {
				name, _, _ := strings.Cut(m[1], ":")
				if snakeCase.MatchString(name) && !known(name) {
					t.Errorf("%s: %q is not an MCP tool, a tool parameter or a model name", where, name)
				}
			}
		}
	}
	if checked < 50 {
		t.Errorf("only %d commands checked", checked)
	}
}

func TestCheckCommandFindsMistakes(t *testing.T) {
	for _, line := range []string{
		"knoll den nope",
		"knoll den ls --nope",
		"knoll den exec",
		"knoll node prepare -Z",
		"knoll agents",
	} {
		if checkCommand(rootCmd, line) == nil {
			t.Errorf("%q passed", line)
		}
	}
	for _, line := range []string{
		"knoll den exec dev -i -- tee /tmp/x",
		"knoll den create --kind shell --name dev --json",
		"knoll rule add --subject group:ops --resource den-tag:prod --allow view,use",
		"knoll agents install --all --dry-run",
	} {
		if err := checkCommand(rootCmd, line); err != nil {
			t.Errorf("%q: %v", line, err)
		}
	}
	if !isCommandPath(rootCmd, "knoll den exec") || isCommandPath(rootCmd, "knoll den dev") {
		t.Error("isCommandPath")
	}
	if got := skillCommands("x `knoll node ls` y\n```sh\necho hi | knoll den exec a -i -- cat # c\nknoll den exec a --sh 'a && b | c'\n```"); len(got) != 3 ||
		got[1].line != "knoll den exec a -i -- cat" || got[2].line != "knoll den exec a --sh 'a && b | c'" || !got[0].inline {
		t.Errorf("extract: %+v", got)
	}
}
