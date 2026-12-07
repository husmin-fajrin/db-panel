package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrAlertOpen is OpenAlert's error when an alert of the same kind is
// already open for the server.
var ErrAlertOpen = errors.New("peringatan sudah terbuka")

// Telegram delivery states of an alert.
const (
	TelegramPending = "pending"
	TelegramSent    = "sent"
	TelegramFailed  = "failed"
	// TelegramRecovered: the alert is closed and needs nothing more; its
	// recovery message went out, or there was nothing to recover from.
	TelegramRecovered = "recovered_sent"
)

// Alert is a condition that needs attention, open until ClosedAt is set.
type Alert struct {
	ID                           int64
	Kind                         string
	ServerID, TopologyID         int64
	OpenedAt                     time.Time
	ClosedAt, LastNotifiedAt     *time.Time
	NotifyCount                  int
	Message                      string
	TelegramState, TelegramError string
	// CloseReason says, in words, why a closed alert did not recover (its
	// server stopped being judged); "" for a recovery or an open alert.
	CloseReason string
	// Episode tells the openings of the row apart (ReopenAlert): 0 until
	// the alert is first reopened, then larger at every reopen. The
	// notifier's writes name it (SetAlertNotified, SetAlertTelegramState)
	// so that a send that was in flight when the alert closed and reopened
	// does not mark the new episode. It is the largest rowid of the
	// alert's alert_opens rows: a reopen inserts a row with a rowid above
	// every rowid in the table and never deletes the alert's newest row,
	// so it only grows while the alert exists (opened_at alone would not
	// do: a reopen within the same second keeps it).
	Episode int64
}

// alertEpisode is the Episode of the alerts row in scope (see Alert).
const alertEpisode = `(SELECT COALESCE(MAX(o.rowid), 0) FROM alert_opens o WHERE o.alert_id = alerts.id)`

const alertColumns = `id, kind, server_id, topology_id, opened_at, closed_at, last_notified_at, notify_count, message, telegram_state, telegram_error, close_reason, ` + alertEpisode

func scanAlert(r rowScanner) (Alert, error) {
	var (
		a        Alert
		opened   string
		closed   sql.NullString
		notified sql.NullString
	)
	if err := r.Scan(&a.ID, &a.Kind, &a.ServerID, &a.TopologyID, &opened, &closed, &notified,
		&a.NotifyCount, &a.Message, &a.TelegramState, &a.TelegramError, &a.CloseReason, &a.Episode); err != nil {
		return Alert{}, err
	}
	var err error
	if a.OpenedAt, err = parseTime(opened); err != nil {
		return Alert{}, err
	}
	if a.ClosedAt, err = parseNullTime(closed); err != nil {
		return Alert{}, err
	}
	if a.LastNotifiedAt, err = parseNullTime(notified); err != nil {
		return Alert{}, err
	}
	return a, nil
}

