package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// States of a replica's MySQL account.
const (
	// AccountCreating: the row is written, the account may or may not be
	// on the master yet. It is never a debt.
	AccountCreating = "membuat"
	// AccountActive: the replica's account; the current master must have it.
	AccountActive = "aktif"
	// AccountDrop: the account must not exist on the current master. Its
	// password is forgotten, and it never leaves this state.
	AccountDrop = "hapus"
)

// ReplicaAccount is the replication account of one replica. The row is
// written before the master is asked for the account, and stays after the
// server is deleted, until the topology is.
type ReplicaAccount struct {
	ID, TopologyID, ServerID int64
	ServerName, Name, Host   string
	PasswordEnc              []byte // sealed by the caller; nil once state is "hapus"
	State                    string
	// EnsuredOn and DroppedOn are the master server that last was known
	// to have the account, and to be clean of it; 0 when none.
	EnsuredOn, DroppedOn int64
	LastError, AgentIP   string
	CreatedAt, ChangedAt time.Time
	// UnsettledUntil: until then a command that creates the account, not
	// answered, may still be running on a master; zero when none.
	UnsettledUntil time.Time
}

const accountColumns = `a.id, a.topology_id, a.server_id, a.server_name, a.name, a.host, a.password_enc, a.state,
	a.ensured_on, a.dropped_on, a.last_error, a.agent_ip, a.created_at, a.changed_at, a.unsettled_until`

func scanAccount(r rowScanner) (ReplicaAccount, error) {
	var (
		a                ReplicaAccount
		created, changed string
		unsettled        string
	)
	if err := r.Scan(&a.ID, &a.TopologyID, &a.ServerID, &a.ServerName, &a.Name, &a.Host, &a.PasswordEnc, &a.State,
		&a.EnsuredOn, &a.DroppedOn, &a.LastError, &a.AgentIP, &created, &changed, &unsettled); err != nil {
		return ReplicaAccount{}, err
	}
	var err error
	if a.CreatedAt, err = parseTime(created); err != nil {
		return ReplicaAccount{}, err
	}
	if a.ChangedAt, err = parseTime(changed); err != nil {
		return ReplicaAccount{}, err
	}
	if unsettled != "" {
		if a.UnsettledUntil, err = parseTime(unsettled); err != nil {
			return ReplicaAccount{}, err
		}
	}
	return a, nil
}

func (s *Store) queryAccounts(query string, args ...any) ([]ReplicaAccount, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("list replica accounts: %w", err)
	}
	defer rows.Close()
	var out []ReplicaAccount
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, fmt.Errorf("scan replica account: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list replica accounts: %w", err)
	}
	return out, nil
}

