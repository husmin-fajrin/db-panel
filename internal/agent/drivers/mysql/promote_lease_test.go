package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

const leaseNonce = "00112233445566ff"

func i64(v int64) *int64 { return &v }

// TestLockMarkerNameUShape: the -u form is 64 characters (U-D3 measured: the
// 64-character name is accepted, so no 6-digit fallback), ends in -u, and
// reads back with Lease set.
func TestLockMarkerNameUShape(t *testing.T) {
	name := mysql.LockMarkerNameU(testUUID, testNonce, 0x0a1b2c3d)
	if want := "dbp-" + testUUID + "-" + testNonce + "-0a1b2c3d-u"; name != want {
		t.Fatalf("name = %q, want %q", name, want)
	}
	if len(name) != 64 {
		t.Fatalf("len = %d, want 64", len(name))
	}
	if !strings.HasSuffix(name, "-u") {
		t.Fatalf("no -u suffix: %s", name)
	}
	m, err := mysql.ParseMarkerName(name)
	if err != nil {
		t.Fatal(err)
	}
	want := mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: testUUID, Nonce: testNonce, Boot: 0x0a1b2c3d, Lease: true}
	if m != want {
		t.Fatalf("parsed %+v, want %+v", m, want)
	}
	// Through the grant lines too (the way a peer read gets it).
	m2, err := mysql.ParseMarkerGrants([]string{usageLine, lockLine(name)})
	if err != nil || m2 != want {
		t.Fatalf("ParseMarkerGrants = %+v, %v; want %+v", m2, err, want)
	}
}

// TestParseMarkerNameForms: the 62-character form is a lock without the
// lease rule, -u is one with it; no other suffix, no uppercase hex and no
// other width reads.
func TestParseMarkerNameForms(t *testing.T) {
	old := mysql.LockMarkerName(testUUID, testNonce, 0x0a1b2c3d)
	m, err := mysql.ParseMarkerName(old)
	if err != nil || m.Kind != mysql.MarkerLock || m.Lease || m.Boot != 0x0a1b2c3d {
		t.Errorf("62-character form = %+v, %v; want a lock with Lease false", m, err)
	}
	if m, err := mysql.ParseMarkerName("dbp-nobody"); err != nil || m.Kind != mysql.MarkerNobody || m.Lease {
		t.Errorf("dbp-nobody = %+v, %v", m, err)
	}
	for name, why := range map[string]string{
		old + "-k":           "-k suffix on the 62-character form",
		old + "-u" + "x":     "text after -u",
		old + "-U":           "uppercase suffix",
		old + "-":            "bare dash",
		strings.ToUpper(old): "uppercase everything",
		"dbp-" + strings.ToUpper(testUUID) + "-" + testNonce + "-0a1b2c3d-u": "uppercase uuid",
		"dbp-" + testUUID + "-" + strings.ToUpper(testNonce) + "-0a1b2c3d-u": "uppercase nonce",
		"dbp-" + testUUID + "-" + testNonce + "-0A1B2C3D-u":                  "uppercase boot",
		"dbp-" + testUUID + "-" + testNonce + "-0a1b2c3-u":                   "7-digit boot",
		"dbp-" + testUUID + "-" + testNonce + "-0a1b2c3d4-u":                 "9-digit boot",
		"dbp-" + testUUID + "-" + testNonce + "-0a1b2c3d-k":                  "-k suffix",
		"dbp-" + testUUID + "-" + testNonce + "-0a1b2c3d-uu":                 "double u",
		"dbp-" + testUUID[:31] + "-" + testNonce + "-0a1b2c3d-u":             "short uuid",
		"dbp-" + testUUID + "-" + testNonce[:15] + "-0a1b2c3d-u":             "short nonce",
		"":                       "empty",
		"dbp-nobody-u":           "nobody with a suffix",
		"dbp-sewa-" + leaseNonce: "a lease lock name is no marker",
	} {
		if m, err := mysql.ParseMarkerName(name); err == nil {
			t.Errorf("%s: %q parsed as %+v", why, name, m)
		}
	}
}

