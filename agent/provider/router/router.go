// Package router selects complete provider configurations and keeps session
// affinity. Create one Session per conversation owner, not one per deployment.
//
// A Policy orders profiles per request; the default Sticky keeps the last
// profile until it fails. A SessionRouterPolicy such as Affinity orders them
// from the session's RouteState instead, which adds a sustained-failure
// threshold, recovery probes bounded by the prompt-cache switch cost, and a
// state the host can persist with the conversation (Session.RouteState and
// Session.RestoreRouteState).
//
// Within one request, a failure fails over before any output commits the
// attempt. The remaining order depends on the error class: a context-length
// error moves only to a larger context window, and a content-filter refusal,
// when FailoverOn allows it, moves only to another provider. Route locks keep
// a conversation on the profile that holds its tool loop, signed reasoning, or
// provider-side cache.
//
// Groups name ordered sets of profiles, such as the chain of one catalog
// preset. Pinning a group through a ConfigPart preset target restricts a
// request to its members, and DefaultGroup restricts unpinned requests, so the chain a
// caller picked is exactly the failover order.
package router

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/urmzd/humagen-sdk/agent/convert"
	"github.com/urmzd/humagen-sdk/agent/provider/internal/optionscheck"
	"github.com/urmzd/humagen-sdk/agent/provider/wrapper"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// ErrSessionBusy reports a request on a routing session that is already
// serving one. A session is single-flight; use NewSession per caller.
var ErrSessionBusy = errors.New("routing session already has an active request")

// ErrUnknownProfile reports a profile ID that the router does not define,
// including one a routing policy returned.
var ErrUnknownProfile = errors.New("unknown routing profile")

// ErrNoEligibleProfile reports a request no profile can serve: every
// candidate lacks a required capability, cannot take the request's schema,
// options or parts, or the policy chose none. It joins each candidate's
// reason when there is one.
var ErrNoEligibleProfile = errors.New("no eligible routing profile")

// Route reasons reported on types.RouteDelta.Reason. An empty reason means the
// policy's first choice.
const (
	ReasonPinned           = "pinned"            // a ConfigPart target selected the profile
	ReasonFailover         = "failover"          // the previous attempt failed with a transient error
	ReasonContextLength    = "context_length"    // the previous attempt did not fit its context window
	ReasonContentFilter    = "content_filter"    // the previous attempt was refused by a content filter
	ReasonSustainedFailure = "sustained_failure" // the sticky profile failed too often and moved
	ReasonContextWindow    = "context_window"    // the request is estimated not to fit the sticky profile
	ReasonReprobe          = "reprobe"           // the session is trying its preferred profile again
	ReasonLocked           = "locked"            // a route lock kept the previous profile
	// ReasonOptions means the group's first member could not honor the
	// request's options merged with its own, so a later member serves.
	ReasonOptions = "options"
)

// Profile binds an ID to a fully configured provider. Two profiles may target
// the same model with different reasoning, sampling, cache, or endpoint options.
// Providers and their configuration must remain immutable after New.
type Profile struct {
	ID       types.ProfileID
	Provider types.Provider
	// ConfigHash, Preset and CatalogRevision identify a profile built from a
	// declared catalog preset. They are copied onto every RouteDelta.
	ConfigHash      string
	Preset          types.PresetName
	CatalogRevision string
}

// Candidate is the detached capability record visible to a routing policy.
type Candidate struct {
	ID           types.ProfileID
	Capabilities types.ModelCapabilities
	// Options are the profile's configured options, when its provider
	// reports them (types.OptionsReporter).
	Options    types.RequestOptions
	ConfigHash string
	Preset     types.PresetName
	// EstimatedTokens approximates the prompt size on this profile's
	// offering: media is priced by the offering's token rules
	// (types.EstimateTokensFor). Set on RouteContext.Candidates only.
	EstimatedTokens int
}

// Headroom is the budget left when the request is routed. Known is false when
// the router has no budget configured.
type Headroom struct {
	Known bool
	// Remaining is the unreserved allowance, or -1 when the budget has no
	// monetary limit.
	Remaining types.Cost
	Status    types.BudgetStatus
}

// RouteContext describes the request being routed. Messages and Tools are the
// caller's slices and must not be modified.
type RouteContext struct {
	// Candidates are the eligible profiles in configuration order. They
	// already satisfy the required capabilities, tools, schema, and options.
	Candidates []Candidate
	Messages   []types.Message
	Tools      []types.ToolDef
	Schema     bool
	// EstimatedTokens approximates the prompt size: the largest of the
	// candidates' offering-aware estimates (Candidate.EstimatedTokens), so
	// a policy that reads one number does not underestimate, or the flat
	// types.EstimateTokens when there is no candidate.
	EstimatedTokens int
	Headroom        Headroom
	// Pinned is the profile ID or group name a ConfigPart target selected,
	// if any. The router places it first regardless of the policy's order.
	Pinned string
	// Locks are the route locks in force for this request. See LockToolLoop.
	Locks []string
}

