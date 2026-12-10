package orchestrator

// The decision table for a promote that was sent to the candidate and is not
// finished, when the candidate now reads writable (design item 3, Perilaku 4,
// 6 and 10). Pure: it reads nothing, sends nothing and renders nothing. It
// returns text ids and the actions offered; the caller (the resume path and
// the job page) composes the input and uses the answer.

// oldMasterRead is what the panel read about the old master, one value per
// row of the table, in the order the rows are read.
type oldMasterRead int

const (
	omUnset                   oldMasterRead = iota // 0: not filled in; not a row (Invalid)
	omQuarantinedElsewhere                         // row 1
	omUnreadable                                   // row 2
	omQuarantinedForCandidate                      // row 3
	omWritable                                     // row 4
	omBothOn                                       // row 5
	omAppsOnly                                     // row 6
	// omQuarantinedUnmatched: the old master is pinned quarantined with a
	// source that is not the candidate (empty, another spelling the panel
	// cannot match, or another server), and the store holds no newer
	// promotion of the topology. Not row 1: nothing says the promote was
	// replaced.
	omQuarantinedUnmatched
)

// sentIn is everything the table looks at.
type sentIn struct {
	Planned      bool
	OldMaster    oldMasterRead
	Proved       bool   // OpenProved, candidate pinned master, or a 0.2.0 candidate agent
	Evidence     bool   // Perilaku 3: the old master was opened after the send
	CandidatePin string // "master", "replica", "quarantined", "unassigned": a live report's word;
	// "": a live report says the pin cannot be used. With no live word on
	// the pin the caller passes "replica" (D16b): the agent decides.
	CandidateOld  bool  // candidate agent 0.2.0 or flagged "needs upgrade"
	LockStanding  *bool // the old master agent's PromoteLockStanding; nil counts as standing
	OnlyMasterHas int   // transactions the master holds and the candidate lacks; -1 unknown
	OnlyCandHas   int   // the other way; -1 unknown
}

// sentBox is the id of the box the job page shows: "", "P143", "P143t",
// "P143u" or "P143k".
type sentBox string

const (
	boxAsk  sentBox = "P143"
	boxNoOp sentBox = "P143t"
	boxUnrd sentBox = "P143u"
	boxHold sentBox = "P143k"
)

// sentDecision is the answer: text ids and offered actions only.
type sentDecision struct {
	Invalid    bool // OldMaster is not one of the six rows (a panel fault): nothing else is set
	Superseded bool // row 1: the existing "digantikan" refusal answers; nothing else is set
	// Unmatched: the old master's quarantine source is not the candidate and
	// no newer promotion exists (P291): no box action, nothing is sent; the
	// text names the pin as read and the root command that repairs it.
	Unmatched bool
	Box       sentBox
	Evidence  string // "P143a".."P143e", "P195"; "" without a box and in boxes P143k, P143u
	Continue  bool   // "Teruskan promote" offered
	Cancel    bool   // "Batalkan promote" offered
	NoCancel  string // "P196","P143p","P143v","P143w","P143q","P143m"; "" when offered or not applicable
	// (P143w has two forms; the caller picks by LockStanding true or nil.
	// P196 has two forms; the caller picks by CandidatePin; with P196
	// neither action is offered.)
	Send   bool // no box: mysql.promote is sent as today
	Notice bool // P181 shown on the job page before the send; never with a pin that gets P196
}

// plainEmergencyAsks is the owner's choice for ONE cell: old master
// writable (row 4), opening proved, emergency promote without evidence.
// false (ruling R114-5, the default): the promote is sent as today, with
// notice P181. true: box P143 as for a planned promote, no notice.
// decideSent reads it in exactly one condition.
const plainEmergencyAsks = false

// decideSent is the table of Perilaku 4: pure, first matching row.
func decideSent(in sentIn) sentDecision {
	return decideSentWith(in, plainEmergencyAsks)
}

