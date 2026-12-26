package domain

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// Review 893f45a1 F18: repeated (or unknown) struct keys count towards a key
// bound, the scan stops as soon as a bound is passed, and it ends with the
// request context.
func TestBundleScanBoundsRepeatedKeys(t *testing.T) {
	keys := strings.Repeat(`"":0,`, BundleImportMaxObjectKeys+10)
	raw := []byte(`{"assets":{"workflows":[{` + keys + `"id":"w"}]}}`)
	start := time.Now()
	shape, err := ScanBundleShape(raw)
	if err != nil {
		t.Fatal(err)
	}
	if shape.ObjectKeys <= BundleImportMaxObjectKeys || shape.LimitError() != bundleObjectKeysMessage {
		t.Fatalf("shape = %+v, limit %q", shape.ObjectKeys, shape.LimitError())
	}
	t.Logf("scan of %d bytes stopped after %s", len(raw), time.Since(start))

	// A scan stops at the item bound without reading the rest.
	items := strings.Repeat(`0,`, 2*BundleImportMaxCollectionItems)
	shape, err = ScanBundleShape([]byte(`{"files":{"x":[` + items + `0]}}`))
	if err != nil || shape.CollectionItems != BundleImportMaxCollectionItems+1 || shape.LimitError() == "" {
		t.Fatalf("items: %d, %q, %v", shape.CollectionItems, shape.LimitError(), err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScanBundleShapeContext(ctx, []byte(`{"assets":{"rules":[`+strings.Repeat(`{},`, 2*bundleScanCheckEvery)+`{}]}}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled scan err = %v", err)
	}

	// An exported bundle stays under the key bound.
	b := planTestBundle(t)
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if shape, err := ScanBundleShape(encoded); err != nil || shape.LimitError() != "" || shape.ObjectKeys == 0 {
		t.Fatalf("export shape: %+v %v", shape, err)
	}
}