// TestLegacyRegexRejectsU: the 5b-3c parser (lockMarkerRe) does not take the
// -u form, so a 5b-3c agent reads it as a broken marker (spec 6.1, 6.6).
func TestLegacyRegexRejectsU(t *testing.T) {
	u := mysql.LockMarkerNameU(testUUID, testNonce, 1_800_000_000)
	if mysql.LockMarkerRe.MatchString(u) {
		t.Errorf("lockMarkerRe matches the -u form %s", u)
	}
	if !mysql.LockMarkerRe.MatchString(mysql.LockMarkerName(testUUID, testNonce, 1_800_000_000)) {
		t.Error("lockMarkerRe no longer matches the 62-character form")
	}
}

// TestMarkerDescrGlossP399: the glosses of P399. The 62-character form keeps
// today's gloss until Task 15 flips mysql legacyMarkerGloss to "kunci versi
// lama untuk server ini" (R243); the test pins today's words and the constant.
func TestMarkerDescrGlossP399(t *testing.T) {
	self := "01234567-89ab-cdef-0123-456789abcdef"
	other := "fedcba9876543210fedcba9876543210"
	if mysql.LegacyMarkerGloss != "kunci untuk server ini" {
		t.Errorf("LegacyMarkerGloss = %q; until Task 15 it is today's gloss", mysql.LegacyMarkerGloss)
	}
	for _, c := range []struct {
		m    mysql.PromoteMarker
		want string
	}{
		{mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: testUUID, Nonce: testNonce, Boot: 1, Lease: true}, "kunci untuk server ini"},
		{mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: testUUID, Nonce: testNonce, Boot: 1}, mysql.LegacyMarkerGloss},
		{mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: other, Nonce: testNonce, Boot: 1, Lease: true}, "kunci untuk server lain (server_uuid " + other + ")"},
		{mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: other, Nonce: testNonce, Boot: 1}, "kunci untuk server lain (server_uuid " + other + ")"},
		{mysql.PromoteMarker{Kind: mysql.MarkerNobody}, "tidak satu server pun"},
		{mysql.PromoteMarker{}, "tidak satu server pun"},
	} {
		if got := mysql.MarkerDescr(c.m, self); got != c.want {
			t.Errorf("MarkerDescr(%+v) = %q, want %q", c.m, got, c.want)
		}
	}
}

// lkFake is a scripted server for the lock helpers: answer gets each
// statement with its bound arguments and returns the one row, or an error.
type lkFake struct {
	mu     sync.Mutex
	stmts  []string
	args   [][]driver.Value
	answer func(q string, args []driver.Value) ([]driver.Value, error)
	delay  time.Duration // each statement takes this long unless its context ends first
}

type lkConnector struct{ f *lkFake }

func (c lkConnector) Connect(context.Context) (driver.Conn, error) { return &lkConn{c.f}, nil }
func (c lkConnector) Driver() driver.Driver                        { return nil }

type lkConn struct{ f *lkFake }

