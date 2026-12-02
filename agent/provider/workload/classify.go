package workload

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/urmzd/saige/agent/types"
)

// Error is a failure to obtain an identity token from a Source. It carries
// the kind that tells a caller what went wrong, so retry and fallback act on
// the cause. It implements types.KindReporter. Its message never holds a
// token.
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

// statusKind maps the status of a token server's refusal to a kind. A 400 is
// auth only when badRequestIsAuth: the OAuth exchange answers 400 for an
// invalid_grant, which means the platform's identity is refused, while a
// metadata server answers 400 for a request the caller built wrongly.
func statusKind(status int, badRequestIsAuth bool) types.ErrorKind {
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

// exchangeStatus matches how the provider SDKs report a refused exchange.
// Neither SDK exports a typed error for every case, so the status is read
// from the message; tests pin the wording.
var exchangeStatus = regexp.MustCompile(
	`oauth token request failed \(status (\d{3})\)` + // anthropic-sdk-go
		`|OAuth error \(status (\d{3})\)` + // openai-go, 400/401/403
		`|token exchange failed with status (\d{3})`) // openai-go, any other status

// exchangeTransport marks an error from sending the exchange request.
var exchangeTransport = regexp.MustCompile(`token exchange request failed|failed to exchange token`)

// Classify says what went wrong in an identity token exchange that a
// provider SDK reported, or in a Source that failed inside it. It returns
// the kind, the HTTP status (0 if none), and false when err is not a token
// exchange failure, so the caller classifies it as it would any other error.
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
// Any other exchange status is permanent. Malformed configuration never
// reaches the exchange: the adapters refuse it when they are built.
func Classify(err error) (kind types.ErrorKind, status int, ok bool) {
	if err == nil {
		return 0, 0, false
	}
	var we *Error
	if errors.As(err, &we) {
		return we.Kind, we.Status, true
	}
	if m := exchangeStatus.FindStringSubmatch(err.Error()); m != nil {
		for _, s := range m[1:] {
			if s != "" {
				status, _ = strconv.Atoi(s)
				return statusKind(status, true), status, true
			}
		}
	}
	if exchangeTransport.MatchString(err.Error()) && !errors.Is(err, context.Canceled) {
		if _, transport := types.ClassifyTransportError(err); transport {
			return types.ErrorKindUnavailable, 0, true
		}
	}
	return 0, 0, false
}
