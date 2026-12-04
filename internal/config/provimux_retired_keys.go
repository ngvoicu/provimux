package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// provimuxRetired lists the keys Provimux renamed: the old dotted path and its replacement.
var provimuxRetired = []struct{ old, current string }{
	{"models.only-my-names", "models.only-virtual-models"},
}

// provimuxRetiredKeys returns the error of the first retired key the config document holds, or nil.
// A key is read as YAML reads it: through anchors and merges, in the first document. A key in a
// comment is not a key. Presence is rejected even if the new key is also present.
func provimuxRetiredKeys(root *yaml.Node) error {
	if root == nil {
		return nil
	}
	for _, entry := range provimuxRetired {
		parts := strings.Split(entry.old, ".")
		if yamlPathExists(root, parts) {
			return fmt.Errorf("%s was renamed to %s: rename the key in your config file (enabled and keep stay as they are)", entry.old, entry.current)
		}
	}
	return nil
}

func yamlResolveNode(node *yaml.Node) *yaml.Node {
	for depth := 0; node != nil && depth < 32; depth++ {
		switch node.Kind {
		case yaml.DocumentNode:
			if len(node.Content) == 0 {
				return nil
			}
			node = node.Content[0]
		case yaml.AliasNode:
			node = node.Alias
		default:
			return node
		}
	}
	return nil
}

func yamlPathExists(node *yaml.Node, parts []string) bool {
	cur := node
	for i, key := range parts {
		next, ok := yamlMappingLookup(cur, key, map[*yaml.Node]bool{})
		if !ok {
			return false
		}
		if i == len(parts)-1 {
			return true
		}
		cur = next
	}
	return false
}

func yamlMappingLookup(node *yaml.Node, key string, seen map[*yaml.Node]bool) (*yaml.Node, bool) {
	node = yamlResolveNode(node)
	if node == nil || node.Kind != yaml.MappingNode || seen[node] {
		return nil, false
	}
	seen[node] = true
	// Direct keys override merged keys in YAML.
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := yamlResolveNode(node.Content[i])
		if k == nil || k.Kind != yaml.ScalarNode || k.Tag == "!!merge" {
			continue
		}
		if k.Value == key {
			return node.Content[i+1], true
		}
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := yamlResolveNode(node.Content[i])
		if k == nil || k.Kind != yaml.ScalarNode || k.Tag != "!!merge" {
			continue
		}
		v := yamlResolveNode(node.Content[i+1])
		if v == nil {
			continue
		}
		switch v.Kind {
		case yaml.MappingNode:
			if found, ok := yamlMappingLookup(v, key, seen); ok {
				return found, true
			}
		case yaml.SequenceNode:
			for _, elem := range v.Content {
				if found, ok := yamlMappingLookup(elem, key, seen); ok {
					return found, true
				}
			}
		}
	}
	return nil, false
}
