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
	omQuarantinedElsewhere    oldMasterRead = iota // row 1
	omUnreadable                                   // row 2
	omQuarantinedForCandidate                      // row 3
	omWritable                                     // row 4
	omBothOn                                       // row 5
	omAppsOnly                                     // row 6
)

// sentIn is everything the table looks at.
type sentIn struct {
	Planned       bool
	OldMaster     oldMasterRead
	Proved        bool // OpenProved, candidate pinned master, or a 0.2.0 candidate agent
	Evidence      bool // Perilaku 3: the old master was opened after the send
	CandidatePin  string
	CandidateOld  bool  // candidate agent 0.2.0 or flagged "needs upgrade"
	LockStanding  *bool // the old master agent's PromoteLockStanding; nil counts as standing
	OnlyMasterHas int   // transactions the master holds and the candidate lacks; -1 unknown
	OnlyCandHas   int   // the other way; -1 unknown
}

// sentBox is the id of the box the job page shows: "", "P143", "P143t",
// "P143u" or "P143k".
type sentBox string

const (
	boxNone sentBox = ""
	boxAsk  sentBox = "P143"
	boxNoOp sentBox = "P143t"
	boxUnrd sentBox = "P143u"
	boxHold sentBox = "P143k"
)

// sentDecision is the answer: text ids and offered actions only.
type sentDecision struct {
	Superseded bool // row 1: the existing "digantikan" refusal answers; nothing else is set
	Box        sentBox
	Evidence   string // "P143a".."P143e"; "" without a box
	Continue   bool   // "Teruskan promote" offered
	Cancel     bool   // "Batalkan promote" offered
	NoCancel   string // "P143p","P143v","P143w","P143q","P143m"; "" when offered or not applicable
	// (P143w has two forms; the caller picks by LockStanding true or nil)
	Send   bool // no box: mysql.promote is sent as today
	Notice bool // P181 shown on the job page before the send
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

	case omUnreadable:
		if in.Evidence {
			return sentDecision{Box: boxUnrd, Continue: true, NoCancel: "P143m"}
		}
		return sentDecision{Send: true}

	case omQuarantinedForCandidate, omBothOn, omAppsOnly:
		// The old master holds transactions the candidate lacks: planned
		// always, emergency only with evidence (the emergency's difference
		// was accepted when it was decided). An unknown count may hold some.
		if (in.Planned || in.Evidence) && in.OnlyMasterHas != 0 {
			return sentDecision{Box: boxHold, Continue: true, NoCancel: "P143q"}
		}
		return sentDecision{Send: true}

	case omWritable:
		if !proved {
			d := sentDecision{Box: boxNoOp, Evidence: evidenceNoOp(in)}
			d.Cancel, d.NoCancel = cancelOffer(in, false)
			return d
		}
		if in.Planned || in.Evidence || plainAsks {
			d := sentDecision{Box: boxAsk, Evidence: evidenceAsk(in), Continue: true}
			d.Cancel, d.NoCancel = cancelOffer(in, true)
			return d
		}
		return sentDecision{Send: true, Notice: true}
	}

	// A value outside the table: nothing is sent and nothing is offered; the
	// existing refusal answers, as in row 1.
	return sentDecision{Superseded: true}
}

// cancelOffer says whether "Batalkan promote" is offered in box P143 (asks)
// or P143t, and when it is not, which sentence takes its place (Perilaku 6):
// the candidate must still be pinned replica, its agent a panel version, and
// the old master's agent must report no promote lock standing (nil counts as
// standing). Only reached with the old master writable.
func cancelOffer(in sentIn, asks bool) (bool, string) {
	switch {
	case in.CandidatePin == "master" && asks:
		return false, "P143p"
	case in.CandidateOld && asks:
		return false, "P143v"
	case in.LockStanding == nil || *in.LockStanding:
		return false, "P143w"
	case in.CandidatePin != "replica":
		// Not covered by the design: a pin that is neither replica nor
		// master. The cancel is withheld and the pin sentence is named.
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
	// Identical sets: the design has no sentence for this cell.
	return ""
}

// evidenceNoOp is the evidence sentence of box P143t: P143a when only the
// master holds the difference, P143d when it cannot be compared, otherwise
// P143e.
func evidenceNoOp(in sentIn) string {
	m, c := in.OnlyMasterHas, in.OnlyCandHas
	switch {
	case m < 0 || c < 0:
		return "P143d"
	case m > 0 && c == 0:
		return "P143a"
	}
	return "P143e"
}
