package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// yamlDoc parses a YAML file whose top level is a mapping; empty input gives an empty mapping.
func yamlDoc(b []byte) (*yaml.Node, *yaml.Node, error) {
	var doc yaml.Node
	if len(bytes.TrimSpace(b)) > 0 {
		if err := yaml.Unmarshal(b, &doc); err != nil {
			return nil, nil, err
		}
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("the top level is not a mapping")
	}
	return &doc, doc.Content[0], nil
}

func yamlBytes(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// keyIndex returns the index of the value of key in a mapping node, or -1.
func keyIndex(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i + 1
		}
	}
	return -1
}

// yamlKeyJSON returns the value of a top-level key as JSON (nil when it is missing or null).
func yamlKeyJSON(b []byte, key string) ([]byte, error) {
	_, m, err := yamlDoc(b)
	if err != nil {
		return nil, err
	}
	i := keyIndex(m, key)
	if i < 0 || m.Content[i].Tag == "!!null" {
		return nil, nil
	}
	var v any
	if err := m.Content[i].Decode(&v); err != nil {
		return nil, err
	}
	return json.MarshalIndent(v, "", "  ")
}

// setYAMLKeyJSON sets a top-level key to a JSON value (nil removes the key) and keeps the rest of the file.
func setYAMLKeyJSON(b []byte, key string, data []byte) ([]byte, error) {
	doc, m, err := yamlDoc(b)
	if err != nil {
		return nil, err
	}
	i := keyIndex(m, key)
	if data == nil {
		if i >= 0 {
			m.Content = append(m.Content[:i-1], m.Content[i+1:]...)
		}
		return yamlBytes(doc)
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	var val yaml.Node
	if err := val.Encode(v); err != nil {
		return nil, err
	}
	if i >= 0 {
		val.HeadComment, val.LineComment = m.Content[i].HeadComment, m.Content[i].LineComment
		m.Content[i] = &val
	} else {
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &val)
	}
	return yamlBytes(doc)
}

// setProvision replaces the provisioning script that contains mark in a Lima override file
// (script "" removes it). The file is nil when it ends up empty and did not exist.
func setProvision(b []byte, mark, script string) ([]byte, error) {
	doc, m, err := yamlDoc(b)
	if err != nil {
		return nil, err
	}
	i := keyIndex(m, "provision")
	var seq *yaml.Node
	if i >= 0 {
		seq = m.Content[i]
		if seq.Kind != yaml.SequenceNode {
			return nil, errors.New("provision is not a list")
		}
		kept := seq.Content[:0]
		for _, it := range seq.Content {
			if it.Kind == yaml.MappingNode {
				if j := keyIndex(it, "script"); j >= 0 && strings.Contains(it.Content[j].Value, mark) {
					continue
				}
			}
			kept = append(kept, it)
		}
		seq.Content = kept
	}
	if script != "" {
		if seq == nil {
			seq = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "provision"}, seq)
			i = len(m.Content) - 1
		}
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "mode"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: "system"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "script"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: script, Style: yaml.LiteralStyle},
		}})
	}
	if seq != nil && len(seq.Content) == 0 && i >= 0 {
		m.Content = append(m.Content[:i-1], m.Content[i+1:]...)
	}
	if b == nil && len(m.Content) == 0 {
		return nil, nil
	}
	return yamlBytes(doc)
}