func (s *Store) queryAlerts(query string, args ...any) ([]Alert, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("list alerts: %w", err)
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, fmt.Errorf("scan alert: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// OpenAlert opens an alert (ClosedAt and the notification fields of a are
// ignored; it starts pending) and returns its id. It fails with ErrAlertOpen
// when an alert of the same kind is already open for the server.
func (s *Store) OpenAlert(a Alert) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO alerts (kind, server_id, topology_id, opened_at, message) VALUES (?, ?, ?, ?, ?)`,
		a.Kind, a.ServerID, a.TopologyID, formatTime(a.OpenedAt), a.Message)
	if err != nil {
		// A partial unique index reports its columns, not its name.
		if strings.Contains(err.Error(), "UNIQUE constraint failed: alerts.kind, alerts.server_id") {
			return 0, ErrAlertOpen
		}
		return 0, fmt.Errorf("open alert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("open alert: %w", err)
	}
	return id, nil
}

// GetOpenAlert returns the open alert of kind for the server, or
// ErrNotFound.
func (s *Store) GetOpenAlert(kind string, serverID int64) (Alert, error) {
	a, err := scanAlert(s.db.QueryRow(`SELECT `+alertColumns+` FROM alerts
		WHERE kind = ? AND server_id = ? AND closed_at IS NULL`, kind, serverID))
	if errors.Is(err, sql.ErrNoRows) {
		return Alert{}, ErrNotFound
	}
	if err != nil {
		return Alert{}, fmt.Errorf("get open alert: %w", err)
	}
	return a, nil
}

// CloseAlert closes an open alert; ErrNotFound if there is none with this id
// or it is already closed.
func (s *Store) CloseAlert(id int64, now time.Time) error {
	return s.CloseAlertWithReason(id, now, "")
}

// CloseAlertWithReason closes an open alert that did not recover, saying
// why (Alert.CloseReason); "" is a recovery.
func (s *Store) CloseAlertWithReason(id int64, now time.Time, reason string) error {
	return s.execOne(`UPDATE alerts SET closed_at = ?, close_reason = ? WHERE id = ? AND closed_at IS NULL`,
		formatTime(now), reason, id)
}

// ReopenAlert reopens the server's last closed alert of kind when it
// closed within window before now; ok false when there is none (K48). Only
// the newest alert of kind for the server is reopened, and only when it
// belongs to topologyID too, so an alert about another topology is never
// reopened in place of a new one. A close stamped after now (the clock was
// set back) is outside the window.
//
// The reopened alert is open again as of now, with msg as its message and
// no close reason, and its Telegram record is cleared (pending, never
// sent), so the notifier sends it as a new alert. Its opens are kept in
// alert_opens for flap control (PreviousAlertClosedAt,
// CountAlertsOpenedSince), those older than window dropped. All in one
// transaction: an opener racing it finds the alert open (OpenAlert then
// fails with ErrAlertOpen).
func (s *Store) ReopenAlert(kind string, serverID, topologyID int64, now time.Time, window time.Duration, msg string) (id int64, ok bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, fmt.Errorf("reopen alert: %w", err)
	}
	defer tx.Rollback()
	var (
		topo           int64
		opened, closed sql.NullString
	)
	err = tx.QueryRow(`SELECT id, topology_id, opened_at, closed_at FROM alerts WHERE kind = ? AND server_id = ?
		ORDER BY id DESC LIMIT 1`, kind, serverID).Scan(&id, &topo, &opened, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("reopen alert: %w", err)
	}
	if !closed.Valid || topo != topologyID {
		return 0, false, nil
	}
	closedAt, err := parseTime(closed.String)
	if err != nil {
		return 0, false, err
	}
	if closedAt.After(now) || now.Sub(closedAt) > window {
		return 0, false, nil
	}
	var history int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM alert_opens WHERE alert_id = ?`, id).Scan(&history); err != nil {
		return 0, false, fmt.Errorf("reopen alert: %w", err)
	}
	if history == 0 { // its first reopen: keep its first open too
		if _, err := tx.Exec(`INSERT INTO alert_opens (alert_id, opened_at) VALUES (?, ?)`, id, opened.String); err != nil {
			return 0, false, fmt.Errorf("reopen alert: %w", err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO alert_opens (alert_id, opened_at, prev_closed_at) VALUES (?, ?, ?)`,
		id, formatTime(now), closed.String); err != nil {
		return 0, false, fmt.Errorf("reopen alert: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM alert_opens WHERE alert_id = ? AND (opened_at < ? OR opened_at > ?)`,
		id, formatTime(now.Add(-window)), formatTime(now)); err != nil {
		return 0, false, fmt.Errorf("reopen alert: %w", err)
	}
	res, err := tx.Exec(`UPDATE alerts SET opened_at = ?, closed_at = NULL, close_reason = '', message = ?,
		telegram_state = ?, telegram_error = '', last_notified_at = NULL, notify_count = 0
		WHERE id = ? AND closed_at IS NOT NULL`, formatTime(now), msg, TelegramPending, id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: alerts.kind, alerts.server_id") {
			return 0, false, ErrAlertOpen
		}
		return 0, false, fmt.Errorf("reopen alert: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return 0, false, fmt.Errorf("reopen alert: %d rows, %v", n, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("reopen alert: %w", err)
	}
	return id, true, nil
}

// PreviousAlertClosedAt is when the alert of kind for the server closed
// before alert id last opened: for a reopened alert its own close before
// the reopen, otherwise when the alert before it (the newest older one)
// closed; nil when there is none or it is still open.
func (s *Store) PreviousAlertClosedAt(kind string, serverID, id int64) (*time.Time, error) {
	var closed sql.NullString
	err := s.db.QueryRow(`SELECT prev_closed_at FROM alert_opens WHERE alert_id = ? AND prev_closed_at IS NOT NULL
		ORDER BY rowid DESC LIMIT 1`, id).Scan(&closed)
	if err == nil {
		return parseNullTime(closed)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("previous alert: %w", err)
	}
	err = s.db.QueryRow(`SELECT closed_at FROM alerts WHERE kind = ? AND server_id = ? AND id < ?
		ORDER BY id DESC LIMIT 1`, kind, serverID, id).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("previous alert: %w", err)
	}
	return parseNullTime(closed)
}

// LaterAlertExists reports whether an alert of kind for the server was
// opened after alert id and before before.
func (s *Store) LaterAlertExists(kind string, serverID, id int64, before time.Time) (bool, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM alerts WHERE kind = ? AND server_id = ? AND id > ? AND opened_at < ?`,
		kind, serverID, id, formatTime(before)).Scan(&n); err != nil {
		return false, fmt.Errorf("later alert: %w", err)
	}
	return n > 0, nil
}

// CountAlertsOpenedSince counts the opens of alerts of kind for the
// server at or after since: one per alert never reopened, and each open
// kept in alert_opens of a reopened one (ReopenAlert keeps those of its
// window).
func (s *Store) CountAlertsOpenedSince(kind string, serverID int64, since time.Time) (int, error) {
	var n int
	at := formatTime(since)
	if err := s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM alerts a WHERE a.kind = ? AND a.server_id = ? AND a.opened_at >= ?
			AND NOT EXISTS (SELECT 1 FROM alert_opens o WHERE o.alert_id = a.id))
		+ (SELECT COUNT(*) FROM alert_opens o JOIN alerts a ON a.id = o.alert_id
			WHERE a.kind = ? AND a.server_id = ? AND o.opened_at >= ?)`,
		kind, serverID, at, kind, serverID, at).Scan(&n); err != nil {
		return 0, fmt.Errorf("count alerts: %w", err)
	}
	return n, nil
}

