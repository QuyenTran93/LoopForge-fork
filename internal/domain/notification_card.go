package domain

import "time"

// Gate card outcomes (GateCardResolution.Outcome).
const (
	CardOutcomeApproved   = "approved"
	CardOutcomeReworked   = "reworked"
	CardOutcomeRetried    = "retried"
	CardOutcomePassed     = "passed"
	CardOutcomeDeclined   = "declined"
	CardOutcomeCancelled  = "cancelled"
	CardOutcomeRewound    = "rewound"
	CardOutcomeFinished   = "finished"
	CardOutcomePaused     = "paused"
	CardOutcomeResumed    = "resumed"
	CardOutcomeSuperseded = "superseded"
)

// GateCardResolution is what closed the gate an action card asked about:
// the outcome, who decided it and the run language the card text uses.
type GateCardResolution struct {
	Outcome   string    `json:"outcome"`
	Actor     RunActor  `json:"actor"`
	EventType string    `json:"eventType,omitempty"`
	Language  string    `json:"language,omitempty"`
	At        time.Time `json:"at"`
}

// cardOutcomeByEvent maps the run events that decide a gate to the outcome
// an action card shows. Other events leave a stale card "superseded".
var cardOutcomeByEvent = map[string]string{
	"gate.approved":           CardOutcomeApproved,
	"gate.auto_approved":      CardOutcomeApproved,
	"gate.rejected":           CardOutcomeReworked,
	"node.retry_requested":    CardOutcomeRetried,
	"node.passed":             CardOutcomePassed,
	"agent.turns.declined":    CardOutcomeDeclined,
	"run.cancelled":           CardOutcomeCancelled,
	"run.rewound_for_refresh": CardOutcomeRewound,
	"run.succeeded":           CardOutcomeFinished,
	"run.failed":              CardOutcomeFinished,
	"run.paused":              CardOutcomePaused,
	"run.resumed":             CardOutcomeResumed,
}

// CardOutcomeForEvent is the card outcome a run event decides, or "".
func CardOutcomeForEvent(eventType string) string {
	return cardOutcomeByEvent[eventType]
}

// ActionCardStale reports whether the node an action card (waiting or failed
// delivery) refers to no longer needs that action: the run finished, the node
// is gone, it left the notified status, or a newer attempt/rework started.
// Deliveries that are not action cards are never stale.
func ActionCardStale(run Run, d NotificationDelivery) bool {
	switch d.EventType {
	case "waiting", NotificationEventWaitingReminder, "failed":
	default:
		return false
	}
	node := run.Nodes[d.NodeID]
	if node == nil || node.Attempt != d.Attempt || node.ReworkCount != d.ReworkCount {
		return true
	}
	if d.EventType == "failed" {
		return node.Status != "failed" || run.Status == "cancelled"
	}
	if d.EventType == NotificationEventWaitingReminder && !run.AcceptsApproval() {
		return true
	}
	return TerminalRunStatus(run.Status) || node.Status != "waiting_approval"
}

// ResolveActionCard derives the resolution of a stale card from the events
// of one run write: the newest gate-deciding event of the card's node or of
// the whole run. Without one the card is superseded, attributed to the
// newest event that names an actor, else to the engine.
func ResolveActionCard(run Run, d NotificationDelivery, events []RunEvent) GateCardResolution {
	res := GateCardResolution{Outcome: CardOutcomeSuperseded, Actor: EngineActor(), Language: run.ExecutionContext.Language, At: time.Now().UTC()}
	var fallback *RunActor
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.NodeID != "" && ev.NodeID != d.NodeID {
			if fallback == nil && ev.Actor != nil {
				fallback = ev.Actor
			}
			continue
		}
		if outcome := CardOutcomeForEvent(ev.Type); outcome != "" {
			res.Outcome, res.EventType = outcome, ev.Type
			if ev.Actor != nil && ev.Actor.Kind != "" {
				res.Actor = *ev.Actor
			}
			if !ev.Timestamp.IsZero() {
				res.At = ev.Timestamp.UTC()
			}
			return res
		}
		if fallback == nil && ev.Actor != nil {
			fallback = ev.Actor
		}
	}
	if fallback != nil && fallback.Kind != "" {
		res.Actor = *fallback
	}
	return res
}
