package orchestrator

import (
	"fmt"
	"testing"
)

func boolPtr(b bool) *bool { return &b }

// kind of promote and evidence, as the rows of the table are read:
//
//	P  planned, no evidence
//	PV planned, with evidence (Perilaku 3)
//	E  emergency, no evidence
//	V  emergency, with evidence
type sentKind string

const (
	kindP  sentKind = "P"
	kindPV sentKind = "PV"
	kindE  sentKind = "E"
	kindV  sentKind = "V"
)

// cellIn builds the input of one cell: candidate pinned replica, new agent,
// the old master's agent reports no promote lock, the old master alone holds
// transactions (so the evidence sentence is P143a).
func cellIn(om oldMasterRead, proved bool, k sentKind) sentIn {
	return sentIn{
		Planned:       k == kindP || k == kindPV,
		OldMaster:     om,
		Proved:        proved,
		Evidence:      k == kindPV || k == kindV,
		CandidatePin:  "replica",
		LockStanding:  boolPtr(false),
		OnlyMasterHas: 2,
		OnlyCandHas:   0,
	}
}

var (
	wantSuperseded = sentDecision{Superseded: true}
	wantSend       = sentDecision{Send: true}
	wantSendNotice = sentDecision{Send: true, Notice: true}
	wantK          = sentDecision{Box: "P143k", Continue: true, NoCancel: "P143q"}
	wantU          = sentDecision{Box: "P143u", Continue: true, NoCancel: "P143m"}
	wantBox        = sentDecision{Box: "P143", Evidence: "P143a", Continue: true, Cancel: true}
	wantBoxT       = sentDecision{Box: "P143t", Evidence: "P143a", Cancel: true}
)

