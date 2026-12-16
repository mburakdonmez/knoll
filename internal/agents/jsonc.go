package agents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// A JSONC document: JSON with // and /* */ comments and trailing commas
// (VS Code, Zed, OpenCode). The editor changes one member and keeps every
// other byte of the file.

type jsonNode struct {
	kind       byte // '{', '[', '"', '0' (number), 't', 'f', 'n'
	start, end int  // the value bytes
	members    []jsonMember
	elems      []*jsonNode
	str        string // decoded string
}

type jsonMember struct {
	key      string
	keyStart int
	val      *jsonNode
}

type jsonParser struct {
	src []byte
	i   int
}

// parseJSONC parses src. An empty or blank src is a nil node.
func parseJSONC(src []byte) (*jsonNode, error) {
	p := &jsonParser{src: src}
	if err := p.skip(); err != nil {
		return nil, err
	}
	if p.i == len(src) {
		return nil, nil
	}
	n, err := p.value(0)
	if err != nil {
		return nil, err
	}
	if err := p.skip(); err != nil {
		return nil, err
	}
	if p.i != len(src) {
		return nil, p.errorf("unexpected %q after the end of the document", p.src[p.i])
	}
	return n, nil
}

func (p *jsonParser) errorf(format string, args ...any) error {
	line, col := 1, 1
	for _, c := range p.src[:min(p.i, len(p.src))] {
		if c == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
	}
	return fmt.Errorf("line %d, column %d: %s", line, col, fmt.Sprintf(format, args...))
}

// skip skips white space and comments.
func (p *jsonParser) skip() error {
	for p.i < len(p.src) {
		switch c := p.src[p.i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.i++
		case c == 0xEF && bytes.HasPrefix(p.src[p.i:], []byte("\uFEFF")) && p.i == 0:
			p.i += 3
		case c == '/' && p.i+1 < len(p.src) && p.src[p.i+1] == '/':
			for p.i < len(p.src) && p.src[p.i] != '\n' {
				p.i++
			}
		case c == '/' && p.i+1 < len(p.src) && p.src[p.i+1] == '*':
			end := bytes.Index(p.src[p.i+2:], []byte("*/"))
			if end < 0 {
				return p.errorf("unterminated comment")
			}
			p.i += end + 4
		default:
			return nil
		}
	}
	return nil
}

const maxJSONDepth = 200

func (p *jsonParser) value(depth int) (*jsonNode, error) {
	if depth > maxJSONDepth {
		return nil, p.errorf("nested too deep")
	}
	if p.i >= len(p.src) {
		return nil, p.errorf("unexpected end of the document")
	}
	start := p.i
	switch c := p.src[p.i]; {
	case c == '{':
		return p.object(depth)
	case c == '[':
		return p.array(depth)
	case c == '"':
		s, err := p.string()
		if err != nil {
			return nil, err
		}
		return &jsonNode{kind: '"', start: start, end: p.i, str: s}, nil
	case c == '-' || (c >= '0' && c <= '9'):
		for p.i < len(p.src) && strings.IndexByte("+-0123456789.eE", p.src[p.i]) >= 0 {
			p.i++
		}
		if !json.Valid(p.src[start:p.i]) {
			return nil, p.errorf("bad number %q", p.src[start:p.i])
		}
		return &jsonNode{kind: '0', start: start, end: p.i}, nil
	default:
		for _, lit := range []string{"true", "false", "null"} {
			if bytes.HasPrefix(p.src[p.i:], []byte(lit)) {
				p.i += len(lit)
				return &jsonNode{kind: lit[0], start: start, end: p.i}, nil
			}
		}
		return nil, p.errorf("unexpected %q", c)
	}
}

func (p *jsonParser) string() (string, error) {
	start := p.i
	p.i++
	for p.i < len(p.src) {
		switch p.src[p.i] {
		case '\\':
			p.i += 2
		case '"':
			p.i++
			var s string
			if err := json.Unmarshal(p.src[start:p.i], &s); err != nil {
				p.i = start
				return "", p.errorf("bad string: %v", err)
			}
			return s, nil
		case '\n':
			return "", p.errorf("line break in a string")
		default:
			p.i++
		}
	}
	return "", p.errorf("unterminated string")
}