func (c *lkConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *lkConn) Close() error                        { return nil }
func (c *lkConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }
func (c *lkConn) QueryContext(ctx context.Context, q string, nv []driver.NamedValue) (driver.Rows, error) {
	args := make([]driver.Value, len(nv))
	for i, a := range nv {
		args[i] = a.Value
	}
	c.f.mu.Lock()
	c.f.stmts = append(c.f.stmts, q)
	c.f.args = append(c.f.args, args)
	c.f.mu.Unlock()
	if c.f.delay > 0 {
		select {
		case <-time.After(c.f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	row, err := c.f.answer(q, args)
	if err != nil {
		return nil, err
	}
	cols := make([]string, len(row))
	for i := range cols {
		cols[i] = fmt.Sprint("c", i)
	}
	return &fakeRows{cols: cols, rows: [][]driver.Value{row}}, nil
}

func (f *lkFake) conn(t *testing.T) *sql.Conn {
	t.Helper()
	db := sql.OpenDB(lkConnector{f})
	t.Cleanup(func() { db.Close() })
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func (f *lkFake) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.stmts)
}

func answering(v driver.Value, err error) *lkFake {
	return &lkFake{answer: func(string, []driver.Value) ([]driver.Value, error) { return []driver.Value{v}, err }}
}

// TestLockFreeNullIsNotFree: only an answer of 1 is "free"; 0, NULL and an
// error (MySQL answers a bad name with an error and NULL, U-D16) are not.
func TestLockFreeNullIsNotFree(t *testing.T) {
	ctx := context.Background()
	name := mysql.LeaseLockName(leaseNonce)
	for _, c := range []struct {
		label    string
		v        driver.Value
		err      error
		wantFree bool
		wantErr  bool
	}{
		{"1", int64(1), nil, true, false},
		{"0", int64(0), nil, false, false},
		{"NULL", nil, nil, false, false},
		{"NULL with an error", nil, errors.New("Error 3057: Incorrect user-level lock name"), false, true},
		{"2", int64(2), nil, false, false},
	} {
		f := answering(c.v, c.err)
		free, err := mysql.LockFree(ctx, f.conn(t), name)
		if free != c.wantFree || (err != nil) != c.wantErr {
			t.Errorf("%s: LockFree = %v, %v; want %v, error %v", c.label, free, err, c.wantFree, c.wantErr)
		}
		// The name is a bound argument, never part of the statement.
		if got := f.stmts[0]; got != "SELECT IS_FREE_LOCK(?)" || f.args[0][0] != name {
			t.Errorf("%s: statement %q args %v; want the name bound", c.label, got, f.args[0])
		}
	}
	// A name that is neither of the two the agent builds never reaches the server.
	for _, bad := range []string{"", "x", "dbp-sewa-", "dbp-sewa-" + strings.ToUpper(leaseNonce), "dbp-sewa-" + leaseNonce + "'", "dbp-sewa-" + leaseNonce + "x",
		"dbp-sewa-" + leaseNonce[:15], "dbpanel_promote_claim ", "'; SELECT 1 -- "} {
		f := answering(int64(1), nil)
		if free, err := mysql.LockFree(ctx, f.conn(t), bad); free || err == nil || f.sent() != 0 {
			t.Errorf("LockFree(%q) = %v, %v with %d statements sent; want false, an error, none", bad, free, err, f.sent())
		}
	}
	// The claim's own name is fine.
	if free, err := mysql.LockFree(ctx, answering(int64(1), nil).conn(t), mysql.ClaimLockName); !free || err != nil {
		t.Errorf("LockFree(claim) = %v, %v", free, err)
	}
}

// TestLockHolderNullIsNotHeld: IS_USED_LOCK NULL is "nobody holds it".
func TestLockHolderNullIsNotHeld(t *testing.T) {
	ctx := context.Background()
	name := mysql.LeaseLockName(leaseNonce)
	for _, c := range []struct {
		label    string
		v        driver.Value
		err      error
		wantID   uint64
		wantHeld bool
		wantErr  bool
	}{
		{"held", int64(77), nil, 77, true, false},
		{"NULL", nil, nil, 0, false, false},
		{"error", nil, errors.New("Error 3057"), 0, false, true},
	} {
		f := answering(c.v, c.err)
		id, held, err := mysql.LockHolder(ctx, f.conn(t), name)
		if id != c.wantID || held != c.wantHeld || (err != nil) != c.wantErr {
			t.Errorf("%s: LockHolder = %d, %v, %v; want %d, %v, error %v", c.label, id, held, err, c.wantID, c.wantHeld, c.wantErr)
		}
		if got := f.stmts[0]; got != "SELECT IS_USED_LOCK(?)" || f.args[0][0] != name {
			t.Errorf("%s: statement %q args %v", c.label, got, f.args[0])
		}
	}
	if _, held, err := mysql.LockHolder(ctx, answering(int64(1), nil).conn(t), "bad name"); held || err == nil {
		t.Errorf("LockHolder(bad name) = held %v, %v", held, err)
	}
}

// TestOwnsLockNullIsFalse: only IS_USED_LOCK(name) = CONNECTION_ID() true is
// "mine"; NULL (no holder, or an error) and an error are not.
func TestOwnsLockNullIsFalse(t *testing.T) {
	ctx := context.Background()
	name := mysql.ClaimLockName
	for _, c := range []struct {
		label   string
		v       driver.Value
		err     error
		want    bool
		wantErr bool
	}{
		{"1", int64(1), nil, true, false},
		{"true as bytes", []byte("1"), nil, true, false},
		{"0", int64(0), nil, false, false},
		{"NULL", nil, nil, false, false},
		{"error", nil, errors.New("connection lost"), false, true},
	} {
		f := answering(c.v, c.err)
		got, err := mysql.OwnsLock(ctx, f.conn(t), name)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s: OwnsLock = %v, %v; want %v, error %v", c.label, got, err, c.want, c.wantErr)
		}
		if q := f.stmts[0]; q != "SELECT IS_USED_LOCK(?) = CONNECTION_ID()" || f.args[0][0] != name {
			t.Errorf("%s: statement %q args %v", c.label, q, f.args[0])
		}
	}
	f := answering(int64(1), nil)
	if got, err := mysql.OwnsLock(ctx, f.conn(t), "dbp-sewa-zz"); got || err == nil || f.sent() != 0 {
		t.Errorf("OwnsLock(bad name) = %v, %v, %d statements", got, err, f.sent())
	}
}

// TestLeaseLockNameShape: dbp-sewa-<nonce>, 25 characters; a nonce that is
// not 16 lowercase hex digits gives no name.
func TestLeaseLockNameShape(t *testing.T) {
	if got := mysql.LeaseLockName(leaseNonce); got != "dbp-sewa-"+leaseNonce || len(got) != 25 {
		t.Errorf("LeaseLockName = %q (%d)", got, len(got))
	}
	for _, bad := range []string{"", "abc", strings.ToUpper(leaseNonce), leaseNonce + "0", "0011223344556677'", "00112233445566 f"} {
		if got := mysql.LeaseLockName(bad); got != "" {
			t.Errorf("LeaseLockName(%q) = %q, want none", bad, got)
		}
	}
}

// TestUMarkerRefusedUntilClaimRules: until the claim rules (Task 8) a -u
// marker is refused exactly as an unreadable one is: P307, first and last
// form, under both rules and from every reader of the marker. True only until
// Task 8 replaces it.
func TestUMarkerRefusedUntilClaimRules(t *testing.T) {
	d, _ := rulesDriver(t)
	u := mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: ruleSelfUUID, Nonce: testNonce, Boot: ruleBootAt, Lease: true}
	st := markedState(u)
	rec := mysql.Promoting{Nonce: testNonce}
	for _, rule := range []struct {
		name string
		r    mysql.MarkerRule
	}{{"first opening", mysql.RuleFirstOpening}, {"finishing", mysql.RuleFinishing}} {
		for _, last := range []bool{false, true} {
			want := fmt.Sprintf(wantMarkerUnreadFirst, ruleOldKey, "tanda rusak")
			if last {
				want = fmt.Sprintf(wantMarkerUnreadLast, ruleOldKey, "tanda rusak")
			}
			err := d.RuleCheck(rule.r, rec, st, ruleSelfUUID, ruleOldKey, last)
			if err == nil || err.Error() != want {
				t.Errorf("%s, last %v: %v; want %q", rule.name, last, err, want)
			}
		}
	}
	// The unreadable one it is read as: the same words for the same cause.
	broken := markedState(mysql.PromoteMarker{})
	broken.MarkerErr = errors.New("tanda rusak")
	if err := d.RuleCheck(mysql.RuleFirstOpening, rec, broken, ruleSelfUUID, ruleOldKey, false); err == nil || err.Error() != fmt.Sprintf(wantMarkerUnreadFirst, ruleOldKey, "tanda rusak") {
		t.Errorf("unreadable marker: %v", err)
	}
	// markerReadable refuses it too (the rekey and the finishing verdict read through it) ...
	if m, err := st.MarkerReadable(); err == nil || err.Error() != "tanda rusak" {
		t.Errorf("MarkerReadable = %+v, %v; want the broken-marker cause", m, err)
	}
	// ... and the claim code reads it through markerReadableAny.
	if m, err := st.MarkerReadableAny(); err != nil || m != u {
		t.Errorf("MarkerReadableAny = %+v, %v; want %+v", m, err, u)
	}
	// The two readings still have to agree.
	st.MarkerC = mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: ruleSelfUUID, Nonce: testNonce, Boot: ruleBootAt}
	if _, err := st.MarkerReadableAny(); err == nil {
		t.Error("MarkerReadableAny accepted readings that differ in the lease form")
	}
}