// TestDecideSentEveryCell reads side by side with the table of Perilaku 4:
// six rows, two columns (proved, not proved), three kinds of promote (planned,
// emergency without evidence, emergency with evidence; planned is also tried
// with evidence), then the same with the candidate's agent at 0.2.0.
func TestDecideSentEveryCell(t *testing.T) {
	type cell struct {
		row    string
		om     oldMasterRead
		proved bool
		kind   sentKind
		want   sentDecision
	}
	cells := []cell{
		// 1 quarantined for another server: the existing "digantikan" refusal answers.
		{"1", omQuarantinedElsewhere, true, kindP, wantSuperseded},
		{"1", omQuarantinedElsewhere, true, kindPV, wantSuperseded},
		{"1", omQuarantinedElsewhere, true, kindE, wantSuperseded},
		{"1", omQuarantinedElsewhere, true, kindV, wantSuperseded},
		{"1", omQuarantinedElsewhere, false, kindP, wantSuperseded},
		{"1", omQuarantinedElsewhere, false, kindPV, wantSuperseded},
		{"1", omQuarantinedElsewhere, false, kindE, wantSuperseded},
		{"1", omQuarantinedElsewhere, false, kindV, wantSuperseded},

		// 2 unreadable: no evidence sends; evidence asks P143u, only "Teruskan promote".
		{"2", omUnreadable, true, kindP, wantSend},
		{"2", omUnreadable, true, kindPV, wantU},
		{"2", omUnreadable, true, kindE, wantSend},
		{"2", omUnreadable, true, kindV, wantU},
		{"2", omUnreadable, false, kindP, wantSend},
		{"2", omUnreadable, false, kindPV, wantU},
		{"2", omUnreadable, false, kindE, wantSend},
		{"2", omUnreadable, false, kindV, wantU},

		// 3 quarantined for this candidate: sent; P143k first when it holds transactions
		// the candidate lacks (planned always, emergency only with evidence).
		{"3", omQuarantinedForCandidate, true, kindP, wantK},
		{"3", omQuarantinedForCandidate, true, kindPV, wantK},
		{"3", omQuarantinedForCandidate, true, kindE, wantSend},
		{"3", omQuarantinedForCandidate, true, kindV, wantK},
		{"3", omQuarantinedForCandidate, false, kindP, wantK},
		{"3", omQuarantinedForCandidate, false, kindPV, wantK},
		{"3", omQuarantinedForCandidate, false, kindE, wantSend},
		{"3", omQuarantinedForCandidate, false, kindV, wantK},

		// 4 writable: proved asks P143 (planned, or emergency with evidence), the plain
		// emergency is sent with P181; not proved is P143t whatever the kind.
		{"4", omWritable, true, kindP, wantBox},
		{"4", omWritable, true, kindPV, wantBox},
		{"4", omWritable, true, kindE, wantSendNotice},
		{"4", omWritable, true, kindV, wantBox},
		{"4", omWritable, false, kindP, wantBoxT},
		{"4", omWritable, false, kindPV, wantBoxT},
		{"4", omWritable, false, kindE, wantBoxT},
		{"4", omWritable, false, kindV, wantBoxT},

		// 5 both flags ON: as row 3.
		{"5", omBothOn, true, kindP, wantK},
		{"5", omBothOn, true, kindPV, wantK},
		{"5", omBothOn, true, kindE, wantSend},
		{"5", omBothOn, true, kindV, wantK},
		{"5", omBothOn, false, kindP, wantK},
		{"5", omBothOn, false, kindPV, wantK},
		{"5", omBothOn, false, kindE, wantSend},
		{"5", omBothOn, false, kindV, wantK},

		// 6 locked for applications only: proved as row 3; not proved never a box,
		// the promote is sent and the agent answers (no button in that column).
		{"6", omAppsOnly, true, kindP, wantK},
		{"6", omAppsOnly, true, kindPV, wantK},
		{"6", omAppsOnly, true, kindE, wantSend},
		{"6", omAppsOnly, true, kindV, wantK},
		{"6", omAppsOnly, false, kindP, wantSend},
		{"6", omAppsOnly, false, kindPV, wantSend},
		{"6", omAppsOnly, false, kindE, wantSend},
		{"6", omAppsOnly, false, kindV, wantSend},
	}
	for _, c := range cells {
		t.Run(fmt.Sprintf("row%s/proved=%v/%s", c.row, c.proved, c.kind), func(t *testing.T) {
			in := cellIn(c.om, c.proved, c.kind)
			if got := decideSentWith(in, false); got != c.want {
				t.Fatalf("new agent: got %+v want %+v", got, c.want)
			}
			// The candidate's agent is 0.2.0 or "needs upgrade": the caller sets Proved too.
			old := in
			old.CandidateOld = true
			old.Proved = true
			want := c.want
			if !c.proved {
				// An old agent is always proved, so the column is the proved one.
				for _, p := range cells {
					if p.row == c.row && p.proved && p.kind == c.kind {
						want = p.want
					}
				}
			}
			if want.Box == "P143" {
				want.Cancel = false
				want.NoCancel = "P143v"
			}
			if got := decideSentWith(old, false); got != want {
				t.Fatalf("old agent: got %+v want %+v", got, want)
			}
		})
	}
}

func TestDecideSentEvidenceSentences(t *testing.T) {
	// Columns of the table in the brief: m<0 or c<0, m>0 c>0, m>0 c=0, m=0 c>0, m=0 c=0.
	cols := []struct {
		name string
		m, c int
	}{
		{"unknown master", -1, 0},
		{"unknown candidate", 0, -1},
		{"both unknown", -1, -1},
		{"unknown with the other holding", 3, -1},
		{"both hold", 2, 3},
		{"only master", 2, 0},
		{"only candidate", 0, 2},
		{"identical", 0, 0},
	}
	want := map[sentBox][]string{
		//        unk    unk    unk    unk    both   m      c      same
		"P143":  {"P143d", "P143d", "P143d", "P143d", "P143c", "P143a", "P143b", "P195"},
		"P143t": {"P143d", "P143d", "P143d", "P143d", "P143e", "P143a", "P143e", "P195"},
		"P143k": {"", "", "", "", "", "", "", ""},
		"P143u": {"", "", "", "", "", "", "", ""},
	}
	setup := map[sentBox]struct {
		om     oldMasterRead
		proved bool
		kind   sentKind
	}{
		"P143":  {omWritable, true, kindPV},
		"P143t": {omWritable, false, kindPV},
		"P143k": {omBothOn, true, kindPV},
		"P143u": {omUnreadable, true, kindPV},
	}
	for box, row := range want {
		for i, col := range cols {
			t.Run(string(box)+"/"+col.name, func(t *testing.T) {
				su := setup[box]
				in := cellIn(su.om, su.proved, su.kind)
				in.OnlyMasterHas, in.OnlyCandHas = col.m, col.c
				if box == "P143k" && col.m == 0 {
					// P143k needs a master difference; the evidence cell is
					// still read through P143 and P143t only.
					t.Skip("no P143k box with nothing to hold back")
				}
				got := decideSentWith(in, false)
				if got.Box != box || got.Evidence != row[i] {
					t.Fatalf("got box %q evidence %q, want %q %q", got.Box, got.Evidence, box, row[i])
				}
			})
		}
	}
	for _, col := range cols {
		for _, box := range []sentBox{"P143", "P143t"} {
			su := setup[box]
			in := cellIn(su.om, su.proved, su.kind)
			in.OnlyMasterHas, in.OnlyCandHas = col.m, col.c
			if got := decideSentWith(in, false); col.m == 0 && col.c == 0 && (got.Evidence == "" || got.Evidence == "P143e") {
				t.Errorf("%s identical sets: %q", box, got.Evidence)
			}
		}
	}
}

