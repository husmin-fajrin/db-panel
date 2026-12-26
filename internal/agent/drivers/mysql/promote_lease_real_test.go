package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// realWait polls cond for up to 5 s.
func realWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// adminHolder is IS_USED_LOCK(name) read by admin: 0 when nobody holds it.
func adminHolder(t *testing.T, r *cmRig, name string) uint64 {
	t.Helper()
	v := cmMustQ(t, r.admin, "SELECT IS_USED_LOCK(?)", name)
	if !v.Valid {
		return 0
	}
	return uint64(v.Int64)
}

// TestLeaseSessionReal: the lease session on a real mysqld takes the lease,
// holds it on its own pinned connection, loses it with the connection (admin
// KILL) and frees it at Close.
func TestLeaseSessionReal(t *testing.T) {
	r := cmStart(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	host := r.inst.Host()
	name := mysql.LeaseLockName(testNonce)

	// A nonce that is not 16 hex digits opens nothing.
	if s, err := mysql.OpenLease(ctx, host, "zz"); err == nil {
		s.Close()
		t.Fatal("OpenLease accepted a bad nonce")
	}

	s, err := mysql.OpenLease(ctx, host, testNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Name != name || s.ConnID == 0 {
		t.Fatalf("session %q conn %d", s.Name, s.ConnID)
	}
	if got := adminHolder(t, r, name); got != s.ConnID {
		t.Fatalf("admin sees the holder %d, want the session %d", got, s.ConnID)
	}
	if !mysql.OwnRegistered(s.ConnID) {
		t.Error("the lease session is not in the registry of own sessions")
	}
	var wt int64
	if err := s.Conn().QueryRowContext(ctx, "SELECT @@session.wait_timeout").Scan(&wt); err != nil || wt != 31536000 {
		t.Errorf("wait_timeout = %d, %v; want 31536000", wt, err)
	}
	if ok, err := s.Holds(ctx); !ok || err != nil {
		t.Fatalf("Holds = %v, %v; want true", ok, err)
	}
	if err := s.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	// Taken once: a second session for the same nonce is refused and takes
	// nothing from the first.
	if s2, err := mysql.OpenLease(ctx, host, testNonce); err == nil {
		s2.Close()
		t.Fatal("a second lease session for the same nonce was opened")
	}
	if ok, err := s.Holds(ctx); !ok || err != nil {
		t.Fatalf("Holds after the refused second session = %v, %v", ok, err)
	}
	if got := adminHolder(t, r, name); got != s.ConnID {
		t.Fatalf("holder after the refused second session = %d, want %d", got, s.ConnID)
	}

	// The connection is ended from outside: the lease is gone, Holds is
	// false or an error, and the next statement fails; nothing reconnects.
	if _, err := r.admin.ExecContext(ctx, "KILL "+strconv.FormatUint(s.ConnID, 10)); err != nil {
		t.Fatal(err)
	}
	realWait(t, "the lease freed by the kill", func() bool { return adminHolder(t, r, name) == 0 })
	if ok, err := s.Holds(ctx); ok {
		t.Errorf("Holds after KILL = true, %v", err)
	}
	if err := s.Ping(ctx); err == nil {
		t.Error("Ping after KILL succeeded")
	}
	var one int
	if err := s.Conn().QueryRowContext(ctx, "SELECT 1").Scan(&one); err == nil {
		t.Error("a statement on the lease connection after KILL succeeded: it reconnected")
	}
	s.Close()
	s.Close() // twice is harmless
	if mysql.OwnRegistered(s.ConnID) {
		t.Error("the killed lease session is still in the registry after Close")
	}

	// Close frees the lease and ends the session.
	s3, err := mysql.OpenLease(ctx, host, testNonce)
	if err != nil {
		t.Fatalf("a new lease session after the kill: %v", err)
	}
	if got := adminHolder(t, r, name); got != s3.ConnID {
		t.Fatalf("holder = %d, want %d", got, s3.ConnID)
	}
	id := s3.ConnID
	s3.Close()
	realWait(t, "the lease freed by Close", func() bool { return adminHolder(t, r, name) == 0 })
	if mysql.OwnRegistered(id) {
		t.Error("the closed lease session is still in the registry")
	}
	var alive int
	if err := r.admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ?", id).Scan(&alive); err != nil || alive != 0 {
		t.Errorf("the closed lease session is still a connection of the server: %d, %v", alive, err)
	}
}

// claimRig is a rig whose dbpanel_cek carries a -u marker and whose flags
// are ON, with a candidate's credentials for it.
type claimRig struct {
	*cmRig
	cred proto.PeerCred
	self string // the candidate's server_uuid, as MySQL writes it
	hex  string // the same as a marker names it
}

func newClaimRig(t *testing.T) *claimRig {
	t.Helper()
	r := cmStart(t)
	self := "01234567-89ab-cdef-0123-456789abcdef"
	cr := &claimRig{cmRig: r, self: self, hex: strings.ReplaceAll(self, "-", ""),
		cred: vc(t, r.inst.Host(), proto.PeerCred{Host: "127.0.0.1", Port: r.inst.Port, User: "dbpanel_cek", Password: replPassword})}
	cr.setFlags(t, true, true)
	return cr
}

// setFlags sets super_read_only and read_only as admin (a test; the agent's
// statements of this kind go through the helpers).
func (r *claimRig) setFlags(t *testing.T, sro, ro bool) {
	t.Helper()
	on := map[bool]string{true: "ON", false: "OFF"}
	// read_only first when turning on, super_read_only first when turning off.
	qs := []string{"SET GLOBAL read_only = " + on[ro], "SET GLOBAL super_read_only = " + on[sro]}
	if !sro {
		qs[0], qs[1] = qs[1], qs[0]
	}
	for _, q := range qs {
		if _, err := r.admin.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// setMarker makes name the one marker of dbpanel_cek (outside the binary
// log, as the agent writes it); "" removes it.
func (r *claimRig) setMarker(t *testing.T, name string) {
	t.Helper()
	// Under super_read_only even a grant is refused: the flags are off while
	// the marker changes and ON again after (every caller wants them ON).
	r.setFlags(t, false, false)
	defer r.setFlags(t, true, true)
	ctx := context.Background()
	conn, err := r.admin.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{"SET SESSION sql_log_bin=0", "SET SESSION sql_quote_show_create=ON"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := conn.QueryContext(ctx, "SHOW GRANTS FOR dbpanel_cek@'%'")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for rows.Next() {
		var l string
		rows.Scan(&l)
		lines = append(lines, l)
	}
	rows.Close()
	for _, old := range mysql.MarkerSchemas(lines) {
		if _, err := conn.ExecContext(ctx, "REVOKE SELECT ON `"+old+"`.* FROM dbpanel_cek@'%'"); err != nil {
			t.Fatal(err)
		}
	}
	if name != "" {
		if _, err := conn.ExecContext(ctx, "GRANT SELECT ON `"+name+"`.* TO dbpanel_cek@'%'"); err != nil {
			t.Fatal(err)
		}
	}
}

// generalLog returns the statements the server logged for connection id.
func generalLog(t *testing.T, r *cmRig, id uint64) []string {
	t.Helper()
	rows, err := r.admin.Query("SELECT CONVERT(argument USING utf8mb4) FROM mysql.general_log WHERE thread_id = ? ORDER BY event_time", id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s.String)
	}
	return out
}

// TestClaimSessionReal: the claim session on a real mysqld as dbpanel_cek.
func TestClaimSessionReal(t *testing.T) {
	r := newClaimRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	nonce := testNonce
	lease := mysql.LeaseLockName(nonce)
	uName := mysql.LockMarkerNameU(r.hex, nonce, 1_799_999_900)
	r.setMarker(t, uName)

	// openClaim takes the claim; a second one is refused with the holder's id
	// and leaves no connection of its own.
	c, err := mysql.OpenClaim(ctx, r.cred)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := adminHolder(t, r.cmRig, mysql.ClaimLockName); got != c.ConnID || c.ConnID == 0 {
		t.Fatalf("admin sees the claim held by %d, session is %d", got, c.ConnID)
	}
	if mysql.OwnRegistered(c.ConnID) {
		t.Error("the claim session (a session on another server) is in this process's registry")
	}
	_, err = mysql.OpenClaim(ctx, r.cred)
	var held *mysql.ClaimHeldError
	if !errors.As(err, &held) || held.Holder != c.ConnID {
		t.Fatalf("second OpenClaim = %v; want a held error naming %d", err, c.ConnID)
	}
	realWait(t, "the refused claim's connection closed", func() bool {
		var n int
		r.admin.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE USER = 'dbpanel_cek'").Scan(&n)
		return n == 1
	})

	// WaitLeaseFree: a lease held by someone else is waited on up to the
	// budget and its holder named; free at once when nobody holds it.
	holder := cmPinNew(t, r.cmRig)
	holderID := cmConnID(t, holder)
	if v := cmMustQ(t, holder, "SELECT GET_LOCK(?, 0)", lease); !v.Valid || v.Int64 != 1 {
		t.Fatalf("admin GET_LOCK(lease) = %v", v)
	}
	start := time.Now()
	last, err := c.WaitLeaseFree(ctx, lease, 50*time.Millisecond, 400*time.Millisecond)
	if !errors.Is(err, mysql.ErrLeaseHeld) || last != holderID {
		t.Errorf("WaitLeaseFree on a held lease = %d, %v; want %d and ErrLeaseHeld", last, err, holderID)
	}
	if el := time.Since(start); el < 400*time.Millisecond {
		t.Errorf("gave up after %v, before the 400ms budget", el)
	}
	cmMustQ(t, holder, "SELECT RELEASE_LOCK(?)", lease)
	if last, err := c.WaitLeaseFree(ctx, lease, 50*time.Millisecond, 5*time.Second); err != nil {
		t.Errorf("WaitLeaseFree on a free lease = %d, %v", last, err)
	}

	// FinalRead: IS_FREE_LOCK(lease) goes out before SHOW GRANTS and the flags.
	for _, q := range []string{"SET GLOBAL log_output = 'TABLE'", "SET GLOBAL general_log = 'ON'"} {
		if _, err := r.admin.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	defer r.admin.Exec("SET GLOBAL general_log = 'OFF'")
	st, err := c.FinalRead(ctx, "", lease)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Reachable || !st.SuperReadOnly || !st.ReadOnly || !st.LeaseRead || !st.LeaseFree || st.LeaseHolder != 0 {
		t.Errorf("FinalRead state = %+v", st)
	}
	if m, err := st.MarkerReadable(); err == nil {
		t.Errorf("the candidate's own rules read the -u marker as %+v", m)
	}
	if m, err := st.MarkerReadableAny(); err != nil || !m.Lease || m.Nonce != nonce || m.UUID != r.hex {
		t.Errorf("marker = %+v, %v", m, err)
	}
	r.admin.Exec("SET GLOBAL general_log = 'OFF'")
	log := generalLog(t, r.cmRig, c.ConnID)
	idx := func(sub string) int {
		for i, q := range log {
			if strings.Contains(q, sub) {
				return i
			}
		}
		return -1
	}
	// The last FinalRead's statements: from the last IS_FREE_LOCK on.
	free, grants, flags := idx("IS_FREE_LOCK"), idx("SHOW GRANTS"), idx("@@global.super_read_only")
	if free < 0 || grants < 0 || flags < 0 || !(free < grants && grants < flags) {
		t.Errorf("statement order on the claim session (IS_FREE_LOCK %d, SHOW GRANTS %d, flags %d):\n%s", free, grants, flags, strings.Join(log, "\n"))
	}

	// RecheckBeforeOpen: passes, then fails on each of its conditions.
	if err := c.RecheckBeforeOpen(ctx, nonce, r.self); err != nil {
		t.Fatalf("RecheckBeforeOpen with everything in place: %v", err)
	}

	// A flag OFF.
	r.setFlags(t, false, true)
	if err := c.RecheckBeforeOpen(ctx, nonce, r.self); !errors.Is(err, mysql.ErrFlagsNotOn) {
		t.Errorf("super_read_only OFF: %v", err)
	}
	// (read_only cannot be OFF with super_read_only ON: MySQL turns the one on with the other.)
	r.setFlags(t, false, false)
	if err := c.RecheckBeforeOpen(ctx, nonce, r.self); !errors.Is(err, mysql.ErrFlagsNotOn) {
		t.Errorf("both flags OFF: %v", err)
	}
	r.setFlags(t, true, true)
	if err := c.RecheckBeforeOpen(ctx, nonce, r.self); err != nil {
		t.Errorf("flags back ON: %v", err)
	}

	// The marker changed: nobody, another nonce, another server, the 62-character form, none.
	for label, name := range map[string]string{
		"nobody":            mysql.NobodyMarker,
		"another nonce":     mysql.LockMarkerNameU(r.hex, "0000000000000001", 1_799_999_900),
		"another server":    mysql.LockMarkerNameU("fedcba9876543210fedcba9876543210", nonce, 1_799_999_900),
		"62-character form": mysql.LockMarkerName(r.hex, nonce, 1_799_999_900),
		"none":              "",
	} {
		r.setMarker(t, name)
		if err := c.RecheckBeforeOpen(ctx, nonce, r.self); !errors.Is(err, mysql.ErrMarkerChanged) {
			t.Errorf("marker %s: %v", label, err)
		}
	}
	r.setMarker(t, uName)
	if err := c.RecheckBeforeOpen(ctx, nonce, r.self); err != nil {
		t.Errorf("marker back: %v", err)
	}

	// The claim not own: released from the inside (then NULL), and then taken
	// by another session of dbpanel_cek.
	if v := cmMustQ(t, c.ClaimConn(), "SELECT RELEASE_LOCK(?)", mysql.ClaimLockName); !v.Valid || v.Int64 != 1 {
		t.Fatalf("RELEASE_LOCK = %v", v)
	}
	if err := c.RecheckBeforeOpen(ctx, nonce, r.self); !errors.Is(err, mysql.ErrClaimLost) {
		t.Errorf("claim released: %v", err)
	}
	other := r.repl(t)
	otherConn, _ := cmPin(t, other)
	if v := cmMustQ(t, otherConn, "SELECT GET_LOCK(?, 0)", mysql.ClaimLockName); !v.Valid || v.Int64 != 1 {
		t.Fatalf("another session's GET_LOCK(claim) = %v", v)
	}
	if err := c.RecheckBeforeOpen(ctx, nonce, r.self); !errors.Is(err, mysql.ErrClaimLost) {
		t.Errorf("claim held by another session: %v", err)
	}
	cmMustQ(t, otherConn, "SELECT RELEASE_LOCK(?)", mysql.ClaimLockName)

	// The session itself gone (admin KILL): the claim is lost, and the check says so.
	c2, err := mysql.OpenClaim(ctx, r.cred)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err := r.admin.Exec("KILL " + strconv.FormatUint(c2.ConnID, 10)); err != nil {
		t.Fatal(err)
	}
	realWait(t, "the claim freed by the kill", func() bool { return adminHolder(t, r.cmRig, mysql.ClaimLockName) == 0 })
	if err := c2.RecheckBeforeOpen(ctx, nonce, r.self); !errors.Is(err, mysql.ErrClaimLost) {
		t.Errorf("claim session killed: %v", err)
	}
	if _, err := c2.FinalRead(ctx, "", lease); err == nil {
		t.Error("FinalRead on a killed claim session succeeded")
	}
	if _, err := c2.WaitLeaseFree(ctx, lease, 10*time.Millisecond, time.Second); err == nil || errors.Is(err, mysql.ErrLeaseHeld) {
		t.Errorf("WaitLeaseFree on a killed claim session: %v", err)
	}

	// Close frees the claim.
	c3, err := mysql.OpenClaim(ctx, r.cred)
	if err != nil {
		t.Fatalf("claim after the kill: %v", err)
	}
	c3.Close()
	realWait(t, "the claim freed by Close", func() bool { return adminHolder(t, r.cmRig, mysql.ClaimLockName) == 0 })
}
