package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// User is a panel login account.
type User struct {
	ID           int64
	Username     string
	PasswordHash string
}

// CreateUser adds a user; the username must be unique.
func (s *Store) CreateUser(username, hash string) error {
	// The audit log's actor for what no panel user asked for: a user of
	// that name would make those rows read as the user's.
	if strings.EqualFold(strings.TrimSpace(username), AuditUserAgent) {
		return errors.New(textUsernameReserved)
	}
	_, err := s.db.Exec(`INSERT INTO users (username, password_hash) VALUES (?, ?)`, username, hash)
	if err != nil {
		if isUniqueViolation(err, "users.username") {
			return errors.New("nama pengguna sudah ada")
		}
		return fmt.Errorf("insert user: %w", err)
	}
	return nil
}

// textUsernameReserved is P66 (not in the spec): CreateUser's refusal of
// AuditUserAgent as a username.
const textUsernameReserved = "Nama pengguna itu dipakai sistem; pilih nama lain."

// GetUser returns the user with the given username, or ErrNotFound.
func (s *Store) GetUser(username string) (User, error) {
	var u User
	err := s.db.QueryRow(`SELECT id, username, password_hash FROM users WHERE username = ?`, username).
		Scan(&u.ID, &u.Username, &u.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

// SetPasswordHash replaces a user's password hash, or returns ErrNotFound.
func (s *Store) SetPasswordHash(username, hash string) error {
	return s.execOne(`UPDATE users SET password_hash = ? WHERE username = ?`, hash, username)
}

// ResetPassword is SetPasswordHash of user u for a root command, with its
// audit row in the same transaction; the row holds no password.
func (s *Store) ResetPassword(u User, hash string, now time.Time) error {
	return s.updateAudited(AuditEntry{TS: now, Username: AuditUserCLI, Action: "password_reset_cli",
		TargetKind: "user", TargetID: u.ID, DetailJSON: "{}", Outcome: "ok"},
		`UPDATE users SET password_hash = ? WHERE id = ?`, hash, u.ID)
}

// CountUsers returns the number of users.
func (s *Store) CountUsers() (int, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return n, nil
}
