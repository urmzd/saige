package platformclient

import agenttypes "github.com/urmzd/humagen-sdk/agent/types"

// The wire codes of this package's sentinel errors, so errors.Is holds for
// them after an error crosses a process boundary (see
// types.RegisterWireSentinel). Codes are part of the wire contract: never
// rename one.
func init() {
	agenttypes.RegisterWireSentinel("platformclient.sign_in_required", ErrSignInRequired)
	agenttypes.RegisterWireSentinel("platformclient.not_humagen_server", ErrNotHumagenServer)
}