// TestPeerStateLeaseFields: readMarkedOn reads the lease right after the
// first marker read, only when that marker is -u, before the flags.
func TestPeerStateLeaseFields(t *testing.T) {
	u := mysql.LockMarkerNameU(testUUID, testNonce, 1_799_999_900)
	for _, c := range []struct {
		label              string
		free, holder       *int64
		wantRead, wantFree bool
		wantHolder         uint64
	}{
		{"free", i64(1), nil, true, true, 0},
		{"held", i64(0), i64(41), true, false, 41},
		{"NULL answers", nil, nil, true, false, 0},
	} {
		f := newPeerFake([]string{usageLine, lockLine(u)})
		f.freeOf, f.leaseHolder = c.free, c.holder
		st := markedOn(t, f, "")
		if st.LeaseRead != c.wantRead || st.LeaseFree != c.wantFree || st.LeaseHolder != c.wantHolder {
			t.Errorf("%s: lease read %v free %v holder %d; want %v %v %d", c.label, st.LeaseRead, st.LeaseFree, st.LeaseHolder, c.wantRead, c.wantFree, c.wantHolder)
		}
		log := f.log()
		idx := func(prefix string) int {
			for i, q := range log {
				if strings.HasPrefix(q, prefix) {
					return i
				}
			}
			return -1
		}
		firstGrants := idx("SHOW GRANTS")
		free := idx("SELECT IS_FREE_LOCK")
		flags := idx("SELECT @@global.super_read_only")
		if !(firstGrants >= 0 && firstGrants < free && free < flags) {
			t.Errorf("%s: statement order %q: want the first SHOW GRANTS, then the lease, then the flags", c.label, log)
		}
	}
	// Not a -u marker (62 characters, nobody, none): the lease is not read.
	for label, lines := range map[string][]string{
		"62-character": {usageLine, lockLine(mysql.LockMarkerName(testUUID, testNonce, 1_799_999_900))},
		"nobody":       {usageLine, lockLine(mysql.NobodyMarker)},
		"none":         {usageLine},
	} {
		f := newPeerFake(lines)
		st := markedOn(t, f, "")
		if st.LeaseRead || st.LeaseFree || st.LeaseHolder != 0 {
			t.Errorf("%s: lease fields set: %+v", label, st)
		}
		for _, q := range f.log() {
			if strings.Contains(q, "IS_FREE_LOCK") {
				t.Errorf("%s: the lease was read: %q", label, f.log())
			}
		}
	}
}