func (p *jsonParser) object(depth int) (*jsonNode, error) {
	n := &jsonNode{kind: '{', start: p.i}
	p.i++
	seen := map[string]bool{}
	for {
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.i < len(p.src) && p.src[p.i] == '}' {
			p.i++
			n.end = p.i
			return n, nil
		}
		if p.i >= len(p.src) || p.src[p.i] != '"' {
			return nil, p.errorf("expected a key or }")
		}
		keyStart := p.i
		key, err := p.string()
		if err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, p.errorf("duplicate key %q", key)
		}
		seen[key] = true
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.i >= len(p.src) || p.src[p.i] != ':' {
			return nil, p.errorf("expected : after key %q", key)
		}
		p.i++
		if err := p.skip(); err != nil {
			return nil, err
		}
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		n.members = append(n.members, jsonMember{key: key, keyStart: keyStart, val: v})
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.i < len(p.src) && p.src[p.i] == ',' {
			p.i++
			continue
		}
		if p.i < len(p.src) && p.src[p.i] == '}' {
			continue
		}
		return nil, p.errorf("expected , or }")
	}
}

func (p *jsonParser) array(depth int) (*jsonNode, error) {
	n := &jsonNode{kind: '[', start: p.i}
	p.i++
	for {
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.i < len(p.src) && p.src[p.i] == ']' {
			p.i++
			n.end = p.i
			return n, nil
		}
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		n.elems = append(n.elems, v)
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.i < len(p.src) && p.src[p.i] == ',' {
			p.i++
			continue
		}
		if p.i < len(p.src) && p.src[p.i] == ']' {
			continue
		}
		return nil, p.errorf("expected , or ]")
	}
}

// decode returns the value of n as encoding/json would decode it.
func (n *jsonNode) decode(src []byte) any {
	if n == nil {
		return nil
	}
	switch n.kind {
	case '{':
		m := make(map[string]any, len(n.members))
		for _, mem := range n.members {
			m[mem.key] = mem.val.decode(src)
		}
		return m
	case '[':
		a := make([]any, len(n.elems))
		for i, e := range n.elems {
			a[i] = e.decode(src)
		}
		return a
	case '"':
		return n.str
	case '0':
		f, _ := strconv.ParseFloat(string(src[n.start:n.end]), 64)
		return f
	case 't':
		return true
	case 'f':
		return false
	}
	return nil
}

func (n *jsonNode) member(key string) (int, *jsonNode) {
	for i, m := range n.members {
		if m.key == key {
			return i, m.val
		}
	}
	return -1, nil
}

// jsonFormat edits JSON and JSONC files.
type jsonFormat struct{}

func (jsonFormat) decode(src []byte) (any, error) {
	n, err := parseJSONC(src)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return map[string]any{}, nil
	}
	if n.kind != '{' {
		return nil, fmt.Errorf("the document is not a JSON object")
	}
	return n.decode(src), nil
}

// find returns the object at keys, or the depth where the path ends.
func (jsonFormat) find(src []byte, keys []string) (root, obj *jsonNode, depth int, err error) {
	root, err = parseJSONC(src)
	if err != nil {
		return nil, nil, 0, err
	}
	if root == nil {
		return nil, nil, 0, nil
	}
	if root.kind != '{' {
		return nil, nil, 0, fmt.Errorf("the document is not a JSON object")
	}
	obj = root
	for i, k := range keys {
		_, v := obj.member(k)
		if v == nil {
			return root, obj, i, nil
		}
		if v.kind != '{' {
			return nil, nil, 0, fmt.Errorf("%s is not an object", strings.Join(keys[:i+1], "."))
		}
		obj = v
	}
	return root, obj, len(keys), nil
}

func (f jsonFormat) set(src []byte, keys []string, name string, e entry) ([]byte, error) {
	root, obj, depth, err := f.find(src, keys)
	if err != nil {
		return nil, err
	}
	nl := lineEnding(src)
	unit := jsonIndentUnit(src, root)
	// The value to place: the entry, wrapped in the objects that are missing.
	var val any = e
	key := name
	if depth < len(keys) {
		inner := ordered{{name, e}}
		for i := len(keys) - 1; i > depth; i-- {
			inner = ordered{{keys[i], inner}}
		}
		val, key = inner, keys[depth]
	}
	if root == nil {
		body, err := renderJSON(ordered{{key, val}}, "", unit, nl)
		if err != nil {
			return nil, err
		}
		return append(body, nl...), nil
	}
	if depth == len(keys) {
		if _, v := obj.member(name); v != nil {
			ind := lineIndent(src, v.start)
			body, err := renderJSON(val, ind, unit, nl)
			if err != nil {
				return nil, err
			}
			return splice(src, v.start, v.end, body), nil
		}
	}
	return insertMember(src, obj, key, val, unit, nl)
}

