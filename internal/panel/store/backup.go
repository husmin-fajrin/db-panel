package store

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
)

// newBackupGen is a new generation of a backup folder setting: a random
// positive 63-bit value, never 0 (a server whose folder was never saved).
// It is not the old one plus 1: a panel.db restored from before a change
// would otherwise draw again a generation an agent still holds a state under
// (PC-4).
func newBackupGen() (int64, error) {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, fmt.Errorf("backup generation: %w", err)
		}
		if g := int64(binary.BigEndian.Uint64(b[:]) >> 1); g > 0 {
			return g, nil
		}
	}
}

// SetServerBackup stores the server's backup folder (dir, "" for none)
// and the age in hours past which its newest file is stale, as given: the
// form that takes them checks them. When dir differs from the stored
// folder it raises the folder setting's generation (BackupGen) in the
// same UPDATE, so two saves of different folders within one second
// differ, and a folder set again after another is a new generation (spec
// 5.10; a random one, not the old plus 1, PC-4); a save of the same folder, or of the age limit alone, keeps it,
// so reports about the folder still set keep counting (ruling R100).
// ErrNotFound for an unknown server. It is the only writer of backup_dir.
func (s *Store) SetServerBackup(id int64, dir string, maxAgeHours int) error {
	gen, err := newBackupGen()
	if err != nil {
		return err
	}
	err = s.execOne(`UPDATE servers SET backup_dir = ?, backup_max_age_hours = ?,
		backup_gen = CASE WHEN backup_dir = ? THEN backup_gen ELSE ? END WHERE id = ?`,
		dir, maxAgeHours, dir, gen, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("set server backup: %w", err)
	}
	return err
}
