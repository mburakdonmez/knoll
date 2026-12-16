package agents

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// tomlFormat edits a TOML file (Codex config.toml). The entry is the table
// [<keys>.<name>]; the editor replaces or removes the lines of that table and
// its sub-tables, and appends a new table at the end of the file.
type tomlFormat struct{}

func (tomlFormat) decode(src []byte) (any, error) {
	var m map[string]any
	if err := toml.Unmarshal(src, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func (f tomlFormat) get(src []byte, keys []string, name string) (any, bool, error) {
	doc, err := f.decode(src)
	if err != nil {
		return nil, false, err
	}
	v, ok := lookup(doc, append(append([]string{}, keys...), name))
	return v, ok, nil
}

var tomlHeader = regexp.MustCompile(`^\s*\[\[?\s*([^\[\]#]+?)\s*\]\]?\s*(#.*)?$`)

// tomlKeyPath splits a dotted TOML key into its parts, without quotes.
func tomlKeyPath(s string) []string {
	var parts []string
	var cur strings.Builder
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == '"' && c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case quote != 0:
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '.':
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
		case c == ' ' || c == '\t':
		default:
			cur.WriteByte(c)
		}
	}
	return append(parts, strings.TrimSpace(cur.String()))
}

// tomlBlock finds the lines of the table want and its sub-tables:
// [start, end) in lines, end before trailing blank lines.
func tomlBlock(lines []string, want []string) (start, end int, found bool) {
	in := false
	for i, l := range lines {
		m := tomlHeader.FindStringSubmatch(strings.TrimRight(l, "\r\n"))
		if m == nil {
			continue
		}
		path := tomlKeyPath(m[1])
		ours := len(path) >= len(want) && slices.Equal(path[:len(want)], want)
		switch {
		case ours && !in && !found:
			start, in, found = i, true, true
		case !ours && in:
			return start, trimBlank(lines, start, i), true
		}
	}
	if in {
		return start, trimBlank(lines, start, len(lines)), true
	}
	return 0, 0, false
}

// trimBlank moves end before the blank and comment lines at the end of a
// table: a comment there belongs to the next table.
func trimBlank(lines []string, start, end int) int {
	for end > start+1 {
		if l := strings.TrimSpace(lines[end-1]); l != "" && !strings.HasPrefix(l, "#") {
			break
		}
		end--
	}
	return end
}

func splitLines(src []byte) []string {
	if len(src) == 0 {
		return nil
	}
	s := string(src)
	var out []string
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

func (f tomlFormat) set(src []byte, keys []string, name string, e entry) ([]byte, error) {
	want := append(append([]string{}, keys...), name)
	doc, err := f.decode(src)
	if err != nil {
		return nil, err
	}
	nl := lineEnding(src)
	block, err := renderTOMLTable(want, e, nl)
	if err != nil {
		return nil, err
	}
	lines := splitLines(src)
	start, end, found := tomlBlock(lines, want)
	if !found {
		if _, ok := lookup(doc, want); ok {
			return nil, fmt.Errorf("%s is not a [%s] table: edit it by hand", strings.Join(want, "."), strings.Join(want, "."))
		}
		out := bytes.Clone(src)
		if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
			out = append(out, nl...)
		}
		if len(bytes.TrimSpace(out)) > 0 && !bytes.HasSuffix(out, []byte(nl+nl)) {
			out = append(out, nl...)
		}
		return append(out, block...), nil
	}
	var out bytes.Buffer
	for _, l := range lines[:start] {
		out.WriteString(l)
	}
	out.WriteString(block)
	if end < len(lines) && !strings.HasSuffix(block, nl) {
		out.WriteString(nl)
	}
	for _, l := range lines[end:] {
		out.WriteString(l)
	}
	return out.Bytes(), nil
}

func (f tomlFormat) remove(src []byte, keys []string, name string) ([]byte, error) {
	want := append(append([]string{}, keys...), name)
	doc, err := f.decode(src)
	if err != nil {
		return nil, err
	}
	lines := splitLines(src)
	start, end, found := tomlBlock(lines, want)
	if !found {
		if _, ok := lookup(doc, want); ok {
			return nil, fmt.Errorf("%s is not a [%s] table: edit it by hand", strings.Join(want, "."), strings.Join(want, "."))
		}
		return src, nil
	}
	// Drop the blank lines after the table, or else the blank line before it.
	switch {
	case end < len(lines) && strings.TrimSpace(lines[end]) == "":
		for end < len(lines) && strings.TrimSpace(lines[end]) == "" {
			end++
		}
		if end == len(lines) && start > 0 && strings.TrimSpace(lines[start-1]) == "" {
			start--
		}
	case start > 0 && strings.TrimSpace(lines[start-1]) == "":
		start--
	}
	var out bytes.Buffer
	for _, l := range lines[:start] {
		out.WriteString(l)
	}
	for _, l := range lines[end:] {
		out.WriteString(l)
	}
	return out.Bytes(), nil
}

func renderTOMLTable(path []string, e entry, nl string) (string, error) {
	var b strings.Builder
	keys := make([]string, len(path))
	for i, p := range path {
		keys[i] = tomlKey(p)
	}
	b.WriteString("[" + strings.Join(keys, ".") + "]" + nl)
	for _, f := range e {
		v, err := tomlValue(f.val)
		if err != nil {
			return "", err
		}
		b.WriteString(tomlKey(f.key) + " = " + v + nl)
	}
	return b.String(), nil
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func tomlKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return tomlString(k)
}

func tomlValue(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return tomlString(v), nil
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.Itoa(v), nil
	case []string:
		parts := make([]string, len(v))
		for i, s := range v {
			parts[i] = tomlString(s)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	}
	return "", fmt.Errorf("no TOML form for %T", v)
}

// tomlString is a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
