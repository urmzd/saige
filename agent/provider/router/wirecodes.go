package router

import agenttypes "github.com/urmzd/humagen-sdk/agent/types"

// The wire codes of this package's sentinel errors, so errors.Is holds for
// them after an error crosses a process boundary (see
// types.RegisterWireSentinel). Codes are part of the wire contract: never
// rename one.
func init() {
	agenttypes.RegisterWireSentinel("provider.router.no_eligible_profile", ErrNoEligibleProfile)
	agenttypes.RegisterWireSentinel("provider.router.session_busy", ErrSessionBusy)
	agenttypes.RegisterWireSentinel("provider.router.unknown_profile", ErrUnknownProfile)
}