// TestClaimFinalReadOrder: FinalRead reads IS_FREE_LOCK(lease) as a statement
// of its own first, then the marked read (sign, SHOW GRANTS, flags); the lease
// counts as free only when every reading of it says free.
func TestClaimFinalReadOrder(t *testing.T) {
	lease := mysql.LeaseLockName(testNonce)
	u := mysql.LockMarkerNameU(testUUID, testNonce, 1_799_999_900)
	f := newPeerFake([]string{usageLine, lockLine(u)})
	f.freeOf = i64(1)
	c := mysql.NewClaimOn(f.conn(t))
	st, err := c.FinalRead(context.Background(), "dbpanel_sign", lease)
	if err != nil {
		t.Fatal(err)
	}
	log := f.log()
	if len(log) == 0 || log[0] != "SELECT IS_FREE_LOCK(?)" {
		t.Fatalf("first statement %q, want IS_FREE_LOCK", log)
	}
	idx := func(prefix string) int {
		for i, q := range log {
			if strings.HasPrefix(q, prefix) {
				return i
			}
		}
		return -1
	}
	if !(idx("SELECT IS_FREE_LOCK") < idx("SHOW GRANTS") && idx("SHOW GRANTS") < idx("SELECT @@global.super_read_only")) {
		t.Errorf("order %q", log)
	}
	if !st.Reachable || !st.LeaseRead || !st.LeaseFree {
		t.Errorf("state %+v; want reachable, lease read and free", st)
	}
	// Held at the first statement: not free, whatever the later reading says.
	f = newPeerFake([]string{usageLine, lockLine(u)})
	f.freeOf = i64(0)
	f.leaseHolder = i64(9)
	st, err = mysql.NewClaimOn(f.conn(t)).FinalRead(context.Background(), "", lease)
	if err != nil || st.LeaseFree || !st.LeaseRead || st.LeaseHolder != 9 {
		t.Errorf("held lease: %+v, %v", st, err)
	}
	// NULL at the first statement: not free.
	f = newPeerFake([]string{usageLine, lockLine(u)})
	st, err = mysql.NewClaimOn(f.conn(t)).FinalRead(context.Background(), "", lease)
	if err != nil || st.LeaseFree {
		t.Errorf("NULL lease: %+v, %v", st, err)
	}
	// A marker whose nonce names another lease than the one asked about: not free.
	f = newPeerFake([]string{usageLine, lockLine(mysql.LockMarkerNameU(testUUID, "0000000000000001", 1_799_999_900))})
	f.freeOf = i64(1)
	st, err = mysql.NewClaimOn(f.conn(t)).FinalRead(context.Background(), "", lease)
	if err != nil || st.LeaseFree {
		t.Errorf("other nonce: %+v, %v", st, err)
	}
	// A bad lease name: an error, nothing read.
	f = newPeerFake([]string{usageLine})
	if _, err := mysql.NewClaimOn(f.conn(t)).FinalRead(context.Background(), "", "bad"); err == nil || len(f.log()) != 0 {
		t.Errorf("bad lease name: %v, %q", err, f.log())
	}
}

