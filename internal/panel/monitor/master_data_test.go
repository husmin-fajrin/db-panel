package monitor

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const otherUUID = "22222222-bbbb-cccc-dddd-000000000009"

// dataRig is a master with reports fed straight to the Monitor.
type dataRig struct {
	*rig
	id   int64
	topo store.Topology
	seq  uint64
}

func newDataRig(t *testing.T) *dataRig {
	t.Helper()
	r := newRig(t)
	id, topo := r.master("db1")
	return &dataRig{rig: r, id: id, topo: topo}
}

func dataSnap(uuid, gtid string) proto.HealthSnapshot {
	s := masterSnap(gtid)
	s.ServerUUID, s.RolePin = uuid, "master"
	return s
}

// feed gives the Monitor one report of id, a minute after the last one.
func (r *dataRig) feed(id int64, snap proto.HealthSnapshot, change ...func(*proto.HealthEvent)) {
	r.t.Helper()
	r.clk.Add(time.Minute)
	r.seq++
	he := proto.HealthEvent{Seq: r.seq, Snapshot: snap}
	for _, f := range change {
		f(&he)
	}
	r.m.report(id, he, true)
}

// own reports the master's own uuid at number n.
func (r *dataRig) own(n int) {
	r.t.Helper()
	r.feed(r.id, dataSnap(srcUUID, fmt.Sprintf("%s:1-%d", srcUUID, n)))
}

func (r *dataRig) record(id int64) store.MasterData {
	r.t.Helper()
	d, err := r.st.GetMasterData(id)
	if err != nil {
		r.t.Fatalf("GetMasterData: %v", err)
	}
	return d
}

func (r *dataRig) stamp(at time.Time) string { return at.Local().Format("02-01 15:04") }