// Request is evaluated once before a provider call. Candidates already satisfy
// required capabilities. PreviousFailed includes failures after partial output.
type Request struct {
	Candidates     []Candidate
	Previous       types.ProfileID
	PreviousFailed bool
	// Route carries the request facts. Route.Candidates equals Candidates.
	Route RouteContext
}

// Policy returns the ordered profile IDs to try. Each is attempted at most once.
// An empty order, duplicate, or unknown ID fails before provider execution.
// Implementations shared across sessions must support concurrent calls.
type Policy interface {
	Order(context.Context, Request) ([]types.ProfileID, error)
}

// PolicyFunc adapts a function to a Policy.
type PolicyFunc func(context.Context, Request) ([]types.ProfileID, error)

// Order calls f.
func (f PolicyFunc) Order(ctx context.Context, r Request) ([]types.ProfileID, error) {
	return f(ctx, r)
}

// Sticky keeps the selected profile first until it fails. After a failure it
// rotates to the next eligible profile. It never probes the primary on recovery.
// Use Affinity for a failure threshold and recovery probes.
type Sticky struct{}

// Order implements Policy.
func (Sticky) Order(_ context.Context, r Request) ([]types.ProfileID, error) {
	start := 0
	for i, candidate := range r.Candidates {
		if candidate.ID == r.Previous {
			start = i
			if r.PreviousFailed {
				start++
			}
			break
		}
	}
	order := make([]types.ProfileID, len(r.Candidates))
	for i := range order {
		order[i] = r.Candidates[(start+i)%len(r.Candidates)].ID
	}
	return order, nil
}

// Config lists a router's profiles and how it orders them.
type Config struct {
	// Profiles are the provider configurations the router can serve. At
	// least one is required, each with a unique ID and a provider.
	Profiles []Profile
	// Groups name ordered sets of profile IDs, such as the chain of one
	// preset. A preset target names a group and then restricts candidates
	// to its members, in group order. A group may reuse a profile's ID only
	// when that profile is its sole member.
	Groups map[types.PresetName][]types.ProfileID
	// DefaultGroup, when set, restricts unpinned requests to that group's
	// members, so profiles in other groups are reachable only through a pin.
	DefaultGroup types.PresetName
	// Policy orders profiles per request. Nil uses Sticky. SessionPolicy, when
	// set, takes precedence.
	Policy Policy
	// SessionPolicy orders profiles from the session's RouteState.
	SessionPolicy SessionRouterPolicy
	// FailoverOn defaults to DefaultFailoverOn. Cancellation never fails over.
	FailoverOn func(error) bool
	// Required applies to every request, in addition to tools/schema needs.
	Required []types.Capability
	// Revision identifies this routing configuration. RouteState records it,
	// and a restored state from another revision keeps only its profiles.
	Revision string
	// Budget, when set, is read for RouteContext.Headroom. The router does not
	// reserve from it.
	Budget *types.Budget
	// PromptCacheTTL is how long a served prefix is assumed to stay warm in the
	// provider's prompt cache. Zero uses five minutes.
	PromptCacheTTL time.Duration
	// Now is the clock used for warm-prefix expiry. Nil uses time.Now.
	Now func() time.Time
}

// DefaultFailoverOn fails over on transient errors, a model's local
// configuration rejection, and context-length errors. A context-length
// failure only moves to a profile with a larger
// declared context window. Content-filter refusals do not fail over by
// default: sending a refused prompt to another provider is a policy decision
// the host must make explicitly, for example with
// FailoverOn: func(err error) bool { return DefaultFailoverOn(err) || types.IsContentFilter(err) }.
func DefaultFailoverOn(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, types.ErrMediaUnavailable) {
		return false
	}
	return types.IsTransient(err) || types.IsContextLength(err) ||
		types.KindOf(err) == types.ErrorKindPermanent && errors.Is(err, types.ErrInvalidModelConfig)
}

// Router holds a validated routing configuration. It serves requests
// through sessions (see Session), which keep the per-conversation routing
// state.
type Router struct{ cfg Config }

// Option adjusts a Config before New validates it.
type Option func(*Config)

// WithPolicy sets Config.Policy.
func WithPolicy(p Policy) Option { return func(c *Config) { c.Policy = p } }

// WithSessionPolicy sets Config.SessionPolicy.
func WithSessionPolicy(p SessionRouterPolicy) Option {
	return func(c *Config) { c.SessionPolicy = p }
}

