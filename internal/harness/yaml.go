package harness

import (
	"bytes"
	"errors"
	"io"
	"slices"

	"gopkg.in/yaml.v3"
)

var errSettingsYAML = errors.New("invalid settings YAML; repair it before continuing")

func decodeYAML(b []byte) (map[string]any, error) {
	var d map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&d); err != nil && err != io.EOF {
		// A parser error may quote a credential.
		return nil, errSettingsYAML
	}
	if dec.Decode(new(yaml.Node)) != io.EOF {
		// Never silently discard a second document.
		return nil, errSettingsYAML
	}
	if d == nil {
		d = map[string]any{}
	}
	return d, nil
}

// Preserve the YAML nodes outside the managed settings. Rebuilding the whole
// document from a map would discard comments, tags and anchor relationships.
func encodeYAML(original []byte, settings map[string]any, paths [][]string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(original, &doc); err != nil {
		return nil, errSettingsYAML
	}
	var output any = settings
	if len(doc.Content) != 0 && doc.Content[0].Kind == yaml.MappingNode {
		for _, path := range paths {
			if err := setYAML(doc.Content[0], settings, path); err != nil {
				return nil, err
			}
		}
		output = &doc
	}
	var b bytes.Buffer
	if len(doc.Content) == 0 && len(bytes.TrimSpace(original)) != 0 {
		// The parser gives comment-only files no nodes. Leave a blank line so
		// the comments belong to the document, not the first key we later remove.
		b.Write(bytes.TrimRight(original, "\r\n"))
		b.WriteString("\n\n")
	}
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(output); err != nil {
		return nil, errSettingsYAML
	}
	if err := enc.Close(); err != nil {
		return nil, errSettingsYAML
	}
	// An anchor in a managed subtree may be referenced by somebody else's
	// settings. Compare the resolved documents as YAML: JSON cannot represent
	// non-string mapping keys or .nan, even in unrelated settings.
	actual, err := decodeYAML(b.Bytes())
	if err != nil || !sameYAML(settings, actual) {
		return nil, errors.New("cannot update settings YAML without changing other settings; check anchors and aliases")
	}
	return b.Bytes(), nil
}

func sameYAML(a, b map[string]any) bool {
	aa, err := yaml.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := yaml.Marshal(b)
	return err == nil && bytes.Equal(aa, bb)
}

func setYAML(node *yaml.Node, settings map[string]any, path []string) error {
	if node.Kind != yaml.MappingNode {
		return errSettingsYAML
	}
	key := path[0]
	v, keep := settings[key]
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value != key {
			continue
		}
		if !keep {
			node.Content = slices.Delete(node.Content, i, i+2)
			return nil
		}
		if len(path) == 1 {
			return node.Content[i+1].Encode(v)
		}
		return setYAML(node.Content[i+1], v.(map[string]any), path[1:])
	}
	if keep {
		var child yaml.Node
		if err := child.Encode(v); err != nil {
			return errSettingsYAML
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &child)
	}
	return nil
}