// TestMasterDataRollbackLatches: the first report is a silent baseline,
// higher numbers raise it, a lower one opens an alert that later normal
// reports neither close nor move the record under, until the master is
// recorded again.
func TestMasterDataRollbackLatches(t *testing.T) {
	r := newDataRig(t)
	r.own(5)
	if d := r.record(r.id); d.ServerUUID != srcUUID || d.Txn != 5 {
		t.Fatalf("baseline = %+v", d)
	}
	r.own(10)
	r.own(10)
	recorded := r.record(r.id)
	if recorded.Txn != 10 {
		t.Fatalf("raised = %+v", recorded)
	}
	r.noAlerts(r.id, KindMasterDataChanged)

	r.own(7)
	want := fmt.Sprintf(textDataBack, 10, r.stamp(recorded.RecordedAt), 7, r.stamp(r.clk.Now())) + textDataRepair
	if got := r.openAlert(r.id, KindMasterDataChanged).Message; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
	// The number climbs back by itself, past the old one.
	r.own(10)
	r.own(30)
	r.feed(r.id, dataSnap(otherUUID, otherUUID+":1-3"))
	r.clk.Add(time.Hour)
	r.m.tick()
	r.wantAlerts(r.id, KindMasterDataChanged, 1, true)
	if got := r.openAlert(r.id, KindMasterDataChanged).Message; got != want {
		t.Errorf("latched message = %q", got)
	}
	if d := r.record(r.id); d.Txn != 10 || d.ServerUUID != srcUUID || !d.RecordedAt.Equal(recorded.RecordedAt) {
		t.Errorf("record moved while latched: %+v", d)
	}

	if err := r.st.RecordMasterData(r.topo.ID, r.id,
		&store.MasterData{ServerUUID: srcUUID, Txn: 30, RecordedAt: r.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	r.m.Evaluate(r.clk.Now())
	as := r.alerts(r.id, KindMasterDataChanged)
	if len(as) != 1 || as[0].ClosedAt == nil || as[0].CloseReason != textDataRecorded {
		t.Fatalf("after recording again = %+v", as)
	}
	r.own(31)
	r.wantAlerts(r.id, KindMasterDataChanged, 1, false)
}

// TestMasterDataIdentity: another server_uuid from the master opens the
// identity alert, and the recorded one coming back does not close it.
func TestMasterDataIdentity(t *testing.T) {
	r := newDataRig(t)
	r.own(5)
	recorded := r.record(r.id)
	r.feed(r.id, dataSnap(strings.ToUpper(srcUUID), strings.ToUpper(srcUUID)+":1-5"))
	r.noAlerts(r.id, KindMasterDataChanged)
	r.feed(r.id, dataSnap(otherUUID, srcUUID+":1-5,\n"+otherUUID+":1"))
	want := fmt.Sprintf(textDataIdentity, r.stamp(r.clk.Now()), r.stamp(recorded.RecordedAt)) + textDataRepair
	if got := r.openAlert(r.id, KindMasterDataChanged).Message; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
	r.own(20)
	r.wantAlerts(r.id, KindMasterDataChanged, 1, true)
	if d := r.record(r.id); d.ServerUUID != srcUUID || d.Txn != 5 {
		t.Errorf("record moved: %+v", d)
	}
}

// TestMasterDataRepairText: what both messages say to do.
func TestMasterDataRepairText(t *testing.T) {
	for _, part := range []string{"Resync ulang", "tanpa error apa pun", "bukan bukti", "Siapkan master", "membuang data replika"} {
		if !strings.Contains(textDataRepair, part) {
			t.Errorf("repair text lacks %q", part)
		}
	}
	for _, part := range []string{"Start replika", "nyalakan lagi replikasi", "jalankan lagi replikasi"} {
		if strings.Contains(textDataIdentity+textDataBack+textDataRepair, part) {
			t.Errorf("text tells to restart replication: %q", part)
		}
	}
	if !strings.Contains(textDataIdentity, "tidak menghilangkan data") {
		t.Errorf("identity text claims loss: %s", textDataIdentity)
	}
}

// TestMasterDataUnreadableIsNotNone: a report that does not say what the
// master's data is opens nothing and changes nothing.
func TestMasterDataUnreadableIsNotNone(t *testing.T) {
	low := dataSnap(srcUUID, srcUUID+":1-2")
	with := func(f func(*proto.HealthSnapshot)) proto.HealthSnapshot {
		s := low
		f(&s)
		return s
	}
	cases := []struct {
		name  string
		snap  proto.HealthSnapshot
		event func(*proto.HealthEvent)
	}{
		{name: "no uuid", snap: with(func(s *proto.HealthSnapshot) { s.ServerUUID = "" })},
		{name: "bad uuid", snap: with(func(s *proto.HealthSnapshot) { s.ServerUUID = "not-a-uuid" })},
		{name: "empty set", snap: with(func(s *proto.HealthSnapshot) { s.GTIDExecuted = "" })},
		{name: "blank set", snap: with(func(s *proto.HealthSnapshot) { s.GTIDExecuted = " \n" })},
		{name: "unparsable set", snap: with(func(s *proto.HealthSnapshot) { s.GTIDExecuted = srcUUID + ":1-x" })},
		{name: "MySQL not answering", snap: with(func(s *proto.HealthSnapshot) { s.MySQLOK = false })},
		{name: "another MySQL answers", snap: with(func(s *proto.HealthSnapshot) { s.ProcessCheck = proto.ProcessDifferent })},
		{name: "backlog", snap: low, event: func(he *proto.HealthEvent) { he.Backlog = true }},
		{name: "stale", snap: low, event: func(he *proto.HealthEvent) { he.TakenAgoMS = int64(time.Hour / time.Millisecond) }},
		{name: "overtaken", snap: low, event: func(he *proto.HealthEvent) { he.Seq = 0 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newDataRig(t)
			change := []func(*proto.HealthEvent){}
			if c.event != nil {
				change = append(change, c.event)
			}
			// No record yet: it is no baseline either.
			if c.name != "overtaken" {
				r.feed(r.id, c.snap, change...)
				if _, err := r.st.GetMasterData(r.id); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("baseline from it: %v", err)
				}
			}
			r.own(10)
			before := r.record(r.id)
			r.feed(r.id, c.snap, change...)
			r.noAlerts(r.id, KindMasterDataChanged)
			if d := r.record(r.id); d != before {
				t.Errorf("record = %+v, want %+v", d, before)
			}
		})
	}
}

// TestMasterDataReportsBeforeRecording: a report taken before the time the
// record says (one still on its way when a job recorded) is not judged.
func TestMasterDataReportsBeforeRecording(t *testing.T) {
	r := newDataRig(t)
	now := r.clk.Now()
	if err := r.st.RecordMasterData(r.topo.ID, r.id, &store.MasterData{ServerUUID: srcUUID, Txn: 10,
		RecordedAt: now, After: now.Add(90 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	r.own(9) // taken 60 s after the recording
	r.noAlerts(r.id, KindMasterDataChanged)
	r.own(9) // 120 s after
	r.wantAlerts(r.id, KindMasterDataChanged, 1, true)
}

// TestMasterDataOnlyTheMaster: a replica's report is never judged, and
// after a promote neither is the old master's, its rebuild included.
func TestMasterDataOnlyTheMaster(t *testing.T) {
	r := newDataRig(t)
	rep := r.replica("db2", r.topo)
	r.own(10)
	before := r.record(r.id)
	// A replica rebuilt from a donor: a lower number of its own uuid.
	r.feed(rep, dataSnap(otherUUID, otherUUID+":1-9,"+srcUUID+":1-10"))
	r.feed(rep, dataSnap(otherUUID, otherUUID+":1-2,"+srcUUID+":1-10"))
	r.feed(rep, dataSnap(srcUUID, srcUUID+":1-1"))
	r.noAlerts(rep, KindMasterDataChanged)
	if _, err := r.st.GetMasterData(rep); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("record of a replica: %v", err)
	}
	if d := r.record(r.id); d != before {
		t.Fatalf("record = %+v, want %+v", d, before)
	}

	// A latched alert, then a promote: it closes, and the new master has
	// the seeded record at once.
	r.own(3)
	r.wantAlerts(r.id, KindMasterDataChanged, 1, true)
	seed := MasterSeed(otherUUID, srcUUID+":1-10", r.clk.Now())
	if err := r.st.SwapMaster(r.topo.ID, r.id, rep, "10.0.0.2", 3306, "job:x", r.clk.Now(), seed); err != nil {
		t.Fatal(err)
	}
	r.feed(rep, dataSnap(otherUUID, srcUUID+":1-10,"+otherUUID+":1-4"))
	r.noAlerts(rep, KindMasterDataChanged)
	as := r.alerts(r.id, KindMasterDataChanged)
	if len(as) != 1 || as[0].ClosedAt == nil || as[0].CloseReason != textDataNotMaster {
		t.Fatalf("old master's alert after the promote = %+v", as)
	}
	// A late report of the old master, and its rebuild.
	after := r.record(rep)
	r.own(1)
	r.feed(r.id, dataSnap(otherUUID, srcUUID+":1-2"))
	r.wantAlerts(r.id, KindMasterDataChanged, 1, false)
	r.noAlerts(rep, KindMasterDataChanged)
	if d := r.record(rep); d != after {
		t.Errorf("new master's record changed by the old master: %+v, want %+v", d, after)
	}
}

// TestOwnHighest: the highest untagged number of one uuid.
func TestOwnHighest(t *testing.T) {
	u, o := srcUUID, otherUUID
	for _, c := range []struct {
		set  string
		want uint64
		ok   bool
	}{
		{u + ":1-5", 5, true},
		{u + ":7", 7, true},
		{u + ":1-5:7-9:11", 11, true},
		{o + ":1-90,\n" + u + ":1-5,\r\n\t" + o + ":100", 5, true},
		{o + ":1-90", 0, true},
		{strings.ToUpper(u) + ":1-5", 5, true},
		{u + ":1-5:blue:1-99", 5, true},
		{u + ":blue:1-99", 0, true},
		{u + ":1-3," + u + ":8", 8, true},
		{"", 0, false},
		{" \n", 0, false},
		{u, 0, false},
		{u + ":", 0, false},
		{u + ":0", 0, false},
		{u + ":5-1", 0, false},
		{u + ":1-5,junk:1", 0, false},
		{u + ":1-5," + o + ":x-2", 0, false},
		{u + ":1-18446744073709551615", 0, false},
		{u + ":1-5" + strings.Repeat(":7", 1<<20), 0, false},
	} {
		got, ok := OwnHighest(c.set, u)
		if got != c.want || ok != c.ok {
			shown := c.set
			if len(shown) > 80 {
				shown = shown[:80] + "..."
			}
			t.Errorf("OwnHighest(%q) = %d, %v; want %d, %v", shown, got, ok, c.want, c.ok)
		}
	}
}