// AddReplicaAccount writes a new row in state AccountCreating. Of a, the
// ids, names, host, sealed password, agent address and CreatedAt (now when
// zero) are stored. A name already used, in any state, is an error.
func (s *Store) AddReplicaAccount(a ReplicaAccount) (ReplicaAccount, error) {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	created := formatTime(a.CreatedAt)
	res, err := s.db.Exec(`INSERT INTO replica_accounts
		(topology_id, server_id, server_name, name, host, password_enc, state, agent_ip, created_at, changed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.TopologyID, a.ServerID, a.ServerName, a.Name, a.Host, a.PasswordEnc, AccountCreating, a.AgentIP, created, created)
	if err != nil {
		return ReplicaAccount{}, fmt.Errorf("insert replica account: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return ReplicaAccount{}, fmt.Errorf("insert replica account: %w", err)
	}
	out, err := scanAccount(s.db.QueryRow(`SELECT `+accountColumns+` FROM replica_accounts a WHERE a.id = ?`, id))
	if err != nil {
		return ReplicaAccount{}, fmt.Errorf("read replica account: %w", err)
	}
	return out, nil
}

// ActivateReplicaAccount makes a creating account the active one. It
// changes nothing on an active account. ErrNotFound when there is no such
// row, or it is marked for dropping: that one never comes back.
func (s *Store) ActivateReplicaAccount(id int64, at time.Time) error {
	return s.execOne(`UPDATE replica_accounts SET changed_at = CASE WHEN state = ? THEN changed_at ELSE ? END, state = ?
		WHERE id = ? AND state IN (?, ?)`,
		AccountActive, formatTime(at), AccountActive, id, AccountCreating, AccountActive)
}

// markDrop is the SET clause that moves rows to AccountDrop and forgets
// their passwords; its arguments are formatTime(at) and AccountDrop. A row
// entering the state also forgets any earlier drop, so the drop is owed.
const markDrop = `changed_at = CASE WHEN state = 'hapus' THEN changed_at ELSE ? END,
	dropped_on = CASE WHEN state = 'hapus' THEN dropped_on ELSE 0 END, state = ?, password_enc = NULL`

// MarkAccountDrop marks the account for dropping, whatever its state, and
// forgets its password.
func (s *Store) MarkAccountDrop(id int64, at time.Time) error {
	return s.execOne(`UPDATE replica_accounts SET `+markDrop+` WHERE id = ?`, formatTime(at), AccountDrop, id)
}

// DropCreatingAccount is MarkAccountDrop only for an account still in
// state AccountCreating; false, and nothing changed, when it is not.
func (s *Store) DropCreatingAccount(id int64, at time.Time) (bool, error) {
	err := s.execOne(`UPDATE replica_accounts SET `+markDrop+` WHERE id = ? AND state = ?`,
		formatTime(at), AccountDrop, id, AccountCreating)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("drop creating account: %w", err)
	}
	return true, nil
}

// MarkOtherAccountsDrop marks every account of the server but keepID for
// dropping, and returns how many it newly marked.
func (s *Store) MarkOtherAccountsDrop(serverID, keepID int64, at time.Time) (int, error) {
	res, err := s.db.Exec(`UPDATE replica_accounts SET `+markDrop+` WHERE server_id = ? AND id != ? AND state != ?`,
		formatTime(at), AccountDrop, serverID, keepID, AccountDrop)
	if err != nil {
		return 0, fmt.Errorf("drop other accounts: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("drop other accounts: %w", err)
	}
	return int(n), nil
}

// SetAccountEnsured records that the master server masterID has the
// account, and forgets the error of earlier attempts. On an account marked
// for dropping that masterID was recorded clean of (the ensure landed after
// the drop), that record is withdrawn instead, so the drop is owed again,
// and the error is kept.
func (s *Store) SetAccountEnsured(id, masterID int64, at time.Time) error {
	return s.execOne(`UPDATE replica_accounts SET
		dropped_on = CASE WHEN state = ? AND dropped_on = ? THEN 0 ELSE dropped_on END,
		last_error = CASE WHEN state = ? AND dropped_on = ? THEN last_error ELSE '' END,
		ensured_on = ?, changed_at = ? WHERE id = ?`,
		AccountDrop, masterID, AccountDrop, masterID, masterID, formatTime(at), id)
}

// SetAccountDropped records that the master server masterID is clean of
// the account, and forgets the error of earlier attempts.
func (s *Store) SetAccountDropped(id, masterID int64, at time.Time) error {
	return s.execOne(`UPDATE replica_accounts SET dropped_on = ?, last_error = '', changed_at = ? WHERE id = ?`,
		masterID, formatTime(at), id)
}

// SetAccountError records why the last attempt on the account failed.
func (s *Store) SetAccountError(id int64, msg string) error {
	return s.execOne(`UPDATE replica_accounts SET last_error = ? WHERE id = ?`, msg, id)
}

// SetAccountUnsettled records until when an unanswered command that creates
// the account may still be running; the zero time clears it.
func (s *Store) SetAccountUnsettled(id int64, until time.Time) error {
	v := ""
	if !until.IsZero() {
		v = formatTime(until)
	}
	return s.execOne(`UPDATE replica_accounts SET unsettled_until = ? WHERE id = ?`, v, id)
}

// ActiveReplicaAccount returns the server's newest active account, or
// ErrNotFound.
func (s *Store) ActiveReplicaAccount(serverID int64) (ReplicaAccount, error) {
	a, err := scanAccount(s.db.QueryRow(`SELECT `+accountColumns+` FROM replica_accounts a
		WHERE a.server_id = ? AND a.state = ? ORDER BY a.id DESC LIMIT 1`, serverID, AccountActive))
	if errors.Is(err, sql.ErrNoRows) {
		return ReplicaAccount{}, ErrNotFound
	}
	if err != nil {
		return ReplicaAccount{}, fmt.Errorf("get replica account: %w", err)
	}
	return a, nil
}

// ReplicaAccounts returns a topology's accounts, in every state, ordered
// by id.
func (s *Store) ReplicaAccounts(topologyID int64) ([]ReplicaAccount, error) {
	return s.queryAccounts(`SELECT `+accountColumns+` FROM replica_accounts a WHERE a.topology_id = ? ORDER BY a.id`, topologyID)
}

// HeldAccountNames are the names of the accounts any topology's table holds
// as creating or active.
func (s *Store) HeldAccountNames() (map[string]bool, error) {
	rows, err := s.queryAccounts(`SELECT `+accountColumns+` FROM replica_accounts a WHERE a.state IN (?, ?)`,
		AccountCreating, AccountActive)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(rows))
	for _, a := range rows {
		names[a.Name] = true
	}
	return names, nil
}

// AccountDebts returns what the topology's current master still owes:
// active accounts it is not known to have (ensure), and accounts marked
// for dropping it is not known to be clean of (drop). Both are compared
// with the current master, so a promotion revives them.
func (s *Store) AccountDebts(topologyID int64) (ensure, drop []ReplicaAccount, err error) {
	owed, err := s.queryAccounts(`SELECT `+accountColumns+` FROM replica_accounts a
		JOIN topologies t ON t.id = a.topology_id
		WHERE a.topology_id = ?
			AND ((a.state = ? AND a.ensured_on != t.master_server_id) OR (a.state = ? AND a.dropped_on != t.master_server_id))
		ORDER BY a.id`, topologyID, AccountActive, AccountDrop)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range owed {
		if a.State == AccountActive {
			ensure = append(ensure, a)
		} else {
			drop = append(drop, a)
		}
	}
	return ensure, drop, nil
}

// DetachReplicaRow ends a server's life as a replica, in one transaction:
// RemoveReplica, every account of the server marked for dropping, and
// releaseDebt (the source "host:port" its MySQL still follows) recorded
// when it is not "". ErrNotFound, and nothing changed, without a replica
// row.
func (s *Store) DetachReplicaRow(serverID int64, releaseDebt string, at time.Time) error {
	return s.detachReplicaRow(serverID, releaseDebt, 0, at)
}

// DetachUnprovenCandidateRow is DetachReplicaRow for the candidate of a sent
// promote of oldMasterID that is not proven over, recorded with the debt.
func (s *Store) DetachUnprovenCandidateRow(serverID int64, releaseDebt string, oldMasterID int64, at time.Time) error {
	return s.detachReplicaRow(serverID, releaseDebt, oldMasterID, at)
}

func (s *Store) detachReplicaRow(serverID int64, releaseDebt string, oldMasterID int64, at time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	if err := removeReplicaTx(tx, serverID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE replica_accounts SET `+markDrop+` WHERE server_id = ?`,
		formatTime(at), AccountDrop, serverID); err != nil {
		return fmt.Errorf("drop accounts: %w", err)
	}
	if releaseDebt != "" {
		if err := execOneTx(tx, `UPDATE servers SET release_debt = ?, release_debt_master = ?, release_debt_error = ''
			WHERE id = ?`, releaseDebt, oldMasterID, serverID); err != nil {
			return fmt.Errorf("record release debt: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// SetReleaseDebt records the source a released server's MySQL still
// follows; "" clears it, with what the debt carries.
func (s *Store) SetReleaseDebt(serverID int64, source string) error {
	if source == "" {
		return s.execOne(`UPDATE servers SET release_debt = '', release_debt_master = 0, release_debt_error = ''
			WHERE id = ?`, serverID)
	}
	return s.execOne(`UPDATE servers SET release_debt = ? WHERE id = ?`, source, serverID)
}

// CloseReleaseDebtKeepMaster clears the debt of a released candidate that
// became master, and keeps the old master it names for the server page.
func (s *Store) CloseReleaseDebtKeepMaster(serverID int64) error {
	return s.execOne(`UPDATE servers SET release_debt = '', release_debt_error = '' WHERE id = ?`, serverID)
}

// forgetReleasedMasterTx drops what CloseReleaseDebtKeepMaster kept, once
// the panel gives the server a role; a debt still owed keeps it.
func forgetReleasedMasterTx(tx *sql.Tx, serverID int64) error {
	if _, err := tx.Exec(`UPDATE servers SET release_debt_master = 0 WHERE id = ? AND release_debt = ''`, serverID); err != nil {
		return fmt.Errorf("forget released master: %w", err)
	}
	return nil
}

// SetReleaseDebtError records why the last payment of the release debt
// failed.
func (s *Store) SetReleaseDebtError(serverID int64, cause string) error {
	return s.execOne(`UPDATE servers SET release_debt_error = ? WHERE id = ?`, cause, serverID)
}

// SetAgentIP records the address the server's agent last connected from;
// "" when unknown or the panel host itself.
func (s *Store) SetAgentIP(serverID int64, ip string) error {
	return s.execOne(`UPDATE servers SET agent_ip = ? WHERE id = ?`, ip, serverID)
}

// SetAgentIPPaired is SetAgentIP for a connected agent, in one statement:
// it writes only while the server is still paired with the certificate
// certSerial, so a connection that a new pairing replaced changes nothing.
// No row changed is not an error.
func (s *Store) SetAgentIPPaired(serverID int64, certSerial, ip string) error {
	if _, err := s.db.Exec(`UPDATE servers SET agent_ip = ? WHERE id = ? AND paired = 1 AND cert_serial = ?`,
		ip, serverID, certSerial); err != nil {
		return fmt.Errorf("set agent address: %w", err)
	}
	return nil
}

// SetServerAddress sets the address the server is reached at.
func (s *Store) SetServerAddress(serverID int64, address string) error {
	return s.execOne(`UPDATE servers SET address = ? WHERE id = ?`, address, serverID)
}
