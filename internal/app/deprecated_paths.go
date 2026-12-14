package app

// Deprecated path labels are a fixed enum so metrics never gain user-controlled
// high-cardinality labels.
const (
	DeprecatedLegacyGatewayRouter = "legacy_gateway_router"
	DeprecatedAttachFallback      = "attach_legacy_fallback"
	DeprecatedChatLegacyHandler   = "chat_legacy_handler"
	DeprecatedACPAdapter          = "acp_legacy_adapter"
)

var deprecatedPathOrder = []string{
	DeprecatedLegacyGatewayRouter,
	DeprecatedAttachFallback,
	DeprecatedChatLegacyHandler,
	DeprecatedACPAdapter,
}

var deprecatedPathSet = map[string]bool{
	DeprecatedLegacyGatewayRouter: true,
	DeprecatedAttachFallback:      true,
	DeprecatedChatLegacyHandler:   true,
	DeprecatedACPAdapter:          true,
}

// RecordDeprecatedPath increments one deprecated-path counter. Unknown labels
// are ignored to keep the metric set fixed.
func (r *Runtime) RecordDeprecatedPath(path string) {
	if r == nil || !deprecatedPathSet[path] {
		return
	}
	r.deprecatedMu.Lock()
	if r.deprecatedPaths == nil {
		r.deprecatedPaths = make(map[string]uint64)
	}
	r.deprecatedPaths[path]++
	r.deprecatedMu.Unlock()
}

func (r *Runtime) deprecatedPathSnapshot() map[string]uint64 {
	out := make(map[string]uint64, len(deprecatedPathOrder))
	if r == nil {
		return out
	}
	r.deprecatedMu.Lock()
	defer r.deprecatedMu.Unlock()
	for _, path := range deprecatedPathOrder {
		out[path] = r.deprecatedPaths[path]
	}
	return out
}
