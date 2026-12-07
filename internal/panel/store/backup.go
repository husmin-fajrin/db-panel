package store

import (
	"errors"
	"fmt"
)

// SetServerBackup stores the server's backup folder (dir, "" for none)
// and the age in hours past which its newest file is stale, as given: the
// form that takes them checks them. When dir differs from the stored
// folder it raises the folder setting's generation (BackupGen) in the
// same UPDATE, so two saves of different folders within one second
// differ, and a folder set again after another is a new generation (spec
// 5.10); a save of the same folder, or of the age limit alone, keeps it,
// so reports about the folder still set keep counting (ruling R100).
// ErrNotFound for an unknown server. It is the only writer of backup_dir.
func (s *Store) SetServerBackup(id int64, dir string, maxAgeHours int) error {
	err := s.execOne(`UPDATE servers SET backup_dir = ?, backup_max_age_hours = ?,
		backup_gen = CASE WHEN backup_dir = ? THEN backup_gen ELSE backup_gen + 1 END WHERE id = ?`,
		dir, maxAgeHours, dir, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("set server backup: %w", err)
	}
	return err
}
