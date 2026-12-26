package domain

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

var mcpInstallIDUnsafe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// MCPInstallID is the stored ID of an MCP server installed from a market
// entry or added as a custom MCP (base "custom-<key>") into a scope
// ("project" or "personal") and owner (project ID or user ID). The market,
// custom-install and bundle-import paths share it so one destination always
// computes the same ID.
func MCPInstallID(base, scope, owner string) string {
	clean := func(v string) string { return strings.Trim(mcpInstallIDUnsafe.ReplaceAllString(v, "-"), "-") }
	id := fmt.Sprintf("mcp-%s-%s-%s", clean(base), clean(scope), clean(owner))
	if len(id) > 64 {
		// Keep existing IDs stable while bounding compound project/custom IDs
		// to the persisted key size. The digest includes the entire scope/owner.
		sum := sha256.Sum256([]byte(id))
		id = fmt.Sprintf("%.31s-%x", id, sum[:16])
	}
	return id
}