// P143k is asked when the old master may hold what the candidate lacks. An
// unknown count counts as "may hold": the careful answer is to ask.
func TestDecideSentInsertionCounts(t *testing.T) {
	for _, om := range []oldMasterRead{omQuarantinedForCandidate, omBothOn, omAppsOnly} {
		for _, proved := range []bool{true, false} {
			for _, k := range []sentKind{kindP, kindPV, kindE, kindV} {
				for _, m := range []int{-1, 0, 5} {
					for _, c := range []int{-1, 0, 5} {
						in := cellIn(om, proved, k)
						in.OnlyMasterHas, in.OnlyCandHas = m, c
						got := decideSentWith(in, false)
						asks := (in.Planned || in.Evidence) && m != 0 && (om != omAppsOnly || proved)
						if asks {
							want := sentDecision{Box: "P143k", Continue: true, NoCancel: "P143q"}
							if got != want {
								t.Errorf("om=%d proved=%v kind=%s m=%d c=%d: %+v want %+v", om, proved, k, m, c, got, want)
							}
						} else if got != wantSend {
							t.Errorf("om=%d proved=%v kind=%s m=%d c=%d: %+v want plain send", om, proved, k, m, c, got)
						}
					}
				}
			}
		}
	}
}

// Row 6, not proved: whatever the kind, the counts, the pin or the lock, the
// answer is the plain send and nothing else. Counted proved (old agent or
// master pin), the insertion applies as in the proved column.
func TestRow6UnprovedNeverOffersAnything(t *testing.T) {
	n := 0
	allSentInputs(func(in sentIn) {
		if in.OldMaster != omAppsOnly || in.Proved || in.CandidateOld || in.CandidatePin == "master" {
			return
		}
		n++
		if got := decideSentWith(in, false); got != wantSend {
			t.Fatalf("%+v -> %+v", in, got)
		}
		if got := decideSentWith(in, true); got != wantSend {
			t.Fatalf("(asks) %+v -> %+v", in, got)
		}
	})
	if n == 0 {
		t.Fatal("no inputs")
	}
	for _, mod := range []func(*sentIn){
		func(i *sentIn) { i.CandidateOld = true },
		func(i *sentIn) { i.CandidatePin = "master" },
	} {
		in := cellIn(omAppsOnly, false, kindP)
		mod(&in)
		if got := decideSentWith(in, false); got.Box != "P143k" || !got.Continue {
			t.Errorf("counted proved: %+v", got)
		}
	}
}

