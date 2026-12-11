package event

// System types: what a host announces about its own records, so the
// consumers that act on them start the same way an ingress event starts a
// run. Each body carries ids, never what a person wrote: a handler reads the
// record from the host's store, as far as its own reader may.
const (
	// TypeSessionStarted announces a session a host made.
	TypeSessionStarted = "session.started.v1"
	// TypeSessionSummaryDue announces a session whose oldest turns were
	// folded into an extract that a summary should replace.
	TypeSessionSummaryDue = "session.summary_due.v1"
	// TypeAlertOpened announces an alert that opened.
	TypeAlertOpened = "alert.opened.v1"
)

// SessionStarted is the body of session.started.v1.
type SessionStarted struct {
	// Session is the host's id of the session.
	Session string `json:"session"`
	// Project is the project it was started in, empty for the workspace.
	Project string `json:"project,omitempty"`
	// Agent answers in it.
	Agent string `json:"agent,omitempty"`
	// Actor started it.
	Actor Actor `json:"actor,omitzero"`
	// Parent is the session or place it was started from, when it was.
	Parent string `json:"parent,omitempty"`
}

// SessionSummaryDue is the body of session.summary_due.v1.
type SessionSummaryDue struct {
	// Session is the host's id of the session.
	Session string `json:"session"`
	// Project is its project, empty for the workspace.
	Project string `json:"project,omitempty"`
	// Turn is the run whose history kept the extract.
	Turn string `json:"turn"`
	// Through is the last message the extract covers, when the host says.
	Through string `json:"through,omitempty"`
}

// AlertOpened is the body of alert.opened.v1.
type AlertOpened struct {
	// Alert is the host's id of the alert.
	Alert string `json:"alert"`
	// Kind and Severity are the host's words for what it is and how bad.
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	// Rule raised it, when a rule did.
	Rule string `json:"rule,omitempty"`
	// Project, Session, Run and Agent are where it was raised, when known.
	Project string `json:"project,omitempty"`
	Session string `json:"session,omitempty"`
	Run     string `json:"run,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

// Type implements Body.
func (SessionStarted) Type() string { return TypeSessionStarted }

// Type implements Body.
func (SessionSummaryDue) Type() string { return TypeSessionSummaryDue }

// Type implements Body.
func (AlertOpened) Type() string { return TypeAlertOpened }

func (SessionStarted) isBody()    {}
func (SessionSummaryDue) isBody() {}
func (AlertOpened) isBody()       {}

func init() {
	// Ids and a host's own words, nothing a person wrote: none is
	// sensitive.
	Register(Entry{Type: TypeSessionStarted, New: func() Body { return new(SessionStarted) },
		Render: render(func(_ Envelope, b SessionStarted) string {
			s := line("session", b.Session, "started")
			if b.Project != "" {
				s = line(s, "in project", b.Project)
			}
			if b.Parent != "" {
				s = line(s, "from", b.Parent)
			}
			if b.Actor.ID != "" {
				s = line(s, "by", b.Actor.ID)
			}
			if b.Agent != "" {
				s = line(s, "for", b.Agent)
			}
			return s
		})})
	Register(Entry{Type: TypeSessionSummaryDue, New: func() Body { return new(SessionSummaryDue) },
		Render: render(func(_ Envelope, b SessionSummaryDue) string {
			s := line("session", b.Session, "is due a summary after turn", b.Turn)
			if b.Through != "" {
				s = line(s, "through message", b.Through)
			}
			return s
		})})
	Register(Entry{Type: TypeAlertOpened, New: func() Body { return new(AlertOpened) },
		Render: render(func(_ Envelope, b AlertOpened) string {
			s := line("alert", b.Alert, "opened:", b.Kind+",", b.Severity)
			for _, kv := range [][2]string{{"rule", b.Rule}, {"project", b.Project}, {"session", b.Session}, {"run", b.Run}, {"agent", b.Agent}} {
				if kv[1] != "" {
					s = line(s+",", kv[0], kv[1])
				}
			}
			return s
		})})
}
