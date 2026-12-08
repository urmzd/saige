package workload

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/urmzd/humagen-sdk/agent/types"
)

// Error is a failure to obtain or exchange a workload identity token. It
// carries the kind that tells a caller what went wrong, so retry and fallback
// act on the cause. It implements types.KindReporter. Its message never holds
// a token.
type Error struct {
	// Kind is the cause: auth for a refused identity, unavailable for a
	// server that is down or unreachable, rate_limit for a throttled one.
	Kind types.ErrorKind
	// Status is the HTTP status the server answered with, 0 if none.
	Status int
	// Err is the underlying error.
	Err error
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

// ErrorKind implements types.KindReporter.
func (e *Error) ErrorKind() types.ErrorKind { return e.Kind }

// RetriedExchangeError reports an identity failure whose retry policy the
// provider SDK already applied. It keeps the original cause available for
// classification and lets the embedding retry decorator return it directly.
type RetriedExchangeError struct{ Err error }

func (e *RetriedExchangeError) Error() string { return e.Err.Error() }

func (e *RetriedExchangeError) Unwrap() error { return e.Err }

// StatusKind maps the status of a token server's refusal to a kind. A 400
// is auth only when badRequestIsAuth: the OAuth exchange answers 400 for an
// invalid_grant, which means the platform's identity is refused, while a
// metadata server answers 400 for a request the caller built wrongly.
func StatusKind(status int, badRequestIsAuth bool) types.ErrorKind {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden,
		status == http.StatusBadRequest && badRequestIsAuth:
		return types.ErrorKindAuth
	case status == http.StatusTooManyRequests:
		return types.ErrorKindRateLimit
	case status == http.StatusRequestTimeout, status >= 500 && status < 600:
		return types.ErrorKindUnavailable
	default:
		return types.ErrorKindPermanent
	}
}

// anthropicExchange matches how anthropic-sdk-go reports a refused exchange.
// Its error type is internal, so the status is read from the message, which
// the SDK builds after "failed to get credentials token". A test pins it.
var anthropicExchange = regexp.MustCompile(`oauth token request failed \(status (\d{3})\)`)

// exchangeTransport marks an error from sending the exchange request.
var exchangeTransport = regexp.MustCompile(`token exchange request failed|failed to exchange token`)

// ClassifyTransport reports an exchange request that could not be sent or
// answered in time (a timeout, a reset, an unreachable server) as
// unavailable. It reports false for anything else and for cancellation.
func ClassifyTransport(err error) bool {
	if err == nil || !exchangeTransport.MatchString(err.Error()) {
		return false
	}
	_, ok := types.ClassifyTransportError(err)
	return ok
}

// ClassifyAnthropic says what went wrong in an Anthropic identity token
// exchange, or in a Source that failed inside it. It returns the kind, the
// HTTP status (0 if none), and false when err is not such a failure. Call
// it only for errors of an adapter that uses a workload identity.
//
//	exchange 400, 401, 403   auth
//	exchange 429             rate_limit
//	exchange 408, 5xx        unavailable
//	exchange timeout, reset  unavailable
//	metadata 401, 403        auth
//	metadata 429             rate_limit
//	metadata 408, 5xx        unavailable
//	metadata unreachable     unavailable
//
// Any other status is permanent. Malformed configuration never reaches the
// exchange: the adapters refuse it when they are built. OpenAI's exchange is
// classified in package openai, which can read its SDK's typed error.
func ClassifyAnthropic(err error) (kind types.ErrorKind, status int, ok bool) {
	if err == nil {
		return 0, 0, false
	}
	var we *Error
	if errors.As(err, &we) {
		return we.Kind, we.Status, true
	}
	if m := anthropicExchange.FindStringSubmatch(err.Error()); m != nil {
		status, _ = strconv.Atoi(m[1])
		return StatusKind(status, true), status, true
	}
	if ClassifyTransport(err) {
		return types.ErrorKindUnavailable, 0, true
	}
	return 0, 0, false
}