func insertMember(src []byte, obj *jsonNode, key string, val any, unit, nl string) ([]byte, error) {
	k, err := marshalNoEscape(key)
	if err != nil {
		return nil, err
	}
	if len(obj.members) > 0 {
		first, last := obj.members[0], obj.members[len(obj.members)-1]
		ind := lineIndent(src, first.keyStart)
		if !startsLine(src, first.keyStart) {
			ind = lineIndent(src, obj.start) + unit
		}
		body, err := renderJSON(val, ind, unit, nl)
		if err != nil {
			return nil, err
		}
		add := "," + nl + ind + string(k) + ": " + string(body)
		return splice(src, last.val.end, last.val.end, []byte(add)), nil
	}
	outer := lineIndent(src, obj.start)
	ind := outer + unit
	body, err := renderJSON(val, ind, unit, nl)
	if err != nil {
		return nil, err
	}
	member := nl + ind + string(k) + ": " + string(body)
	inside := src[obj.start+1 : obj.end-1]
	if len(bytes.TrimSpace(inside)) == 0 {
		return splice(src, obj.start+1, obj.end-1, []byte(member+nl+outer)), nil
	}
	// Only comments inside: keep them after the new member.
	return splice(src, obj.start+1, obj.start+1, []byte(member)), nil
}

func (f jsonFormat) remove(src []byte, keys []string, name string) ([]byte, error) {
	_, obj, depth, err := f.find(src, keys)
	if err != nil || obj == nil || depth < len(keys) {
		return src, err
	}
	i, v := obj.member(name)
	if v == nil {
		return src, nil
	}
	m := obj.members[i]
	switch {
	case i+1 < len(obj.members):
		// Up to the next member, without the comments above it.
		p := &jsonParser{src: src, i: m.val.end}
		_ = p.skip()
		j := p.i + 1
		for j < len(src) && strings.IndexByte(" \t\r\n", src[j]) >= 0 {
			j++
		}
		return splice(src, m.keyStart, j, nil), nil
	case i > 0:
		return splice(src, obj.members[i-1].val.end, m.val.end, nil), nil
	}
	// The only member: keep the comments after it, drop a trailing comma.
	end := m.val.end
	rest := src[end : obj.end-1]
	p := &jsonParser{src: rest}
	_ = p.skip()
	if p.i < len(rest) && rest[p.i] == ',' {
		end += p.i + 1
	}
	inside := bytes.TrimSpace(src[end : obj.end-1])
	if len(inside) == 0 && len(bytes.TrimSpace(src[obj.start+1:m.keyStart])) == 0 {
		return splice(src, obj.start+1, obj.end-1, nil), nil
	}
	return splice(src, m.keyStart, end, nil), nil
}

func (f jsonFormat) get(src []byte, keys []string, name string) (any, bool, error) {
	_, obj, depth, err := f.find(src, keys)
	if err != nil || obj == nil || depth < len(keys) {
		return nil, false, err
	}
	_, v := obj.member(name)
	if v == nil {
		return nil, false, nil
	}
	return v.decode(src), true, nil
}

func splice(src []byte, start, end int, with []byte) []byte {
	out := make([]byte, 0, len(src)-(end-start)+len(with))
	out = append(out, src[:start]...)
	out = append(out, with...)
	return append(out, src[end:]...)
}

// lineIndent is the white space at the start of the line of offset i.
func lineIndent(src []byte, i int) string {
	s := bytes.LastIndexByte(src[:i], '\n') + 1
	e := s
	for e < len(src) && (src[e] == ' ' || src[e] == '\t') {
		e++
	}
	return string(src[s:e])
}

func startsLine(src []byte, i int) bool {
	s := bytes.LastIndexByte(src[:i], '\n') + 1
	return len(bytes.TrimLeft(src[s:i], " \t")) == 0
}

// jsonIndentUnit is the indent of the first member of the root, else two blanks.
func jsonIndentUnit(src []byte, root *jsonNode) string {
	if root != nil && len(root.members) > 0 && startsLine(src, root.members[0].keyStart) {
		if ind := lineIndent(src, root.members[0].keyStart); ind != "" && ind != lineIndent(src, root.start) {
			return strings.TrimPrefix(ind, lineIndent(src, root.start))
		}
	}
	return "  "
}

func lineEnding(src []byte) string {
	if bytes.Contains(src, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// renderJSON writes v with the indent of the file; prefix is the indent of
// the line where v starts.
func renderJSON(v any, prefix, unit, nl string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, unit)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := bytes.TrimRight(buf.Bytes(), "\n")
	if nl != "\n" {
		out = bytes.ReplaceAll(out, []byte("\n"), []byte(nl))
	}
	return out, nil
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// ordered is a JSON object with a fixed key order.
type ordered []field

type field struct {
	key string
	val any
}

func (o ordered) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, err := marshalNoEscape(f.key)
		if err != nil {
			return nil, err
		}
		v, err := marshalNoEscape(f.val)
		if err != nil {
			return nil, err
		}
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