func TestNoticeNotSetWhenPinGetsP196(t *testing.T) {
	for _, pin := range []string{"quarantined", "unassigned", "", "other"} {
		in := cellIn(omWritable, true, kindE)
		in.CandidatePin = pin
		if got := decideSentWith(in, false); got != wantSend {
			t.Errorf("pin %q: %+v", pin, got)
		}
		in.CandidateOld = true
		if got := decideSentWith(in, false); got != wantSendNotice {
			t.Errorf("pin %q, old agent: %+v", pin, got)
		}
	}
	for _, pin := range []string{"replica", "master"} {
		in := cellIn(omWritable, true, kindE)
		in.CandidatePin = pin
		if got := decideSentWith(in, false); got != wantSendNotice {
			t.Errorf("pin %q: %+v", pin, got)
		}
	}
	// Notice only ever comes with Send.
	allSentInputs(func(in sentIn) {
		if got := decideSentWith(in, false); got.Notice && (!got.Send || pinFixed(in)) {
			t.Fatalf("%+v -> %+v", in, got)
		}
	})
}

// allSentInputs enumerates every combination the property tests range over,
// including values outside the documented ones.
func allSentInputs(f func(sentIn)) {
	locks := []*bool{nil, boolPtr(true), boolPtr(false)}
	counts := []int{-1, 0, 3}
	for om := oldMasterRead(-1); om <= omAppsOnly+1; om++ {
		for _, planned := range []bool{false, true} {
			for _, proved := range []bool{false, true} {
				for _, ev := range []bool{false, true} {
					for _, pin := range []string{"replica", "master", "", "quarantined", "unassigned", "other"} {
						for _, old := range []bool{false, true} {
							for _, lock := range locks {
								for _, mh := range counts {
									for _, ch := range counts {
										f(sentIn{Planned: planned, OldMaster: om, Proved: proved, Evidence: ev,
											CandidatePin: pin, CandidateOld: old, LockStanding: lock,
											OnlyMasterHas: mh, OnlyCandHas: ch})
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

func TestCancelNeverOfferedUnlessOldMasterWritable(t *testing.T) {
	n := 0
	allSentInputs(func(in sentIn) {
		got := decideSentWith(in, false)
		if got.Cancel && in.OldMaster != omWritable {
			t.Fatalf("Cancel offered with old master read %d: %+v -> %+v", in.OldMaster, in, got)
		}
		if got.Cancel && got.Box != "P143" && got.Box != "P143t" {
			t.Fatalf("Cancel offered in box %q: %+v", got.Box, in)
		}
		n++
	})
	if n == 0 {
		t.Fatal("no inputs")
	}
}

func TestCancelNeedsLockNotStanding(t *testing.T) {
	for _, proved := range []bool{true, false} {
		for _, k := range []sentKind{kindP, kindPV, kindV} {
			box := sentBox("P143")
			if !proved {
				box = "P143t"
			}
			for name, lock := range map[string]*bool{"true": boolPtr(true), "nil": nil} {
				in := cellIn(omWritable, proved, k)
				in.LockStanding = lock
				got := decideSentWith(in, false)
				if got.Box != box || got.Cancel || got.NoCancel != "P143w" {
					t.Errorf("proved=%v kind=%s lock=%s: got %+v want box %s, no cancel, P143w", proved, k, name, got, box)
				}
			}
			in := cellIn(omWritable, proved, k)
			in.LockStanding = boolPtr(false)
			got := decideSentWith(in, false)
			if got.Box != box || !got.Cancel || got.NoCancel != "" {
				t.Errorf("proved=%v kind=%s lock=false: got %+v want cancel offered", proved, k, got)
			}
		}
	}
}

func TestCancelNotOfferedForOldAgentOrMasterPin(t *testing.T) {
	// Old agent: P143v.
	in := cellIn(omWritable, true, kindP)
	in.CandidateOld = true
	if got := decideSentWith(in, false); got.Box != "P143" || got.Cancel || got.NoCancel != "P143v" || !got.Continue {
		t.Errorf("old agent: %+v", got)
	}
	// Candidate pinned master: proved, box P143, P143p.
	in = cellIn(omWritable, false, kindP) // caller says not proved, but the pin proves it
	in.CandidatePin = "master"
	if got := decideSentWith(in, false); got.Box != "P143" || got.Cancel || got.NoCancel != "P143p" || !got.Continue {
		t.Errorf("master pin: %+v", got)
	}
	// Both reasons at once: the pin sentence is named first (the design lists it first).
	in.CandidateOld = true
	if got := decideSentWith(in, false); got.NoCancel != "P143p" || got.Cancel {
		t.Errorf("pin and old agent: %+v", got)
	}
	// The pin or the agent beats a standing lock sentence.
	in.LockStanding = boolPtr(true)
	if got := decideSentWith(in, false); got.NoCancel != "P143p" {
		t.Errorf("pin and lock: %+v", got)
	}
	// An old agent or a master pin never reaches P143t, even when the caller forgot Proved.
	for _, mod := range []func(*sentIn){
		func(i *sentIn) { i.CandidateOld = true },
		func(i *sentIn) { i.CandidatePin = "master" },
	} {
		in := cellIn(omWritable, false, kindE)
		mod(&in)
		if got := decideSentWith(in, false); got.Box == "P143t" {
			t.Errorf("reached P143t: %+v", got)
		}
	}
}

func TestBoxNeverSends(t *testing.T) {
	allSentInputs(func(in sentIn) {
		for _, plain := range []bool{false, true} {
			got := decideSentWith(in, plain)
			if got.Box != "" && (got.Send || got.Notice) {
				t.Fatalf("box %q with Send/Notice: %+v -> %+v", got.Box, in, got)
			}
			if got.Send && (got.Continue || got.Cancel || got.Superseded || got.NoCancel != "" || got.Evidence != "") {
				t.Fatalf("Send with an offered action: %+v -> %+v", in, got)
			}
			if got.Notice && !got.Send {
				t.Fatalf("Notice without Send: %+v", got)
			}
			if got.Invalid && got != (sentDecision{Invalid: true}) {
				t.Fatalf("Invalid sets more: %+v -> %+v", in, got)
			}
			if got.Superseded && got != wantSuperseded {
				t.Fatalf("Superseded sets more: %+v", got)
			}
			if got.Box == "" && got.Evidence != "" {
				t.Fatalf("evidence without a box: %+v", got)
			}
			if got.Box == "" && !got.Send && !got.Superseded && !got.Invalid && !got.Unmatched {
				t.Fatalf("nothing decided: %+v -> %+v", in, got)
			}
			if got.Box != "" && !got.Continue && !got.Cancel && got.NoCancel == "" {
				t.Fatalf("box with no action and no sentence: %+v -> %+v", in, got)
			}
		}
	})
}

// A pin that is neither replica nor master, with an agent of the panel's
// version, offers nothing in any box: P196.
func TestNoActionWhenCandidatePinNotReplicaOrMaster(t *testing.T) {
	boxes := []struct {
		box  sentBox
		om   oldMasterRead
		prov bool
	}{
		{"P143", omWritable, true},
		{"P143t", omWritable, false},
		{"P143k", omBothOn, true},
		{"P143u", omUnreadable, true},
	}
	for _, b := range boxes {
		for _, pin := range []string{"quarantined", "unassigned", "", "something else"} {
			in := cellIn(b.om, b.prov, kindPV)
			in.CandidatePin = pin
			got := decideSentWith(in, false)
			if got.Box != b.box || got.Continue || got.Cancel || got.NoCancel != "P196" || got.Send {
				t.Errorf("%s pin %q: %+v", b.box, pin, got)
			}
			// With the old agent the table is followed: P143v in P143, the
			// other boxes as without the pin.
			in.CandidateOld = true
			in.Proved = true
			got = decideSentWith(in, false)
			if got.NoCancel == "P196" || got.NoCancel == "P143p" {
				t.Errorf("%s pin %q old agent: %+v", b.box, pin, got)
			}
			if b.box == "P143" || b.box == "P143t" {
				if got.Box != "P143" || got.NoCancel != "P143v" || !got.Continue || got.Cancel {
					t.Errorf("%s pin %q old agent: %+v", b.box, pin, got)
				}
			} else if !got.Continue {
				t.Errorf("%s pin %q old agent: Continue lost: %+v", b.box, pin, got)
			}
		}
	}
	// Without a box the pin is not read: the promote is sent.
	in := cellIn(omBothOn, true, kindE)
	in.CandidatePin = "unassigned"
	if got := decideSentWith(in, false); got != wantSend {
		t.Errorf("no box: %+v", got)
	}
	// Property over every input.
	allSentInputs(func(in sentIn) {
		got := decideSentWith(in, false)
		if got.Cancel && in.CandidatePin != "replica" {
			t.Fatalf("Cancel with pin %q: %+v", in.CandidatePin, in)
		}
		if got.Box != "" && in.CandidatePin != "replica" && in.CandidatePin != "master" && !in.CandidateOld && (got.Continue || got.Cancel) {
			t.Fatalf("action offered with pin %q: %+v -> %+v", in.CandidatePin, in, got)
		}
	})
}

func TestNotOfferedSentenceOrder(t *testing.T) {
	standing := boolPtr(true)
	cases := []struct {
		name string
		mod  func(*sentIn)
		want string
	}{
		{"master pin, old agent, lock standing", func(i *sentIn) { i.CandidatePin = "master"; i.CandidateOld = true; i.LockStanding = standing }, "P143p"},
		{"old agent, lock standing", func(i *sentIn) { i.CandidateOld = true; i.LockStanding = standing }, "P143v"},
		{"unassigned pin, lock standing", func(i *sentIn) { i.CandidatePin = "unassigned"; i.LockStanding = standing }, "P196"},
		{"lock only", func(i *sentIn) { i.LockStanding = standing }, "P143w"},
		{"lock unknown", func(i *sentIn) { i.LockStanding = nil }, "P143w"},
	}
	for _, c := range cases {
		in := cellIn(omWritable, true, kindP)
		c.mod(&in)
		if got := decideSentWith(in, false); got.Box != "P143" || got.NoCancel != c.want || got.Cancel {
			t.Errorf("%s: %+v want %s", c.name, got, c.want)
		}
	}
}

// The unmatched quarantine (P291) is its own row: no action, nothing sent,
// not "digantikan", whatever the kind of promote and the proof.
func TestDecideSentUnmatchedQuarantineIsItsOwnRow(t *testing.T) {
	want := sentDecision{Unmatched: true}
	for _, k := range []sentKind{kindP, kindPV, kindE, kindV} {
		for _, proved := range []bool{true, false} {
			if got := decideSent(cellIn(omQuarantinedUnmatched, proved, k)); got != want {
				t.Errorf("kind %v proved %v: %+v", k, proved, got)
			}
		}
	}
}

func TestDecideSentUnsetOrOutOfRangeIsInvalid(t *testing.T) {
	want := sentDecision{Invalid: true}
	if got := decideSent(sentIn{}); got != want {
		t.Errorf("zero value: %+v", got)
	}
	for _, om := range []oldMasterRead{omUnset, -1, omQuarantinedUnmatched + 1, 99} {
		in := cellIn(om, true, kindP)
		if got := decideSentWith(in, false); got != want {
			t.Errorf("om=%d: %+v", om, got)
		}
	}
}

func TestDecideSentPlainEmergencyCellFollowsConstant(t *testing.T) {
	in := cellIn(omWritable, true, kindE)
	// The cell as the constant decides it today.
	if got := decideSent(in); got != decideSentWith(in, plainEmergencyAsks) {
		t.Fatalf("decideSent does not read plainEmergencyAsks: %+v", got)
	}
	if got := decideSentWith(in, false); got != wantSendNotice {
		t.Errorf("false: %+v", got)
	}
	if got := decideSentWith(in, true); got != wantBox {
		t.Errorf("true: %+v", got)
	}
	// It is the only cell whose answer depends on the constant.
	diff := 0
	allSentInputs(func(in sentIn) {
		a, b := decideSentWith(in, false), decideSentWith(in, true)
		if a == b {
			return
		}
		diff++
		bothProvedWritableEmergency := in.OldMaster == omWritable && !in.Planned && !in.Evidence &&
			(in.Proved || in.CandidateOld || in.CandidatePin == "master")
		if !bothProvedWritableEmergency {
			t.Fatalf("constant changes another cell: %+v: %+v vs %+v", in, a, b)
		}
	})
	if diff == 0 {
		t.Fatal("the constant changes nothing")
	}
}