// decideSentWith is decideSent with the owner's choice passed in, so both
// branches of the one cell it governs can be tested.
func decideSentWith(in sentIn, plainAsks bool) sentDecision {
	// Perilaku 10: a candidate pinned master, or an agent that is 0.2.0 or
	// flagged "needs upgrade", counts as proved; the caller sets Proved for
	// them, and this repeats it so a missed field cannot reach box P143t,
	// where the box has no "Teruskan promote".
	proved := in.Proved || in.CandidateOld || in.CandidatePin == "master"

	switch in.OldMaster {
	case omQuarantinedElsewhere:
		return sentDecision{Superseded: true}

	case omQuarantinedUnmatched:
		return sentDecision{Unmatched: true}

	case omUnreadable:
		if in.Evidence {
			return pinGuard(in, sentDecision{Box: boxUnrd, Continue: true, NoCancel: "P143m"})
		}
		return sentDecision{Send: true}

	case omQuarantinedForCandidate, omBothOn, omAppsOnly:
		// Row 6, not proved: never a box. An unproved candidate is continued
		// by the agent only when the old master answers with both flags ON
		// or not at all; locked for applications only, the agent refuses
		// from wherever the command comes, so "Teruskan promote" would only
		// be refused, each time with a password. Sent; the agent answers.
		if in.OldMaster == omAppsOnly && !proved {
			return sentDecision{Send: true}
		}
		// The old master holds transactions the candidate lacks: planned
		// always, emergency only with evidence (the emergency's difference
		// was accepted when it was decided). An unknown count may hold some.
		if (in.Planned || in.Evidence) && in.OnlyMasterHas != 0 {
			return pinGuard(in, sentDecision{Box: boxHold, Continue: true, NoCancel: "P143q"})
		}
		return sentDecision{Send: true}

	case omWritable:
		if !proved {
			d := sentDecision{Box: boxNoOp, Evidence: evidenceNoOp(in)}
			d.Cancel, d.NoCancel = cancelOffer(in, false)
			return d
		}
		if in.Planned || in.Evidence || plainAsks {
			d := sentDecision{Box: boxAsk, Evidence: evidenceAsk(in), Continue: !pinFixed(in)}
			d.Cancel, d.NoCancel = cancelOffer(in, true)
			return d
		}
		// P181 says "Ulangi" finishes the promote; with a pin that gets P196
		// the agent refuses, so the notice would be untrue.
		return sentDecision{Send: true, Notice: !pinFixed(in)}
	}

	// omUnset or a value outside the table: a panel fault. Nothing is sent,
	// no box, no action; it is not row 1, whose refusal would be untrue here.
	return sentDecision{Invalid: true}
}

// pinFixed reports a candidate pin that is neither replica nor master, read
// by an agent of the panel's version: the agent refuses mysql.promote and the
// hold command on such a pin, so no button is offered in any box (P196). An
// old agent keeps following the table.
func pinFixed(in sentIn) bool {
	return in.CandidatePin != "replica" && in.CandidatePin != "master" && !in.CandidateOld
}

// pinGuard applies P196 to a box: neither action is offered.
func pinGuard(in sentIn, d sentDecision) sentDecision {
	if pinFixed(in) {
		d.Continue, d.Cancel, d.NoCancel = false, false, "P196"
	}
	return d
}

// cancelOffer says whether "Batalkan promote" is offered in box P143 (asks)
// or P143t, and when it is not, the one sentence that takes its place: the
// first match of P143p (P143 only: pin master), P143v (P143 only: old agent),
// P196 (pin neither replica nor master), P143w (promote lock standing, nil
// counts as standing). Only reached with the old master writable.
func cancelOffer(in sentIn, asks bool) (bool, string) {
	switch {
	case asks && in.CandidatePin == "master":
		return false, "P143p"
	case asks && in.CandidateOld:
		return false, "P143v"
	case pinFixed(in):
		return false, "P196"
	case in.LockStanding == nil || *in.LockStanding:
		return false, "P143w"
	case in.CandidatePin != "replica":
		// Only reachable for a pin that is master outside P143, which the
		// proved rule keeps out of P143t; withhold the cancel.
		return false, "P143p"
	}
	return true, ""
}

// evidenceAsk is the evidence sentence of box P143.
func evidenceAsk(in sentIn) string {
	m, c := in.OnlyMasterHas, in.OnlyCandHas
	switch {
	case m < 0 || c < 0:
		return "P143d"
	case m > 0 && c > 0:
		return "P143c"
	case m > 0:
		return "P143a"
	case c > 0:
		return "P143b"
	}
	// Identical sets: none of P143a to P143d is true here.
	return "P195"
}

// evidenceNoOp is the evidence sentence of box P143t: P143a when only the
// master holds the difference, P143d when it cannot be compared, otherwise
// P143e (the candidate holds a difference); P195 for identical sets.
func evidenceNoOp(in sentIn) string {
	m, c := in.OnlyMasterHas, in.OnlyCandHas
	switch {
	case m < 0 || c < 0:
		return "P143d"
	case m > 0 && c == 0:
		return "P143a"
	case m == 0 && c == 0:
		return "P195"
	}
	return "P143e"
}
