package store

import (
	"errors"
	"fmt"
)

// SetServerBackup stores the server's backup folder (dir, "" for none)
// and the age in hours past which its newest file is stale, as given: the
// form that takes them checks them, and raises the folder setting's
// generation (BackupGen) in the same UPDATE, at every save, so two saves
// within one second differ (spec 5.10). ErrNotFound for an unknown
// server. It is the only writer of backup_dir.
func (s *Store) SetServerBackup(id int64, dir string, maxAgeHours int) error {
	err := s.execOne(`UPDATE servers SET backup_dir = ?, backup_max_age_hours = ?, backup_gen = backup_gen + 1 WHERE id = ?`,
		dir, maxAgeHours, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("set server backup: %w", err)
	}
	return err
}
