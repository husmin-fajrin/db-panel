package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// The intent signs of a promote (design item 1): a named MySQL user-level
// lock held by a session of its own on the server that is about to act.
// The candidate holds signPromoteOpen from before it reads the old master
// until the write-opening statements are done; the master's agent holds
// signPromoteUnlock while it opens its own lock, as root's unlock-master
// does while it opens MySQL (CLIUnlockSign). A lock of this kind is
// bound to its session, and a session lives until the statement it runs
// has ended, so a sign cannot be read free while a statement of its
// holder is still in mysqld.
const (
	signPromoteOpen   = "dbpanel_promote_open"   // held on the candidate
	signPromoteUnlock = "dbpanel_promote_unlock" // held on the master
)

// textSignOpenHeld is P130 (design D1): the candidate's sign is held by
// another session. %s is the holder's connection id, or "tidak diketahui".
const textSignOpenHeld = `tanda "sedang membuka tulis" di MySQL server ini dipegang sambungan lain (id %s): ` +
	"perintah pembuka tulis dari promote sebelumnya mungkin masih berjalan, atau sambungan lain memakai nama itu; " +
	"tulis tidak dibuka. Bila ini berulang, mulai ulang MySQL di server ini"

// textSignOpenHeldAfterOpen is P245 (ruling R149): the candidate's sign
// was not taken for a later opening statement, on a path that is reached
// only once writes are open (the replacement session after a settled
// first statement, and finishWriteOpening on a server already writable).
// P130 does not fit there: it says the write was not opened. %s is the
// holder's connection id, or "tidak diketahui".
const textSignOpenHeldAfterOpen = `tanda "sedang membuka tulis" di MySQL server ini dipegang sambungan lain (id %s), ` +
	"jadi perintah pembuka tulis berikutnya tidak dikirim"

// textSignUnlockHeld is P246 (design D8): the master's own unlock sign is
// held by another session, so its agent does not open the promote lock
// this time. %s is the holder's connection id, or "tidak diketahui".
const textSignUnlockHeld = `tanda buka-kunci di MySQL master ini dipegang sambungan lain (id %s); kunci tidak dibuka`

// textSignOpenHeldRestart is P249 (ruling R149, measured in
// TestOpenSignHeldRestartMeasured): the second sentence of P245. A MySQL
// restart ends every session, so a sign that does not go away by itself
// is gone afterwards, and the promote then finishes (the job error goes on
// with "jalankan promote lagi untuk melanjutkan").
const textSignOpenHeldRestart = "Bila tanda itu tidak kunjung lepas, mulai ulang MySQL di server ini (semua sambungan berakhir)"

// textUnlockSignSeen is P131 (design D2): the old master's unlock sign is
// held. The first %s is the old master's host:port, the second the holder's
// connection id as holderText writes it ("tidak diketahui" when it could not
// be read; an id of 0 is possible only from a hostile peer, AG2-8), as P311.
const textUnlockSignSeen = `tanda "sedang membuka kunci" di MySQL master lama %s sedang dipegang (sambungan id %s): ` +
	"agent master sedang membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak dibuka di server ini"

// holderText is a sign holder's connection id for a text, "tidak diketahui"
// when it could not be read (0): no connection has id 0.
func holderText(holder uint64) string {
	if holder == 0 {
		return "tidak diketahui"
	}
	return strconv.FormatUint(holder, 10)
}

// openedSignRefusal is the cause of a sign not taken on a path where
// writes are already open: P245 for a sign held by another session, the
// error itself for anything else (a connection that could not be made
// says nothing about a holder).
func openedSignRefusal(err error) error {
	var held signHeldError
	if !errors.As(err, &held) {
		return err
	}
	return fmt.Errorf(textSignOpenHeldAfterOpen+". "+textSignOpenHeldRestart, holderText(held.Holder))
}

// signConn is one MySQL session of its own holding a sign: closing it
// ends the session (it never goes back to a pool), which is the only way
// the sign is given up.
type signConn struct {
	db   *sql.DB
	conn *sql.Conn
	id   uint64
	sign string

	closeOnce sync.Once
	closeErr  error
}

// signHeldError: GET_LOCK(sign, 0) did not answer 1; Holder is
// IS_USED_LOCK(sign) read right after (0 when it read NULL by then).
type signHeldError struct {
	Sign   string
	Holder uint64
}

func (e signHeldError) Error() string {
	holder := holderText(e.Holder)
	switch e.Sign {
	case signPromoteOpen:
		return fmt.Sprintf(textSignOpenHeld, holder)
	case signPromoteUnlock:
		return fmt.Sprintf(textSignUnlockHeld, holder)
	}
	// Not reachable: takeSign is called with the two signs above only.
	return fmt.Sprintf("sign %s is held by connection %s", e.Sign, holder)
}

// signReleaseTimeout bounds the RELEASE_LOCK Close sends before it ends
// the session.
const signReleaseTimeout = 2 * time.Second

// takeSign opens a session on h and takes sign with GET_LOCK(sign, 0);
// it never waits. On any error nothing is held and the session is closed.
//
// The session is a pool of its own with one connection (h.Open's pool is
// not shared, and closing a *sql.Conn alone only gives the connection
// back to its pool): Close returns the connection and closes the pool,
// which ends the session.
func takeSign(ctx context.Context, h Host, sign string) (*signConn, error) {
	db, err := h.Open(ctx)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &signConn{db: db, sign: sign}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.conn = conn
	fail := func(err error) (*signConn, error) {
		s.Close()
		return nil, err
	}
	if err := conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&s.id); err != nil {
		return fail(fmt.Errorf("baca CONNECTION_ID(): %w", err))
	}
	// sign is one of the two constants above, never taken from outside.
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK('"+sign+"', 0)").Scan(&got); err != nil {
		return fail(fmt.Errorf("GET_LOCK(%s): %w", sign, err))
	}
	if !got.Valid || got.Int64 != 1 {
		// Another session holds it (0), or GET_LOCK failed (NULL).
		var holder sql.NullInt64
		if err := conn.QueryRowContext(ctx, "SELECT IS_USED_LOCK('"+sign+"')").Scan(&holder); err != nil || !holder.Valid {
			holder = sql.NullInt64{}
		}
		return fail(signHeldError{Sign: sign, Holder: uint64(holder.Int64)})
	}
	return s, nil
}

// Conn is the session's connection: the only one a statement that needs
// the sign may be sent on. A statement on it after the session died fails
// (database/sql does not move a *sql.Conn to another session).
func (s *signConn) Conn() *sql.Conn { return s.conn }

// ID is CONNECTION_ID() of the session.
func (s *signConn) ID() uint64 { return s.id }

// Close gives up the sign and ends the session; it is the only way the
// sign is given up. It first sends RELEASE_LOCK on the session itself, so
// that the sign is free when Close returns (measurement U3(i): the
// session alone goes a few milliseconds after the client closed). The
// RELEASE_LOCK is behind any statement the session still runs, on the
// same connection: it is not answered, and the sign is not released,
// until that statement has ended; on a connection the driver has given
// up on it is never sent. Then the connection goes back to the pool and
// the pool is closed, which ends the session. A session whose statement
// is stuck in mysqld keeps the sign until the statement ends (a session
// ends only between statements): the caller that sent such a statement
// settles it (settleOpen) before it counts the sign as given up.
// Close can be called more than once.
func (s *signConn) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), signReleaseTimeout)
		s.conn.ExecContext(ctx, "DO RELEASE_LOCK('"+s.sign+"')")
		cancel()
		s.conn.Close()
		s.closeErr = s.db.Close()
	})
	return s.closeErr
}