// New validates cfg and returns a router. An invalid configuration is an
// error wrapping types.ErrInvalidConfig.
func New(cfg Config, opts ...Option) (*Router, error) {
	for _, o := range opts {
		o(&cfg)
	}
	if len(cfg.Profiles) == 0 {
		return nil, fmt.Errorf("%w: router requires at least one profile", types.ErrInvalidConfig)
	}
	names := map[types.ProfileID]bool{}
	for _, p := range cfg.Profiles {
		if p.ID == "" || p.Provider == nil || names[p.ID] {
			return nil, fmt.Errorf("%w: invalid or duplicate routing profile %q", types.ErrInvalidConfig, p.ID)
		}
		names[p.ID] = true
	}
	groups := make(map[types.PresetName][]types.ProfileID, len(cfg.Groups))
	for name, members := range cfg.Groups {
		// A group may share its name with a profile only when it is that
		// one profile, as for a preset built from a single model.
		if name == "" || (names[types.ProfileID(name)] && (len(members) != 1 || members[0] != types.ProfileID(name))) {
			return nil, fmt.Errorf("%w: routing group %q is empty or collides with a profile ID", types.ErrInvalidConfig, name)
		}
		if len(members) == 0 {
			return nil, fmt.Errorf("%w: routing group %q has no members", types.ErrInvalidConfig, name)
		}
		seen := map[types.ProfileID]bool{}
		for _, id := range members {
			if !names[id] || seen[id] {
				return nil, fmt.Errorf("%w: routing group %q: unknown or duplicate profile %q", types.ErrInvalidConfig, name, id)
			}
			seen[id] = true
		}
		groups[name] = append([]types.ProfileID(nil), members...)
	}
	cfg.Groups = groups
	if cfg.DefaultGroup != "" && cfg.Groups[cfg.DefaultGroup] == nil {
		return nil, fmt.Errorf("%w: default routing group %q is not defined", types.ErrInvalidConfig, cfg.DefaultGroup)
	}
	cfg.Profiles = append([]Profile(nil), cfg.Profiles...)
	cfg.Required = append([]types.Capability(nil), cfg.Required...)
	if cfg.Policy == nil {
		cfg.Policy = Sticky{}
	}
	if cfg.FailoverOn == nil {
		cfg.FailoverOn = DefaultFailoverOn
	}
	if cfg.PromptCacheTTL <= 0 {
		cfg.PromptCacheTTL = 5 * time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Router{cfg: cfg}, nil
}

// Close implements types.Closer by closing every profile's provider. Sessions
// share these providers, so close the router only after its last session.
func (r *Router) Close(ctx context.Context) error {
	var errs []error
	for _, p := range r.cfg.Profiles {
		if err := types.CloseProvider(ctx, p.Provider); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *Router) hasProfile(id types.ProfileID) bool {
	for _, p := range r.cfg.Profiles {
		if p.ID == id {
			return true
		}
	}
	return false
}

// hasTarget reports whether name is a profile ID or a group.
func (r *Router) hasTarget(name string) bool {
	return r.hasProfile(types.ProfileID(name)) || r.cfg.Groups[types.PresetName(name)] != nil
}

// Groups returns the group names, sorted.
func (r *Router) Groups() []types.PresetName {
	out := make([]types.PresetName, 0, len(r.cfg.Groups))
	for name := range r.cfg.Groups {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// Group returns a group's members in order.
func (r *Router) Group(name types.PresetName) []types.ProfileID {
	return append([]types.ProfileID(nil), r.cfg.Groups[name]...)
}

// sessionState is shared by a session and the pinned views WithTarget returns,
// so a pin keeps the session's affinity and failure history.
type sessionState struct {
	mu    sync.Mutex
	busy  bool
	state RouteState
	// sent holds the options last sent to each profile, so a reasoning
	// change that resets a provider's prompt cache can be reported.
	sent map[types.ProfileID]types.RequestOptions
}

// Session owns routing state. A session rejects overlapping requests rather
// than letting completion order decide its sticky route. Separate sessions can
// call the same immutable profiles in parallel.
type Session struct {
	router *Router
	shared *sessionState
	// pin is the profile ID or group name a WithTarget view pins.
	pin string
}

var (
	_ types.Provider                 = (*Session)(nil)
	_ types.NamedProvider            = (*Session)(nil)
	_ types.ModelProvider            = (*Session)(nil)
	_ types.TargetSwitcher           = (*Session)(nil)
	_ types.CapabilityReporter       = (*Session)(nil)
	_ types.StructuredOutputProvider = (*Session)(nil)
	_ types.OptionsProvider          = (*Session)(nil)
	_ types.SessionProvider          = (*Session)(nil)
	_ wrapper.MultiWrapper           = (*Session)(nil)
)

// Session returns a new routing session, which keeps its own route state.
func (r *Router) Session() *Session {
	return &Session{router: r, shared: &sessionState{state: RouteState{Revision: r.cfg.Revision}}}
}

// NewSession implements types.SessionProvider for independently routed children.
// The child starts with empty routing state and keeps this session's pin.
func (s *Session) NewSession() types.Provider {
	child := s.router.Session()
	child.pin = s.pin
	child.shared.state.Pin = s.currentPin()
	return child
}

// Name implements types.NamedProvider.
func (s *Session) Name() string { return "router" }

// Model is the profile ID, not a model name with settings copied across vendors.
// A pinned view reports its pin; otherwise it is the last profile attempted.
func (s *Session) Model() string {
	if s.pin != "" {
		return s.pin
	}
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	return string(s.shared.state.Last)
}

// WithTarget implements types.TargetSwitcher. A profile target pins one
// profile and a preset target pins the group of that name. A model target
// pins the profile or group whose name it is, since the router reports
// profile IDs as its model, and otherwise the first profile in
// configuration order whose provider serves that model. A target the
// router does not define is an error wrapping ErrUnknownProfile and
// types.ErrUnknownTarget. It never copies one model's temperature,
// reasoning, or cache handle onto another model.
//
// The returned provider shares this session's state, so a pin keeps the
// session's sticky history, failure counts, and failover to other profiles.
// Using it records the pin in RouteState, and the session then keeps that
// profile first on later requests made through either value. The agent loop
// re-applies a ConfigPart target on every turn, and the pin must survive
// the turns where the provider already reports the pinned profile. Another
// WithTarget or Unpin changes it.
func (s *Session) WithTarget(t types.Target) (types.Provider, error) {
	if t.IsZero() {
		return s, nil
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	pin, ok := s.router.resolveTarget(t)
	if !ok {
		return nil, fmt.Errorf("%w %q: %w", ErrUnknownProfile, t.String(), types.ErrUnknownTarget)
	}
	if s.pin == pin {
		return s, nil
	}
	return &Session{router: s.router, shared: s.shared, pin: pin}, nil
}

// resolveTarget names the profile or group a target pins.
func (r *Router) resolveTarget(t types.Target) (string, bool) {
	switch {
	case t.Profile != "":
		return string(t.Profile), r.hasProfile(t.Profile)
	case t.Preset != "":
		return string(t.Preset), r.cfg.Groups[t.Preset] != nil
	}
	if r.hasTarget(string(t.Model)) {
		return string(t.Model), true
	}
	for _, p := range r.cfg.Profiles {
		if types.ProviderModel(p.Provider) == string(t.Model) {
			return string(p.ID), true
		}
	}
	return "", false
}

// Unpin clears the pin recorded by a WithTarget view, returning the session to
// its policy's order.
func (s *Session) Unpin() {
	s.shared.mu.Lock()
	s.shared.state.Pin = ""
	s.shared.mu.Unlock()
}

func (s *Session) currentPin() string {
	if s.pin != "" {
		return s.pin
	}
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	return s.shared.state.Pin
}

// Unwrap returns every profile's provider in configuration order. See
// package wrapper.
func (s *Session) Unwrap() []types.Provider {
	out := make([]types.Provider, len(s.router.cfg.Profiles))
	for i, p := range s.router.cfg.Profiles {
		out[i] = p.Provider
	}
	return out
}

// Candidates reports each profile independently, without exposing credentials.
func (r *Router) Candidates() []Candidate {
	out := make([]Candidate, 0, len(r.cfg.Profiles))
	for _, p := range r.cfg.Profiles {
		caps, _ := types.ProviderCapabilities(p.Provider)
		opts, _ := types.ProviderEffectiveOptions(p.Provider)
		out = append(out, Candidate{ID: p.ID, Capabilities: caps.With(), Options: opts, ConfigHash: p.ConfigHash, Preset: p.Preset})
	}
	return out
}

// Capabilities is the safe common contract. Per-profile records are available
// through Candidates. Pricing remains conservative across possible failovers.
// Capabilities that need request options are dropped when no profile can
// receive them, since no profile is then eligible for an options call.
func (s *Session) Capabilities() types.ModelCapabilities {
	ids, _ := s.router.members(s.currentPin())
	var candidates []Candidate
	var members []types.Provider
	for i, c := range s.router.Candidates() {
		if ids == nil || slices.Contains(ids, c.ID) {
			candidates = append(candidates, c)
			members = append(members, s.router.cfg.Profiles[i].Provider)
		}
	}
	out := candidates[0].Capabilities
	for _, candidate := range candidates[1:] {
		out = out.Intersect(candidate.Capabilities)
	}
	return optionscheck.Narrow(out, members...)
}

// Stream implements types.Provider. A request with options is eligible
// only on profiles that accept request options and whose capabilities
// validate them, so a forced tool choice never reaches a profile that would
// drop it; a request with a schema only on profiles that can enforce one.
func (s *Session) Stream(ctx context.Context, req types.Request) (<-chan types.Delta, error) {
	return s.stream(ctx, request{messages: req.Messages.All(), tools: req.Tools, schema: req.Schema, opts: req.Options})
}

// SupportsSchema implements types.StructuredOutputProvider.
func (s *Session) SupportsSchema() bool { return true }

// SupportsOptions implements types.OptionsProvider.
func (s *Session) SupportsOptions() bool { return true }

// request is one provider call as the caller made it.
type request struct {
	messages []types.Message
	tools    []types.ToolDef
	schema   *types.ParameterSchema
	opts     *types.RequestOptions
}

func (q request) call(ctx context.Context, p types.Provider) (<-chan types.Delta, error) {
	if q.opts != nil && !types.AcceptsOptions(p) {
		return nil, optionscheck.Unsupported(p)
	}
	return p.Stream(ctx, types.Request{Messages: types.ForModel(q.messages), Tools: q.tools, Schema: q.schema, Options: q.opts})
}

// compiled is what a profile sends for one request: its configured options
// with the request's on top and every dial compiled for its model.
type compiled struct {
	opts   types.RequestOptions
	report *types.DialReport
	// conversions is the member's conversion plan, when it converts media.
	conversions *types.ConversionReport
}

// dialSurface names the API the profile's adapter serves, for dials whose
// mapping depends on it.
func dialSurface(p types.Provider) string {
	if r, ok := wrapper.As[types.DialSurfaceReporter](p); ok {
		return r.DialSurface()
	}
	return ""
}

// eligible reports why a profile cannot serve q, or nil, and what it would
// send. Dials compile here, per candidate: a contractual dial the model
// cannot honor filters the profile out, while an advisory dial that is
// mapped or dropped never does. The member's conversion plan is made here
// too: a part no permitted action can fit to the member's offering filters
// it out, while a planned conversion never does.
func (q request) eligible(ctx context.Context, c Candidate, p types.Provider, want []types.Capability, prev *types.RequestOptions) (compiled, error) {
	if missing := c.Capabilities.Missing(want...); len(missing) > 0 {
		return compiled{}, fmt.Errorf("profile %s: %w: missing %v", c.ID, types.ErrInvalidModelConfig, missing)
	}
	if q.schema != nil && !types.AcceptsSchema(p) {
		return compiled{}, fmt.Errorf("profile %s: %w", c.ID, types.ErrSchemaUnsupported)
	}
	merged := c.Options
	if q.opts != nil {
		if !types.AcceptsOptions(p) {
			return compiled{}, fmt.Errorf("profile %s: %w", c.ID, types.ErrOptionsUnsupported)
		}
		merged = merged.Merge(*q.opts)
	}
	dctx := types.DialContext{Tools: len(q.tools) > 0, Schema: q.schema != nil, Surface: dialSurface(p), Previous: prev}
	eff, rep, err := types.CompileOptions(c.Capabilities, merged, dctx)
	if err != nil {
		return compiled{}, fmt.Errorf("profile %s: %w", c.ID, err)
	}
	if q.opts != nil {
		// Validate what the adapter will send: its configured options with
		// this request's overrides on top.
		if err := c.Capabilities.ValidateOptions(eff); err != nil {
			return compiled{}, fmt.Errorf("profile %s: %w", c.ID, err)
		}
	}
	out := compiled{opts: eff, report: rep}
	if planner, ok := wrapper.As[types.ConversionPlanner](p); ok {
		plan, _, err := planner.PlanConversions(ctx, types.Request{Messages: types.ForModel(q.messages), Tools: q.tools, Schema: q.schema, Options: q.opts})
		if err != nil {
			return compiled{}, fmt.Errorf("profile %s: %w", c.ID, err)
		}
		if converts(plan) {
			out.conversions = &plan
		}
	}
	return out, nil
}

// converts reports whether a plan does more than send its parts natively.
func converts(r types.ConversionReport) bool {
	for _, d := range r.Decisions {
		if d.Action != types.DecisionNative && d.Action != types.DecisionLowered {
			return true
		}
	}
	return false
}

// plan is the validated attempt order for one request.
type plan struct {
	order      []types.ProfileID
	reason     string
	candidates map[types.ProfileID]Candidate
	providers  map[types.ProfileID]types.Provider
	compiled   map[types.ProfileID]compiled
	// home is the sticky profile once this request's decision applies.
	home types.ProfileID
	// switchTo, when set, makes home a different profile before the request.
	switchTo types.ProfileID
	// probe is tried first; it becomes home only if it serves the request.
	probe types.ProfileID
	// followServed makes home whichever profile serves the request, which is
	// how a plain Policy such as Sticky keeps affinity.
	followServed bool
	hardLocked   bool
	messages     int
	locks        []string
}

func (s *Session) stream(ctx context.Context, q request) (<-chan types.Delta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.shared.mu.Lock()
	if s.shared.busy {
		s.shared.mu.Unlock()
		return nil, ErrSessionBusy
	}
	s.shared.busy = true
	if s.pin != "" {
		s.shared.state.Pin = s.pin
	}
	st := s.shared.state.clone()
	sent := maps.Clone(s.shared.sent)
	s.shared.mu.Unlock()
	unlock := func() { s.shared.mu.Lock(); s.shared.busy = false; s.shared.mu.Unlock() }

	p, err := s.plan(ctx, q, st, sent)
	if err != nil {
		unlock()
		return nil, err
	}
	s.shared.mu.Lock()
	s.shared.state.applyPlan(p)
	s.shared.mu.Unlock()

	out := make(chan types.Delta)
	go func() {
		// Release before close so a consumer can immediately start the next turn.
		defer close(out)
		defer unlock()
		s.relay(ctx, out, p, q)
	}()
	return out, nil
}

// plan filters the profiles, asks the policy for an order, and applies the
// pin and the route locks.
func (s *Session) plan(ctx context.Context, q request, st RouteState, sent map[types.ProfileID]types.RequestOptions) (plan, error) {
	cfg := s.router.cfg
	want := append([]types.Capability(nil), cfg.Required...)
	if len(q.tools) > 0 {
		want = append(want, types.CapTools)
	}
	if q.schema != nil {
		want = append(want, types.CapStructuredOutput)
	}
	p := plan{candidates: map[types.ProfileID]Candidate{}, providers: map[types.ProfileID]types.Provider{}, compiled: map[types.ProfileID]compiled{}, messages: len(q.messages)}
	rc := RouteContext{
		Messages: q.messages, Tools: q.tools, Schema: q.schema != nil,
		Pinned: st.Pin,
	}
	members, group := s.router.members(st.Pin)
	skippedFirst, reasons := s.collectCandidates(ctx, q, want, st, members, sent, &p, &rc)
	if len(rc.Candidates) == 0 {
		rc.EstimatedTokens = types.EstimateTokens(q.messages)
	}
	if cfg.Budget != nil {
		rc.Headroom = Headroom{Known: true, Remaining: cfg.Budget.Remaining(), Status: cfg.Budget.Status()}
	}
	if last, ok := p.providers[st.Last]; ok {
		rc.Locks = detectLocks(q.messages, last)
	}
	p.locks = rc.Locks
	st = st.effective(cfg, len(q.messages))

	var decision RouteDecision
	var err error
	if cfg.SessionPolicy != nil {
		decision, err = cfg.SessionPolicy.Select(ctx, rc, st)
	} else {
		decision.Order, err = cfg.Policy.Order(ctx, Request{Candidates: rc.Candidates, Previous: st.Last, PreviousFailed: st.LastFailed, Route: rc})
		p.followServed = true
	}
	if err == nil && len(decision.Order) == 0 {
		err = ErrNoEligibleProfile
		if len(rc.Candidates) == 0 && len(reasons) > 0 {
			// Each member's own reason, so a raw option every member
			// rejects reads as a configuration error, not an outage.
			err = fmt.Errorf("%w: %w", ErrNoEligibleProfile, errors.Join(reasons...))
		}
	}
	seen := map[types.ProfileID]bool{}
	for _, id := range decision.Order {
		if p.providers[id] == nil || seen[id] {
			err = fmt.Errorf("%w: routing policy returned invalid profile %q", ErrUnknownProfile, id)
			break
		}
		seen[id] = true
	}
	for _, id := range []types.ProfileID{decision.Profile, decision.Probe} {
		if err == nil && id != "" && !seen[id] {
			err = fmt.Errorf("%w: routing policy selected profile %q outside its order", ErrUnknownProfile, id)
		}
	}
	if err != nil {
		return plan{}, err
	}
	if members != nil {
		decision.Order = groupOrder(decision.Order, members)
	}
	p.order, p.reason = decision.Order, decision.Reason
	if skippedFirst && p.reason == "" && q.opts != nil {
		p.reason = ReasonOptions
	}
	p.home, p.switchTo, p.probe = st.Profile, decision.Profile, decision.Probe
	if p.switchTo == "" && p.home == "" && !p.followServed {
		p.switchTo = p.order[0] // the first decision of a new session
	}

	p.applyPinsAndLocks(st, rc.Locks, group)
	if p.switchTo != "" {
		p.home = p.switchTo
	}
	if p.followServed {
		// A plain Policy's sticky profile follows whichever profile serves.
		p.switchTo = ""
	}
	return p, nil
}

// applyPinsAndLocks puts the pinned profile or group, or the locked previous
// profile, ahead of the policy's order.
func (p *plan) applyPinsAndLocks(st RouteState, locks []string, group string) {
	switch {
	case hasHardLock(locks):
		// The previous profile produced state another model cannot accept.
		// This outranks a pin: the pin stays in the state and takes effect on
		// the next turn that is not locked.
		p.order, p.reason, p.switchTo, p.probe, p.hardLocked = []types.ProfileID{st.Last}, ReasonLocked, st.Last, "", true
	case st.Pin != "" && p.providers[types.ProfileID(st.Pin)] != nil:
		p.order = moveFirst(p.order, types.ProfileID(st.Pin))
		p.reason, p.switchTo, p.probe = ReasonPinned, types.ProfileID(st.Pin), ""
	case group != "" && group == st.Pin:
		// A group pin selects the group's first eligible member.
		p.reason, p.switchTo, p.probe = ReasonPinned, p.order[0], ""
	case len(locks) > 0 && !st.LastFailed && p.order[0] != st.Last && p.providers[st.Last] != nil:
		p.order = moveFirst(p.order, st.Last)
		p.reason, p.switchTo, p.probe = ReasonLocked, st.Last, ""
	}
}

// collectCandidates fills the eligible candidates of a request into p and rc,
// restricted to members when set. It reports whether the group's first
// member was skipped because it cannot serve the request, and why each
// skipped member was.
func (s *Session) collectCandidates(ctx context.Context, q request, want []types.Capability, st RouteState, members []types.ProfileID, sent map[types.ProfileID]types.RequestOptions, p *plan, rc *RouteContext) (bool, []error) {
	skippedFirst := false
	var reasons []error
	for i, candidate := range s.router.Candidates() {
		provider := s.router.cfg.Profiles[i].Provider
		var prev *types.RequestOptions
		if o, ok := sent[candidate.ID]; ok {
			prev = &o
		}
		c, err := q.eligible(ctx, candidate, provider, want, prev)
		if members != nil && !slices.Contains(members, candidate.ID) {
			// Outside the group, but the previous profile still matters: it
			// may hold a lock that outranks the group.
			if candidate.ID == st.Last && err == nil {
				p.candidates[candidate.ID] = candidate
				p.providers[candidate.ID] = provider
				p.compiled[candidate.ID] = c
			}
			continue
		}
		if err != nil {
			reasons = append(reasons, err)
			if members != nil && members[0] == candidate.ID {
				skippedFirst = true
			}
			continue
		}
		candidate.EstimatedTokens = estimateFor(q.messages, provider)
		rc.EstimatedTokens = max(rc.EstimatedTokens, candidate.EstimatedTokens)
		rc.Candidates = append(rc.Candidates, candidate)
		p.candidates[candidate.ID] = candidate
		p.providers[candidate.ID] = provider
		p.compiled[candidate.ID] = c
	}
	return skippedFirst, reasons
}

// estimateFor approximates the prompt tokens of messages on the offering
// provider serves, or flat when it reports none.
func estimateFor(messages []types.Message, provider types.Provider) int {
	if o, ok := convert.Target(provider); ok {
		return types.EstimateTokensFor(messages, &o)
	}
	return types.EstimateTokens(messages)
}

// members returns the profile IDs a request may use: the pinned group, or
// the default group when nothing is pinned. Nil means every profile. A pin
// naming a single profile keeps every profile reachable for failover.
func (r *Router) members(pin string) ([]types.ProfileID, string) {
	if g := r.cfg.Groups[types.PresetName(pin)]; g != nil {
		return g, pin
	}
	if pin == "" && r.cfg.DefaultGroup != "" {
		return r.cfg.Groups[r.cfg.DefaultGroup], string(r.cfg.DefaultGroup)
	}
	return nil, ""
}

// groupOrder keeps a policy's order but restricted to the group, so a
// group's failover order is exactly its declared chain when the policy
// follows configuration order.
func groupOrder(order, members []types.ProfileID) []types.ProfileID {
	out := make([]types.ProfileID, 0, len(order))
	for _, id := range order {
		if slices.Contains(members, id) {
			out = append(out, id)
		}
	}
	return out
}

func moveFirst(order []types.ProfileID, id types.ProfileID) []types.ProfileID {
	out := []types.ProfileID{id}
	for _, o := range order {
		if o != id {
			out = append(out, o)
		}
	}
	return out
}

// outcome is what relay learned about one request.
type outcome struct {
	served     types.ProfileID // profile whose stream completed, empty if none
	last       types.ProfileID // last profile attempted
	lastFailed bool            // the last attempt failed with a failover-eligible error
	homeFailed bool            // the sticky profile was attempted and failed
	usage      types.UsageDelta
}

//nolint:gocyclo // a single pass over a stream or loop state; splitting it would scatter shared state
func (s *Session) relay(ctx context.Context, out chan<- types.Delta, p plan, q request) {
	send := func(d types.Delta) bool {
		select {
		case out <- d:
			return true
		case <-ctx.Done():
			return false
		}
	}
	var res outcome
	defer func() {
		if res.last == "" || (ctx.Err() != nil && res.served == "") {
			return
		}
		s.shared.mu.Lock()
		s.shared.state.record(s.router.cfg, p, res)
		s.shared.mu.Unlock()
	}()
	failoverOn := s.router.cfg.FailoverOn
	var failures []error
	order, reason := p.order, p.reason
	for len(order) > 0 {
		if ctx.Err() != nil {
			return
		}
		id := order[0]
		order = order[1:]
		provider := p.providers[id]
		res.last = id
		if !send(s.routeDelta(id, provider, p.compiled[id], reason)) {
			return
		}
		s.shared.mu.Lock()
		if s.shared.sent == nil {
			s.shared.sent = map[types.ProfileID]types.RequestOptions{}
		}
		s.shared.sent[id] = p.compiled[id].opts.Clone()
		s.shared.mu.Unlock()
		attemptCtx, cancel := context.WithCancel(ctx)
		src, err := q.call(attemptCtx, provider)
		if err == nil && src == nil {
			err = errors.New("provider returned a nil stream")
		}
		committed := false
		var usage types.UsageDelta
		// held keeps the metadata deltas (usage, nested routes) that arrive
		// before the attempt's first output. They are forwarded once output
		// arrives or the stream completes, and dropped on failover, so the
		// caller never sees usage from two rate cards for one call.
		var held []types.Delta
		flush := func() bool {
			for _, h := range held {
				if !send(h) {
					return false
				}
			}
			held = nil
			return true
		}
		if err == nil {
		read:
			for {
				select {
				case <-ctx.Done():
					cancel()
					go drain(src)
					return
				case d, ok := <-src:
					if !ok {
						cancel()
						res.served, res.lastFailed, res.usage = id, false, usage
						flush()
						return
					}
					if failure, ok := d.(types.ErrorDelta); ok {
						err = failure.Error
						if err == nil {
							err = errors.New("provider emitted an empty error")
						}
						cancel()
						go drain(src)
						break read
					}
					if _, terminal := d.(types.DoneDelta); terminal {
						continue // channel closure is authoritative
					}
					switch v := d.(type) {
					case types.UsageDelta:
						usage = usage.Merge(v)
						if !committed {
							held = append(held, d)
							continue
						}
					case types.RouteDelta:
						if !committed {
							held = append(held, d)
							continue
						}
					case types.ConversionDelta:
						// A conversion's cost is real whether or not the
						// attempt serves: it is forwarded at once, never held
						// or dropped, and does not commit the attempt.
						v.Profile = string(id)
						if !send(v) {
							cancel()
							go drain(src)
							return
						}
						continue
					}
					// Output commits the attempt: replaying it on another
					// profile would duplicate what the caller has seen. Usage
					// alone does not, because adapters such as Anthropic's
					// report usage when the message starts, before any output,
					// and the most common transient failure follows it.
					committed = true
					if !flush() || !send(d) {
						cancel()
						go drain(src)
						return
					}
				}
			}
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		eligible := failoverOn(err)
		res.lastFailed = eligible
		if id == p.home {
			res.homeFailed = res.homeFailed || eligible
		}
		failures = append(failures, fmt.Errorf("profile %s: %w", id, err))
		if committed || !eligible || p.hardLocked {
			// The request ends here, so usage held from this attempt is
			// real spend on the profile that failed: report it.
			if flush() {
				send(types.ErrorDelta{Error: ended(err, failures)})
			}
			return
		}
		order, reason = reroute(order, p.candidates[id], p.candidates, err)
	}
	send(types.ErrorDelta{Error: &types.FallbackError{Errors: failures}})
}

// ended is the error a request reports when it stops on err, the failure of
// its last attempt. After a single attempt it is err itself. After earlier
// attempts failed over it is a *FallbackError with every attempt's failure,
// so a caller can still see an earlier failure that was transient; the chain
// unwraps to the last attempt, so errors.Is, errors.As and KindOf answer as
// they do for err.
func ended(err error, failures []error) error {
	if len(failures) < 2 {
		return err
	}
	return &types.FallbackError{Errors: failures}
}

// reroute filters the remaining order by the class of the failure. A
// context-length failure only moves to a larger declared context window,
// largest first, and a content-filter refusal only moves to a different
// provider. Any other failover-eligible error keeps the order.
func reroute(order []types.ProfileID, failed Candidate, candidates map[types.ProfileID]Candidate, err error) ([]types.ProfileID, string) {
	switch {
	case types.IsContextLength(err):
		window := failed.Capabilities.ContextWindow
		var out []types.ProfileID
		for _, id := range order {
			if w := candidates[id].Capabilities.ContextWindow; window > 0 && w > window {
				out = append(out, id)
			}
		}
		slices.SortStableFunc(out, func(a, b types.ProfileID) int {
			return candidates[b].Capabilities.ContextWindow - candidates[a].Capabilities.ContextWindow
		})
		return out, ReasonContextLength
	case types.IsContentFilter(err):
		var out []types.ProfileID
		for _, id := range order {
			if candidates[id].Capabilities.Provider != failed.Capabilities.Provider {
				out = append(out, id)
			}
		}
		return out, ReasonContentFilter
	default:
		return order, ReasonFailover
	}
}

func drain(src <-chan types.Delta) {
	for range src {
	}
}

// routeDelta describes one attempt, including the effective options the
// adapter sends for it and how its dials compiled.
func (s *Session) routeDelta(id types.ProfileID, provider types.Provider, c compiled, reason string) types.RouteDelta {
	// The profile's provider is usually decorated (retry, attempt deadline);
	// the route names the adapter underneath, the vendor that served.
	d := types.RouteDelta{Profile: string(id), Provider: wrapper.InnermostName(provider), Model: types.ProviderModel(provider), Reason: reason}
	for _, prof := range s.router.cfg.Profiles {
		if prof.ID == id {
			d.Preset, d.ConfigHash, d.CatalogRevision = string(prof.Preset), prof.ConfigHash, prof.CatalogRevision
			break
		}
	}
	if _, ok := provider.(types.OptionsReporter); ok {
		opts := c.opts.Clone()
		d.Options = &opts
	}
	if c.report != nil {
		r := c.report.Clone()
		d.Dials = &r
	}
	if c.conversions != nil {
		r := c.conversions.Clone()
		d.Conversions = &r
	}
	return d
}
