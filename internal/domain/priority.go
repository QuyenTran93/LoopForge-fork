package domain

import "strings"

// Priority ranks order every queue that starts work for a requirement: the
// scheduled-job dispatch order, run admission and runner task claims. A higher
// rank goes first; equal ranks keep their arrival order.
const (
	PriorityRankNone   = 0
	PriorityRankMedium = 1
	PriorityRankHigh   = 2
	PriorityRankUrgent = 3
)

// PreemptingPriorityRank is the lowest rank whose queued run may ask a
// lower-ranked running run to yield its slot at the next node boundary.
const PreemptingPriorityRank = PriorityRankUrgent

// MaxRunYields bounds how often one run gives up its slot, so a run is never
// pushed back indefinitely by a stream of urgent requirements.
const MaxRunYields = 2

// Run events of the yield protocol.
const (
	// RunEventYieldRequested: a queued higher-rank run asked this run to give
	// up its slot once its active nodes finish.
	RunEventYieldRequested = "run.yield_requested"
	// RunEventYielded: the run went back to the queue at a node boundary.
	RunEventYielded = "run.yielded"
	// RunEventSlotReleased: a stopped run (human gate, paused or failed) gave
	// its slot to a queued higher-rank run; continuing it queues it again.
	RunEventSlotReleased = "run.slot_released"
	// RunEventResumedAfterYield: a yielded run obtained a slot again.
	RunEventResumedAfterYield = "run.resumed_after_yield"
)

// IssuePriorityRank maps an issue priority to its queue rank. Unknown and
// low priorities rank lowest.
func IssuePriorityRank(priority string) int {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "urgent":
		return PriorityRankUrgent
	case "high":
		return PriorityRankHigh
	case "medium":
		return PriorityRankMedium
	default:
		return PriorityRankNone
	}
}

// PriorityRank is the issue's queue rank.
func (i Issue) PriorityRank() int { return IssuePriorityRank(i.Priority) }

// Preempting reports whether a run of this rank may ask others to yield.
func Preempting(rank int) bool { return rank >= PreemptingPriorityRank }
