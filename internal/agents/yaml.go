package agents

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// yamlFormat edits a YAML file (Goose config.yaml). It supports one level
// of keys: the entry is <keys[0]>.<name> in a block mapping. The editor
// replaces, inserts or removes the lines of that entry only.
type yamlFormat struct{}

func (yamlFormat) decode(src []byte) (any, error) {
	var v any
	if err := yaml.Unmarshal(src, &v); err != nil {
		return nil, err
	}
	if v == nil {
		return map[string]any{}, nil
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, fmt.Errorf("the document is not a YAML mapping")
	}
	return v, nil
}

func (f yamlFormat) get(src []byte, keys []string, name string) (any, bool, error) {
	doc, err := f.decode(src)
	if err != nil {
		return nil, false, err
	}
	v, ok := lookup(doc, append(append([]string{}, keys...), name))
	return v, ok, nil
}

// yamlDoc is the parsed file: the root mapping and the lines of src.
type yamlDoc struct {
	lines []string
	root  *yaml.Node // nil for an empty document
	nl    string
}

func parseYAMLDoc(src []byte) (*yamlDoc, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, err
	}
	d := &yamlDoc{lines: splitLines(src), nl: lineEnding(src)}
	if len(doc.Content) == 0 {
		return d, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the document is not a YAML mapping")
	}
	if root.Style&yaml.FlowStyle != 0 {
		return nil, fmt.Errorf("the document uses the flow style: edit it by hand")
	}
	d.root = root
	return d, nil
}

// pair finds key in the mapping m and returns its index and the line
// (0-based) where the next key starts, or end.
func pair(m *yaml.Node, key string, end int) (i int, next int) {
	for j := 0; j+1 < len(m.Content); j += 2 {
		if m.Content[j].Value != key {
			continue
		}
		next = end
		if j+2 < len(m.Content) {
			next = m.Content[j+2].Line - 1
		}
		return j, next
	}
	return -1, end
}

func (d *yamlDoc) join(parts ...[]string) []byte {
	var b bytes.Buffer
	for _, p := range parts {
		for _, l := range p {
			b.WriteString(l)
		}
	}
	return b.Bytes()
}

func yamlKeysOK(keys []string) error {
	if len(keys) != 1 {
		return fmt.Errorf("YAML entries need exactly one parent key")
	}
	return nil
}

func (f yamlFormat) set(src []byte, keys []string, name string, e entry) ([]byte, error) {
	if err := yamlKeysOK(keys); err != nil {
		return nil, err
	}
	d, err := parseYAMLDoc(src)
	if err != nil {
		return nil, err
	}
	parent := keys[0]
	if d.root == nil || func() bool { i, _ := pair(d.root, parent, len(d.lines)); return i < 0 }() {
		out := bytes.Clone(src)
		if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
			out = append(out, d.nl...)
		}
		block, err := renderYAMLEntry(name, e, "  ", d.nl)
		if err != nil {
			return nil, err
		}
		return append(out, yamlKey(parent)+":"+d.nl+block...), nil
	}
	i, end := pair(d.root, parent, len(d.lines))
	k, v := d.root.Content[i], d.root.Content[i+1]
	keyLine := k.Line - 1
	prefix := strings.Repeat(" ", k.Column-1)
	empty := (v.Kind == yaml.ScalarNode && v.Tag == "!!null") || (v.Kind == yaml.MappingNode && len(v.Content) == 0)
	switch {
	case empty && v.Line == k.Line:
		block, err := renderYAMLEntry(name, e, prefix+"  ", d.nl)
		if err != nil {
			return nil, err
		}
		head := prefix + yamlKey(parent) + ":" + d.nl + block
		rest := d.lines[keyLine+1:]
		return d.join(d.lines[:keyLine], []string{head}, rest), nil
	case v.Kind != yaml.MappingNode:
		return nil, fmt.Errorf("%s is not a mapping", parent)
	case v.Style&yaml.FlowStyle != 0:
		return nil, fmt.Errorf("%s uses the flow style: edit it by hand", parent)
	}
	ind := strings.Repeat(" ", v.Content[0].Column-1)
	block, err := renderYAMLEntry(name, e, ind, d.nl)
	if err != nil {
		return nil, err
	}
	if j, next := pair(v, name, end); j >= 0 {
		start := v.Content[j].Line - 1
		stop := trimBlank(d.lines, start, next)
		return d.join(d.lines[:start], []string{block}, d.lines[stop:]), nil
	}
	last := v.Content[len(v.Content)-2]
	stop := trimBlank(d.lines, last.Line-1, end)
	head := d.lines[:stop]
	if len(head) > 0 && !strings.HasSuffix(head[len(head)-1], "\n") {
		head = append(head[:len(head):len(head)], d.nl)
	}
	return d.join(head, []string{block}, d.lines[stop:]), nil
}

func (f yamlFormat) remove(src []byte, keys []string, name string) ([]byte, error) {
	if err := yamlKeysOK(keys); err != nil {
		return nil, err
	}
	d, err := parseYAMLDoc(src)
	if err != nil {
		return nil, err
	}
	if d.root == nil {
		return src, nil
	}
	i, end := pair(d.root, keys[0], len(d.lines))
	if i < 0 {
		return src, nil
	}
	k, v := d.root.Content[i], d.root.Content[i+1]
	if v.Kind != yaml.MappingNode || v.Style&yaml.FlowStyle != 0 {
		if _, ok, _ := f.get(src, keys, name); ok {
			return nil, fmt.Errorf("%s uses the flow style: edit it by hand", keys[0])
		}
		return src, nil
	}
	j, next := pair(v, name, end)
	if j < 0 {
		return src, nil
	}
	start := v.Content[j].Line - 1
	stop := trimBlank(d.lines, start, next)
	if len(v.Content) == 2 {
		// The only entry: the parent becomes an empty mapping.
		keyLine := k.Line - 1
		head := strings.Repeat(" ", k.Column-1) + yamlKey(keys[0]) + ": {}" + d.nl
		return d.join(d.lines[:keyLine], []string{head}, d.lines[keyLine+1:start], d.lines[stop:]), nil
	}
	return d.join(d.lines[:start], d.lines[stop:]), nil
}

func renderYAMLEntry(name string, e entry, ind, nl string) (string, error) {
	var b strings.Builder
	b.WriteString(ind + yamlKey(name) + ":" + nl)
	for _, f := range e {
		v, err := yamlValue(f.val)
		if err != nil {
			return "", err
		}
		b.WriteString(ind + "  " + yamlKey(f.key) + ": " + v + nl)
	}
	return b.String(), nil
}

func yamlKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return strconv.Quote(k)
}

func yamlValue(v any) (string, error) {
	switch v := v.(type) {
	case string:
		// A JSON string is a valid YAML double-quoted scalar.
		b, err := marshalNoEscape(v)
		return string(b), err
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.Itoa(v), nil
	case []string:
		b, err := marshalNoEscape(v)
		return string(b), err
	case map[string]string:
		if len(v) == 0 {
			return "{}", nil
		}
	}
	return "", fmt.Errorf("no YAML form for %T", v)
}