// AlertsOpenedBetween returns the server's alerts opened in [from, to),
// closed ones included, oldest first.
func (s *Store) AlertsOpenedBetween(serverID int64, from, to time.Time) ([]Alert, error) {
	return s.queryAlerts(`SELECT `+alertColumns+` FROM alerts WHERE server_id = ? AND opened_at >= ? AND opened_at < ?
		ORDER BY opened_at, id`, serverID, formatTime(from), formatTime(to))
}

// ListOpenAlerts returns all open alerts, oldest first.
func (s *Store) ListOpenAlerts() ([]Alert, error) {
	return s.queryAlerts(`SELECT ` + alertColumns + ` FROM alerts WHERE closed_at IS NULL ORDER BY opened_at, id`)
}

// ListAlerts returns alerts opened at or after since, newest first, at most
// limit.
func (s *Store) ListAlerts(since time.Time, limit int) ([]Alert, error) {
	return s.queryAlerts(`SELECT `+alertColumns+` FROM alerts WHERE opened_at >= ?
		ORDER BY opened_at DESC, id DESC LIMIT ?`, formatTime(since), limit)
}

// SetAlertNotified records a Telegram delivery attempt for episode of
// alert id (Alert.Episode as the notifier read it): its time, state
// (TelegramSent, TelegramFailed or TelegramRecovered) and error text. A
// sent notification raises notify_count. ErrNotFound, changing nothing,
// when the alert is gone or was reopened since (another episode).
func (s *Store) SetAlertNotified(id, episode int64, now time.Time, state, errText string) error {
	inc := 0
	if state == TelegramSent {
		inc = 1
	}
	return s.execOne(`UPDATE alerts SET last_notified_at = ?, telegram_state = ?, telegram_error = ?,
		notify_count = notify_count + ? WHERE id = ? AND `+alertEpisode+` = ?`,
		formatTime(now), state, errText, inc, id, episode)
}

// ListAlertsToNotify returns the alerts the notifier still has work on:
// open ones, and closed ones not yet TelegramRecovered; oldest first.
func (s *Store) ListAlertsToNotify() ([]Alert, error) {
	return s.queryAlerts(`SELECT `+alertColumns+` FROM alerts
		WHERE closed_at IS NULL OR telegram_state != ? ORDER BY opened_at, id`, TelegramRecovered)
}

// SetAlertTelegramState sets the Telegram state and error text of episode
// of alert id without recording a delivery: notify_count and
// last_notified_at stay. ErrNotFound, changing nothing, when the alert is
// gone or was reopened since (another episode).
func (s *Store) SetAlertTelegramState(id, episode int64, state, errText string) error {
	return s.execOne(`UPDATE alerts SET telegram_state = ?, telegram_error = ? WHERE id = ? AND `+alertEpisode+` = ?`,
		state, errText, id, episode)
}

// SetAlertMessage replaces an alert's message.
func (s *Store) SetAlertMessage(id int64, message string) error {
	return s.execOne(`UPDATE alerts SET message = ? WHERE id = ?`, message, id)
}

// PruneAlertsClosedBefore deletes the alerts closed before t and returns how
// many it deleted; open alerts are never touched.
func (s *Store) PruneAlertsClosedBefore(t time.Time) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM alerts WHERE closed_at IS NOT NULL AND closed_at < ?`, formatTime(t))
	if err != nil {
		return 0, fmt.Errorf("prune alerts: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("prune alerts: %w", err)
	}
	return n, nil
}
