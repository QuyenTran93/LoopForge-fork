package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// BundleShape counts the parts of an encoded bundle without building typed
// values, so an import can check access and item limits before it decodes a
// bundle of up to BundleMaxBytes into definitions.
type BundleShape struct {
	// Assets counts the definitions per assets list, keyed in lower case
	// (agents, workflows, rules, skills, mcpservers): encoding/json matches
	// field names with Unicode case folding, so the scan does too
	// (bundleScanKey).
	Assets map[string]int
	// InlineFiles counts the inline files of skills (SkillDefinition.Files).
	InlineFiles int
	// WorkflowParts counts the nodes and edges of all LOOPs
	// (assets.workflows[].nodes and .edges).
	WorkflowParts  int
	Files          int // keys of Bundle.Files
	ManifestAssets int
	ManifestFiles  int
	Secrets        int
	Requirements   int
}

// AssetCount is the number of definitions in the bundle.
func (s BundleShape) AssetCount() int {
	n := 0
	for _, c := range s.Assets {
		n += c
	}
	return n
}

// NonMCPAssets is the number of definitions other than MCP servers.
func (s BundleShape) NonMCPAssets() int {
	return s.AssetCount() - s.Assets["mcpservers"]
}

// LimitError applies the import bounds of BundleLimitError to the counts.
func (s BundleShape) LimitError() string {
	switch {
	case s.AssetCount() > BundleImportMaxAssets, s.ManifestAssets > BundleImportMaxAssets:
		return fmt.Sprintf("the bundle has more than %d assets", BundleImportMaxAssets)
	case s.Files+s.InlineFiles > BundleImportMaxFiles, s.ManifestFiles > BundleImportMaxFiles:
		return fmt.Sprintf("the bundle has more than %d files", BundleImportMaxFiles)
	case s.WorkflowParts > BundleImportMaxWorkflowParts:
		return bundleWorkflowPartsMessage
	case s.Secrets > BundleImportMaxEntries:
		return fmt.Sprintf("the bundle declares more than %d secrets", BundleImportMaxEntries)
	case s.Requirements > BundleImportMaxEntries:
		return fmt.Sprintf("the bundle declares more than %d requirements", BundleImportMaxEntries)
	}
	return ""
}

// bundleScanMaxDepth matches the nesting limit of encoding/json.
const bundleScanMaxDepth = 10000

// errBundleScanDepth is returned for a bundle nested deeper than
// bundleScanMaxDepth.
var errBundleScanDepth = errors.New("the bundle is nested too deeply")

// ScanBundleShape walks the encoded bundle token by token and counts its
// assets, files, secrets and requirements. Memory stays bounded by the
// largest single token, whatever the number of items.
func ScanBundleShape(raw []byte) (BundleShape, error) {
	s := BundleShape{Assets: map[string]int{}}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := scanBundleValue(dec, &s, nil, 0); err != nil {
		return BundleShape{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return BundleShape{}, errors.New("unexpected data after the bundle")
	}
	return s, nil
}

// scanBundleValue reads one value at path and counts the elements of the
// arrays and objects the bundle limits apply to.
func scanBundleValue(dec *json.Decoder, s *BundleShape, path []string, depth int) error {
	if depth > bundleScanMaxDepth {
		return errBundleScanDepth
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil // a scalar
	}
	switch delim {
	case '{':
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, _ := key.(string)
			name = bundleScanKey(name)
			if len(path) == 1 && path[0] == "files" {
				s.Files++
			}
			// Inline skill files: assets.skills[].files.<path>
			if len(path) == 4 && path[0] == "assets" && path[1] == "skills" && path[3] == "files" {
				s.InlineFiles++
			}
			if err := scanBundleValue(dec, s, bundleScanChild(path, name), depth+1); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			switch {
			case len(path) == 2 && path[0] == "assets":
				s.Assets[path[1]]++
			case len(path) == 4 && path[0] == "assets" && path[1] == "workflows" && (path[3] == "nodes" || path[3] == "edges"):
				s.WorkflowParts++
			case len(path) == 2 && path[0] == "manifest":
				switch path[1] {
				case "assets":
					s.ManifestAssets++
				case "files":
					s.ManifestFiles++
				case "secrets":
					s.Secrets++
				case "requirements":
					s.Requirements++
				}
			}
			if err := scanBundleValue(dec, s, bundleScanChild(path, "[]"), depth+1); err != nil {
				return err
			}
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// bundleScanKeys are the field names the scan counts under, in the form
// BundleShape uses.
var bundleScanKeys = []string{"assets", "agents", "workflows", "rules", "skills", "mcpservers", "manifest", "files", "secrets", "requirements", "nodes", "edges"}

// bundleScanKey maps an object key to the field encoding/json would decode it
// into. encoding/json matches field names with Unicode case folding (as
// strings.EqualFold: "aſſets" with U+017F, or the Kelvin sign for "k", match
// "assets"), so a plain ToLower would let such a key escape the counts.
func bundleScanKey(name string) string {
	for _, k := range bundleScanKeys {
		if strings.EqualFold(name, k) {
			return k
		}
	}
	return strings.ToLower(name)
}

// bundleScanDeep is the path of every value below the counted paths; it
// matches none of them.
var bundleScanDeep = []string{"", "", "", "", ""}

// bundleScanChild extends the path only as deep as the counted paths go, so
// a deep value does not grow a long path.
func bundleScanChild(path []string, name string) []string {
	if len(path) >= 4 {
		return bundleScanDeep
	}
	out := make([]string, len(path)+1)
	copy(out, path)
	out[len(path)] = name
	return out
}