// TestWaitLeaseFree: polls until free; NULL and a held lock are "not free";
// a budget that runs out names the last holder seen; a failing statement ends
// the wait.
func TestWaitLeaseFree(t *testing.T) {
	ctx := context.Background()
	lease := mysql.LeaseLockName(leaseNonce)
	var mu sync.Mutex
	polls := 0
	f := &lkFake{answer: func(q string, args []driver.Value) ([]driver.Value, error) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(q, "SELECT IS_FREE_LOCK") {
			polls++
			switch {
			case polls <= 2:
				return []driver.Value{int64(0)}, nil
			case polls == 3:
				return []driver.Value{nil}, nil // NULL: not free
			}
			return []driver.Value{int64(1)}, nil
		}
		return []driver.Value{int64(1000 + int64(polls))}, nil
	}}
	c := mysql.NewClaimOn(f.conn(t))
	holder, err := c.WaitLeaseFree(ctx, lease, time.Millisecond, 5*time.Second)
	if err != nil || polls != 4 {
		t.Fatalf("WaitLeaseFree = %d, %v after %d polls; want free at the 4th", holder, err, polls)
	}
	if holder != 1003 {
		t.Errorf("last holder = %d, want 1003 (the last poll that read it held)", holder)
	}

	// Budget out: held all along.
	f = &lkFake{answer: func(q string, args []driver.Value) ([]driver.Value, error) {
		if strings.HasPrefix(q, "SELECT IS_FREE_LOCK") {
			return []driver.Value{int64(0)}, nil
		}
		return []driver.Value{int64(55)}, nil
	}}
	start := time.Now()
	holder, err = mysql.NewClaimOn(f.conn(t)).WaitLeaseFree(ctx, lease, 5*time.Millisecond, 60*time.Millisecond)
	if !errors.Is(err, mysql.ErrLeaseHeld) || holder != 55 {
		t.Errorf("budget out: %d, %v; want 55 and ErrLeaseHeld", holder, err)
	}
	if el := time.Since(start); el < 60*time.Millisecond || el > 2*time.Second {
		t.Errorf("waited %v for a 60ms budget", el)
	}

	// A failing statement ends the wait with its error, never "free".
	f = answering(nil, errors.New("connection lost"))
	if _, err := mysql.NewClaimOn(f.conn(t)).WaitLeaseFree(ctx, lease, time.Millisecond, time.Second); err == nil || errors.Is(err, mysql.ErrLeaseHeld) {
		t.Errorf("failing statement: %v", err)
	}
	// A cancelled context ends it.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	f = answering(int64(0), nil)
	if _, err := mysql.NewClaimOn(f.conn(t)).WaitLeaseFree(cctx, lease, time.Millisecond, time.Second); err == nil {
		t.Error("cancelled context: no error")
	}
	// A bad lease name sends nothing.
	f = answering(int64(1), nil)
	if _, err := mysql.NewClaimOn(f.conn(t)).WaitLeaseFree(ctx, "bad", time.Millisecond, time.Second); err == nil || f.sent() != 0 {
		t.Errorf("bad name: %v, %d statements", err, f.sent())
	}
}

