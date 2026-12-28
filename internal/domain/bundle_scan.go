package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
)

// BundleShape counts the parts of an encoded bundle without building typed
// values, so an import can check access and item limits before it decodes a
// bundle of up to BundleMaxBytes into definitions.
type BundleShape struct {
	// Assets counts the definitions per assets list, keyed in lower case
	// (agents, workflows, rules, skills, mcpservers, sandboxes): encoding/json matches
	// field names with Unicode case folding, so the scan does too
	// (bundleScanKey).
	Assets map[string]int
	// InlineFiles counts the inline files of skills (SkillDefinition.Files).
	InlineFiles int
	// WorkflowParts counts the nodes and edges of all LOOPs
	// (assets.workflows[].nodes and .edges).
	WorkflowParts int
	// CollectionItems counts the elements of every array, and the entries of
	// every object that decodes into a map, at any depth: each one is a value
	// encoding/json allocates, however few bytes it takes in the body.
	CollectionItems int
	// ObjectKeys counts every object key at any depth, struct fields
	// included: a repeated or unknown key takes a few bytes but costs the
	// scan and the decoder as much as any other value.
	ObjectKeys     int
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
	case s.CollectionItems > BundleImportMaxCollectionItems:
		return bundleCollectionItemsMessage
	case s.ObjectKeys > BundleImportMaxObjectKeys:
		return bundleObjectKeysMessage
	case s.Secrets > BundleImportMaxEntries:
		return fmt.Sprintf("the bundle declares more than %d secrets", BundleImportMaxEntries)
	case s.Requirements > BundleImportMaxEntries:
		return fmt.Sprintf("the bundle declares more than %d requirements", BundleImportMaxEntries)
	}
	return ""
}

// BundleImportMaxObjectKeys caps the object keys of an encoded bundle at any
// depth (BundleShape.ObjectKeys). Export scans its own encoding against it
// too, so an exported bundle stays importable.
const BundleImportMaxObjectKeys = 1_000_000

var bundleObjectKeysMessage = fmt.Sprintf("the bundle has more than %d object keys in total", BundleImportMaxObjectKeys)

// bundleScanCheckEvery is how many keys and items the scan reads between two
// checks of its context.
const bundleScanCheckEvery = 4096

// errBundleScanLimit stops a scan once a count is over its bound; the shape
// read so far is returned, and its LimitError names the bound.
var errBundleScanLimit = errors.New("bundle scan limit")

// bundleScanner is the state of one ScanBundleShapeContext call.
type bundleScanner struct {
	ctx   context.Context
	s     *BundleShape
	steps int
}

// step is called for every object key and array element. It stops the scan
// once the key or item count is over its bound, and checks the context every
// bundleScanCheckEvery steps.
func (sc *bundleScanner) step() error {
	if sc.s.ObjectKeys > BundleImportMaxObjectKeys || sc.s.CollectionItems > BundleImportMaxCollectionItems ||
		sc.s.WorkflowParts > BundleImportMaxWorkflowParts {
		return errBundleScanLimit
	}
	sc.steps++
	if sc.steps%bundleScanCheckEvery == 0 {
		return sc.ctx.Err()
	}
	return nil
}

// bundleScanMaxDepth matches the nesting limit of encoding/json.
const bundleScanMaxDepth = 10000

// errBundleScanDepth is returned for a bundle nested deeper than
// bundleScanMaxDepth.
var errBundleScanDepth = errors.New("the bundle is nested too deeply")

// ScanBundleShape is ScanBundleShapeContext without a context.
func ScanBundleShape(raw []byte) (BundleShape, error) {
	return ScanBundleShapeContext(context.Background(), raw)
}

