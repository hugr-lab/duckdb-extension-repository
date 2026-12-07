package repoindex

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/regfile"
	"go.yaml.in/yaml/v3"
)

// The -meta and -revoked files are part of the compatibility promise, so they are read exactly, from
// the parsed nodes and never through a decoder's conversions: one YAML document; mappings whose keys
// are text, each once, and only the keys the format has; values that are text to YAML itself. What
// YAML would read as a number, a boolean, a date or nothing (1.10, yes, 2026-12-07, ~) is refused
// with "quote it" instead of being kept in a spelling its writer did not mean. Anchors, aliases,
// merge keys and explicit tags have no use in a fixed format and are refused.

// yamlFile words the refusals of one file.
type yamlFile struct{ path string }

func (y yamlFile) errorf(n *yaml.Node, format string, a ...any) error {
	return fmt.Errorf("%s: line %d: %s", y.path, n.Line, fmt.Sprintf(format, a...))
}

// loadYAML reads a file's one document; the node is nil for a file that holds none (an empty file
// lists nothing). The file has no size bound of its own; a path that is not a regular file is
// refused before it is opened.
func loadYAML(p string) (yamlFile, *yaml.Node, error) {
	y := yamlFile{p}
	data, err := regfile.Read(p, -1)
	if err != nil {
		return y, nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return y, nil, nil
		}
		return y, nil, fmt.Errorf("%s: it is not YAML: %v", p, err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return y, nil, fmt.Errorf("%s: the file is one YAML document", p)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return y, nil, fmt.Errorf("%s: the file is one YAML document", p)
	}
	if err := y.plain(&doc); err != nil {
		return y, nil, err
	}
	return y, doc.Content[0], nil
}

// plain refuses what a fixed format has no use for.
func (y yamlFile) plain(n *yaml.Node) error {
	switch {
	case n.Kind == yaml.AliasNode || n.Anchor != "":
		return y.errorf(n, "anchors and aliases are not read")
	case n.Style&yaml.TaggedStyle != 0:
		return y.errorf(n, "explicit tags (%s) are not read", n.Tag)
	}
	for _, c := range n.Content {
		if err := y.plain(c); err != nil {
			return err
		}
	}
	return nil
}

// members reads a mapping: its keys in the file's order and each key's value. A key is text, once;
// with allowed given, one of them.
func (y yamlFile) members(n *yaml.Node, what string, allowed ...string) ([]string, map[string]*yaml.Node, error) {
	if n == nil {
		return nil, nil, fmt.Errorf("%s: %s is required", y.path, what)
	}
	if len(allowed) == 0 && n.ShortTag() == "!!null" {
		return nil, nil, y.errorf(n, "%s has no value: for none, write %s: {}", what, what)
	}
	if n.Kind != yaml.MappingNode {
		return nil, nil, y.errorf(n, "%s is a mapping", what)
	}
	keys := make([]string, 0, len(n.Content)/2)
	vals := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch {
		case k.ShortTag() == "!!merge":
			return nil, nil, y.errorf(k, "merge keys are not read")
		case k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str":
			return nil, nil, y.errorf(k, "a key of %s is text: quote it", what)
		case vals[k.Value] != nil:
			return nil, nil, y.errorf(k, "%s has %q twice", what, k.Value)
		case len(allowed) > 0 && !slices.Contains(allowed, k.Value):
			return nil, nil, y.errorf(k, "%s has no member %q", what, k.Value)
		}
		keys = append(keys, k.Value)
		vals[k.Value] = v
	}
	if len(allowed) == 1 && vals[allowed[0]] == nil { // a wrapper: its one key is the file
		return nil, nil, y.errorf(n, "%s is a mapping with the one key %s", what, allowed[0])
	}
	return keys, vals, nil
}

// list reads a sequence's items.
func (y yamlFile) list(n *yaml.Node, what string) ([]*yaml.Node, error) {
	if n.ShortTag() == "!!null" {
		return nil, y.errorf(n, "%s has no value: for none, write %s: []", what, what)
	}
	if n.Kind != yaml.SequenceNode {
		return nil, y.errorf(n, "%s is a list", what)
	}
	return n.Content, nil
}

// text reads a member's value: a scalar that is text to YAML.
func (y yamlFile) text(n *yaml.Node, what string) (string, error) {
	switch {
	case n.Kind != yaml.ScalarNode:
		return "", y.errorf(n, "%s is text", what)
	case n.ShortTag() == "!!null":
		return "", y.errorf(n, "%s has no value: leave the member out", what)
	case n.ShortTag() != "!!str":
		return "", y.errorf(n, "%s: YAML reads %s as %s, not as text: quote it", what, n.Value, n.ShortTag()[2:])
	}
	return n.Value, nil
}