// TestRecheckBeforeOpenScripted: the pre-open check passes only with the
// claim owned, the -u marker for self with the nonce, and both flags ON;
// NULL ownership is "not mine".
func TestRecheckBeforeOpenScripted(t *testing.T) {
	ctx := context.Background()
	self := "01234567-89ab-cdef-0123-456789abcdef"
	selfHex := "0123456789abcdef0123456789abcdef"
	mk := func(name string) *peerFake {
		f := newPeerFake([]string{usageLine, lockLine(name)})
		f.ownsOf = i64(1)
		return f
	}
	u := mysql.LockMarkerNameU(selfHex, testNonce, 1_799_999_900)
	if err := mysql.NewClaimOn(mk(u).conn(t)).RecheckBeforeOpen(ctx, testNonce, self); err != nil {
		t.Errorf("all good: %v", err)
	}
	for _, c := range []struct {
		label string
		f     *peerFake
		want  error
	}{
		{"claim not own", func() *peerFake { f := mk(u); f.ownsOf = i64(0); return f }(), mysql.ErrClaimLost},
		{"claim NULL", func() *peerFake { f := mk(u); f.ownsOf = nil; return f }(), mysql.ErrClaimLost},
		{"nobody", mk(mysql.NobodyMarker), mysql.ErrMarkerChanged},
		{"absent", func() *peerFake { f := newPeerFake([]string{usageLine}); f.ownsOf = i64(1); return f }(), mysql.ErrMarkerChanged},
		{"another nonce", mk(mysql.LockMarkerNameU(selfHex, "0000000000000001", 1_799_999_900)), mysql.ErrMarkerChanged},
		{"another server", mk(mysql.LockMarkerNameU("fedcba9876543210fedcba9876543210", testNonce, 1_799_999_900)), mysql.ErrMarkerChanged},
		{"62-character form", mk(mysql.LockMarkerName(selfHex, testNonce, 1_799_999_900)), mysql.ErrMarkerChanged},
	} {
		err := mysql.NewClaimOn(c.f.conn(t)).RecheckBeforeOpen(ctx, testNonce, self)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.label, err, c.want)
		}
	}
	// A claim check that fails sends no marker read.
	f := mk(u)
	f.ownsOf = i64(0)
	mysql.NewClaimOn(f.conn(t)).RecheckBeforeOpen(ctx, testNonce, self)
	for _, q := range f.log() {
		if strings.HasPrefix(q, "SHOW GRANTS") {
			t.Errorf("marker read after a lost claim: %q", f.log())
		}
	}
	// A malformed nonce or uuid sends nothing.
	f = mk(u)
	for _, bad := range [][2]string{{"zz", self}, {testNonce, "not a uuid"}, {"", self}} {
		if err := mysql.NewClaimOn(f.conn(t)).RecheckBeforeOpen(ctx, bad[0], bad[1]); err == nil {
			t.Errorf("RecheckBeforeOpen(%q, %q) accepted", bad[0], bad[1])
		}
	}
	if len(f.log()) != 0 {
		t.Errorf("statements for a malformed input: %q", f.log())
	}
}

// TestWaitLeaseFreeBudgetBoundsSlowStatements: an old master that answers each
// statement slowly does not stretch the wait past its budget (R244).
func TestWaitLeaseFreeBudgetBoundsSlowStatements(t *testing.T) {
	lease := mysql.LeaseLockName(leaseNonce)
	f := &lkFake{delay: 5 * time.Second, answer: func(string, []driver.Value) ([]driver.Value, error) {
		return []driver.Value{int64(0)}, nil
	}}
	start := time.Now()
	_, err := mysql.NewClaimOn(f.conn(t)).WaitLeaseFree(context.Background(), lease, 10*time.Millisecond, 300*time.Millisecond)
	el := time.Since(start)
	if !errors.Is(err, mysql.ErrLeaseHeld) {
		t.Errorf("err = %v, want ErrLeaseHeld", err)
	}
	if el < 250*time.Millisecond || el > 2*time.Second {
		t.Errorf("a 300ms budget took %v with 5s statements", el)
	}
	// The caller's own cancellation is still its own error, not "held".
	cctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, err := mysql.NewClaimOn(f.conn(t)).WaitLeaseFree(cctx, lease, 10*time.Millisecond, 10*time.Second); err == nil || errors.Is(err, mysql.ErrLeaseHeld) {
		t.Errorf("cancelled caller: %v", err)
	}
}