// ScanBundleShapeContext walks the encoded bundle token by token and counts
// its assets, files, secrets and requirements. Memory stays bounded by the
// largest single token, whatever the number of items. Time is bounded too:
// the scan stops as soon as the object key, collection item or LOOP part
// count is over its bound (the shape read so far is returned, and its
// LimitError is set), or when ctx ends (ctx.Err() is returned).
func ScanBundleShapeContext(ctx context.Context, raw []byte) (BundleShape, error) {
	s := BundleShape{Assets: map[string]int{}}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	sc := &bundleScanner{ctx: ctx, s: &s}
	if err := sc.value(dec, nil, bundleScanRootType, 0); err != nil {
		if errors.Is(err, errBundleScanLimit) {
			return s, nil
		}
		return BundleShape{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return BundleShape{}, errors.New("unexpected data after the bundle")
	}
	return s, nil
}

// value reads one value at path and counts the elements of the
// arrays and objects the bundle limits apply to. typ is the Go type the value
// decodes into; nil when it decodes into nothing known (an unknown key, or a
// value of the wrong JSON kind), and then every array element and object
// entry below it counts as a collection item.
func (sc *bundleScanner) value(dec *json.Decoder, path []string, typ reflect.Type, depth int) error {
	s := sc.s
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
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch delim {
	case '{':
		isStruct := typ != nil && typ.Kind() == reflect.Struct
		var elem reflect.Type
		if typ != nil && typ.Kind() == reflect.Map {
			elem = typ.Elem()
		}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			s.ObjectKeys++
			if err := sc.step(); err != nil {
				return err
			}
			rawKey, _ := key.(string)
			name := bundleScanKey(rawKey)
			if len(path) == 1 && path[0] == "files" {
				s.Files++
			}
			// Inline skill files: assets.skills[].files.<path>
			if len(path) == 4 && path[0] == "assets" && path[1] == "skills" && path[3] == "files" {
				s.InlineFiles++
			}
			child := elem
			if isStruct {
				field, known := bundleScanField(typ, rawKey)
				child = field.typ
				if known && typ == bundleScanWorkflowType && bundleWorkflowRunOnlyFields[field.name] {
					if err := bundleScanRunOnly(dec, field.name); err != nil {
						return err
					}
					continue
				}
			} else {
				s.CollectionItems++
			}
			if err := sc.value(dec, bundleScanChild(path, name), child, depth+1); err != nil {
				return err
			}
		}
	case '[':
		var elem reflect.Type
		if typ != nil && (typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array) {
			elem = typ.Elem()
		}
		for dec.More() {
			s.CollectionItems++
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
			if err := sc.step(); err != nil {
				return err
			}
			if err := sc.value(dec, bundleScanChild(path, "[]"), elem, depth+1); err != nil {
				return err
			}
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// bundleScanKeys are the field names the scan counts under, in the form
// BundleShape uses.
var bundleScanKeys = []string{"assets", "agents", "workflows", "rules", "skills", "mcpservers", "sandboxes", "manifest", "files", "secrets", "requirements", "nodes", "edges"}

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

// bundleScanRootType is the type an encoded bundle decodes into.
var bundleScanRootType = reflect.TypeOf(Bundle{})

type bundleJSONField struct {
	name string
	typ  reflect.Type
	idx  []int
}

var bundleJSONFieldCache sync.Map // reflect.Type -> []bundleJSONField

// bundleJSONFields lists the fields encoding/json decodes and encodes for a
// struct type: exported, not tagged "-", under the tag name or else the Go
// name. The bundle types have no embedded structs.
func bundleJSONFields(t reflect.Type) []bundleJSONField {
	if cached, ok := bundleJSONFieldCache.Load(t); ok {
		return cached.([]bundleJSONField)
	}
	var fields []bundleJSONField
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		fields = append(fields, bundleJSONField{name: name, typ: f.Type, idx: f.Index})
	}
	bundleJSONFieldCache.Store(t, fields)
	return fields
}

// bundleScanField is the field key decodes into, matched as encoding/json
// does (exact name first, then Unicode case folding); false for an unknown
// key (its typ is nil).
func bundleScanField(t reflect.Type, key string) (bundleJSONField, bool) {
	fields := bundleJSONFields(t)
	for _, f := range fields {
		if f.name == key {
			return f, true
		}
	}
	for _, f := range fields {
		if strings.EqualFold(f.name, key) {
			return f, true
		}
	}
	return bundleJSONField{}, false
}

// bundleScanWorkflowType is the type of a LOOP definition.
var bundleScanWorkflowType = reflect.TypeOf(WorkflowDefinition{})

// bundleWorkflowRunOnlyFields are the LOOP fields only a run snapshot holds.
// Export removes them (SanitizeWorkflowForBundle), so an exported bundle never
// carries them. Some nest whole LOOPs (sopCheckpoint.workflow) that the item
// count does not see and that WorkflowDefinition.UnmarshalJSON decodes again
// at every level, so the scan refuses them before anything is decoded.
var bundleWorkflowRunOnlyFields = map[string]bool{
	"groupSopHandoff":         true,
	"groupCompletion":         true,
	"groupMembers":            true,
	"sopCheckpoint":           true,
	"groupHistory":            true,
	"groupPlan":               true,
	"sandboxSnapshot":         true,
	"executorDefaults":        true,
	"routingRoleFingerprints": true,
}

// bundleScanRunOnly reads the value of a run-only LOOP field: null (what
// encoding/json leaves the field empty for) is accepted, anything else
// refuses the bundle.
func bundleScanRunOnly(dec *json.Decoder, name string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil
	}
	return fmt.Errorf("LOOP field %s belongs to a run, not to a bundle; export the LOOP again", name)
}

// bundleCollectionItems counts what ScanBundleShape counts as
// CollectionItems in the encoding of b: the elements of every slice and the
// entries of every map, at any depth ([]byte encodes as a string).
func bundleCollectionItems(b Bundle) int {
	return bundleCountItems(reflect.ValueOf(b))
}

func bundleCountItems(v reflect.Value) int {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return 0
		}
		return bundleCountItems(v.Elem())
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return 0
		}
		n := v.Len()
		for i := 0; i < v.Len(); i++ {
			n += bundleCountItems(v.Index(i))
		}
		return n
	case reflect.Map:
		n := v.Len()
		iter := v.MapRange()
		for iter.Next() {
			n += bundleCountItems(iter.Value())
		}
		return n
	case reflect.Struct:
		n := 0
		for _, f := range bundleJSONFields(v.Type()) {
			n += bundleCountItems(v.FieldByIndex(f.idx))
		}
		return n
	}
	return 0
}
