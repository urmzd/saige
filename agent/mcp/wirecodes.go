package mcp

import agenttypes "github.com/urmzd/humagen-sdk/agent/types"

// The wire codes of this package's sentinel errors, so errors.Is holds for
// them after an error crosses a process boundary (see
// types.RegisterWireSentinel). Codes are part of the wire contract: never
// rename one.
func init() {
	agenttypes.RegisterWireSentinel("mcp.blocked_address", ErrBlockedAddress)
	agenttypes.RegisterWireSentinel("mcp.unsupported_schema", ErrUnsupportedSchema)
}
