// Package manifest edits only the version history of an identified CosmosFullNode.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Restrict emitted references to a registry/path and optional tag followed by an
// immutable digest. Never interpolate arbitrary text from an upgrade proposal.
var pinned = regexp.MustCompile(`^[a-z0-9]+([.-][a-z0-9]+)*(:[0-9]+)?(/[a-z0-9]+([._-]+[a-z0-9]+)*)+(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})?@sha256:[0-9a-f]{64}$`)

// Append inserts a version without re-encoding the user's YAML. A matching
// height, image and delay are a no-op. Never replace a human's choice.
func Append(data []byte, name, chainID string, height uint64, image string, delay uint64) ([]byte, error) {
	if name == "" || chainID == "" || height == 0 || !pinned.MatchString(image) {
		return nil, errors.New("expected node name, chain ID, positive upgrade height and digest-pinned image")
	}
	versions, err := findVersions(data, name, chainID)
	if err != nil {
		return nil, err
	}
	present, err := checkHistory(versions, height, image, delay)
	if err != nil {
		return nil, err
	}
	if present {
		return data, nil
	}

	// The last entry can contain nested overrides and comments. Locate the
	// last actual field (not just the image), keeping trailing comments intact.
	last := versions.Content[len(versions.Content)-1]
	for len(last.Content) != 0 {
		last = last.Content[len(last.Content)-1]
	}
	lines := bytes.SplitAfter(data, []byte("\n"))
	if last.Line > len(lines) || versions.Line < 1 || versions.Line > last.Line {
		return nil, errors.New("unsupported YAML line endings")
	}
	indent := strings.Repeat(" ", versions.Column-1)
	if !bytes.HasPrefix(lines[versions.Line-1], []byte(indent+"- ")) {
		return nil, errors.New("expected a block list of versions")
	}
	eol := "\n"
	if bytes.HasSuffix(lines[versions.Line-1], []byte("\r\n")) {
		eol = "\r\n"
	}
	var out bytes.Buffer
	for _, line := range lines[:last.Line] {
		out.Write(line)
	}
	terminated := bytes.HasSuffix(out.Bytes(), []byte("\n"))
	if !terminated {
		out.WriteString(eol)
	}
	fmt.Fprintf(&out, "%s- height: %d%s%s  image: %s", indent, height, eol, indent, image)
	if delay != 0 {
		fmt.Fprintf(&out, "%s%s  upgradeDelaySeconds: %d", eol, indent, delay)
	}
	if terminated {
		out.WriteString(eol)
	}
	for _, line := range lines[last.Line:] {
		out.Write(line)
	}

	// Fail closed on unsupported layouts, including multiline scalars.
	after, err := findVersions(out.Bytes(), name, chainID)
	if err != nil || len(after.Content) != len(versions.Content)+1 {
		return nil, errors.New("could not verify version insertion")
	}
	if ok, err := checkHistory(after, height, image, delay); err != nil || !ok {
		return nil, errors.New("could not verify new version")
	}
	return out.Bytes(), nil
}

func findVersions(data []byte, name, chainID string) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var match *yaml.Node
	for {
		var doc struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string
			Metadata   struct{ Name string }
			Spec       struct {
				Chain struct {
					ChainID  string `yaml:"chainID"`
					Versions yaml.Node
				}
			}
		}
		var raw yaml.Node
		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || raw.Decode(&doc) != nil {
			// Decoder errors can include content from a private manifest.
			return nil, errors.New("invalid YAML document in deployment manifest")
		}
		if doc.APIVersion != "cosmos.strange.love/v1" || doc.Kind != "CosmosFullNode" ||
			doc.Metadata.Name != name || doc.Spec.Chain.ChainID != chainID {
			continue
		}
		if match != nil {
			return nil, errors.New("multiple matching CosmosFullNode documents")
		}
		if sharedYAML(&raw) {
			return nil, errors.New("cannot safely update a CosmosFullNode with YAML anchors, aliases or merges")
		}
		match = &doc.Spec.Chain.Versions
	}
	if match == nil || match.Kind != yaml.SequenceNode || match.Style&yaml.FlowStyle != 0 ||
		len(match.Content) == 0 {
		return nil, errors.New("expected a matching CosmosFullNode with a nonempty block list of versions")
	}
	return match, nil
}

// An edit to an anchored version list could also change an unrelated field.
func sharedYAML(n *yaml.Node) bool {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Tag == "!!merge" {
		return true
	}
	for _, child := range n.Content {
		if sharedYAML(child) {
			return true
		}
	}
	return false
}

func number(n yaml.Node) (uint64, error) {
	v, err := strconv.ParseUint(n.Value, 10, 64)
	if err != nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" || strconv.FormatUint(v, 10) != n.Value {
		return 0, errors.New("expected a nonnegative decimal integer")
	}
	return v, nil
}

func checkHistory(versions *yaml.Node, height uint64, image string, delay uint64) (bool, error) {
	var previous uint64
	var found bool
	for i, entry := range versions.Content {
		var fields map[string]yaml.Node
		if entry.Kind != yaml.MappingNode || entry.Decode(&fields) != nil ||
			fields["image"].Tag != "!!str" || strings.TrimSpace(fields["image"].Value) == "" {
			return false, fmt.Errorf("invalid version entry at index %d", i)
		}
		h, err := number(fields["height"])
		if err != nil || (i > 0 && h <= previous) {
			return false, fmt.Errorf("invalid or unordered version height at index %d", i)
		}
		previous = h
		var d uint64
		if field, ok := fields["upgradeDelaySeconds"]; ok {
			if d, err = number(field); err != nil {
				return false, fmt.Errorf("invalid upgrade delay at index %d", i)
			}
		}
		if h == height {
			if fields["image"].Value != image || d != delay {
				return false, fmt.Errorf("conflicting version at height %d", height)
			}
			found = true
		}
	}
	if !found && height < previous {
		return false, errors.New("cannot append an upgrade below the last version height")
	}
	return found, nil
}
