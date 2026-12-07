package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A master whose writes are open now can still start read-only at its
// next MySQL restart: a stored read_only=ON left by an unlock before
// Task 16 (which only took super_read_only out of the stored set and
// switched both flags off with SET GLOBAL), or the
// read_only lines of a replica's managed block on a promoted server. The
// health report says so (RestartReadOnly, spec 5.4 item 4) and the panel
// offers "Perbaiki pengaturan tersimpan", which is "Buka kunci master"
// (OpenWrites stores both flags OFF). This path only reads: it never
// changes a flag, a stored value or an option file.

// flagValues are read_only and super_read_only as one place holds them
// for the next start of MySQL: "ON", "OFF", or "" when not set there.
type flagValues struct{ ReadOnly, SuperReadOnly string }

// restartReadOnly reports whether MySQL starts with read_only or
// super_read_only ON, given the stored values (persisted_variables) and
// what the option files say. The rule follows what mysqld 8.0.46 does,
// measured for every stored pair over each option-file pair
// (TestRestartReadOnlyMeasured, extending Task 15's table):
//   - the option files are read first, and their super_read_only=ON turns
//     read_only ON too, whatever their read_only says;
//   - each stored value then replaces its flag's value, and a stored
//     super_read_only=OFF leaves read_only as it was;
//   - a flag is ON at start when the value it ends with is ON. Stored
//     read_only=OFF over an option file's super_read_only=ON starts
//     read_only OFF and super_read_only ON: a flag is ON, so true.
//
// Stored read_only=OFF with super_read_only=ON starts ON/ON or OFF/OFF
// depending on which was stored first, which persisted_variables does not
// show: the rule answers true. A wrong warning is cleared by its repair
// (both stored OFF); a missing one is not.
func restartReadOnly(persisted, optionFile flagValues) bool {
	ro, sro := optionFile.ReadOnly, optionFile.SuperReadOnly
	if sro == "ON" {
		ro = "ON"
	}
	if persisted.ReadOnly != "" {
		ro = persisted.ReadOnly
	}
	if persisted.SuperReadOnly != "" {
		sro = persisted.SuperReadOnly
	}
	return ro == "ON" || sro == "ON"
}

// optionFlagValue is what one --print-defaults argument (named read_only
// or super_read_only after its prefixes) sets its flag to, as mysqld
// reads a boolean option: OFF with a skip or disable prefix, ON bare or
// with enable, else its value as ON or OFF. A value mysqld does not take
// as either counts as ON. "" for a maximum- prefix, which sets a limit
// and not the value.
func optionFlagValue(arg string) string {
	_, prefix := optionName(arg)
	parts := strings.Split(prefix, "_")
	switch {
	case slices.Contains(parts, "maximum"):
		return ""
	case slices.Contains(parts, "skip") || slices.Contains(parts, "disable"):
		return "OFF"
	}
	_, v, ok := strings.Cut(arg, "=")
	if !ok {
		return "ON"
	}
	if normBool(v) == "OFF" {
		return "OFF"
	}
	return "ON"
}

// storedFlag spells a persisted value of a flag as ON or OFF ("" stays
// "": not stored).
func storedFlag(v string) string {
	if v == "" {
		return ""
	}
	if normBool(v) == "OFF" {
		return "OFF"
	}
	return "ON"
}

// readPersistedFlags reads the stored read_only and super_read_only from
// performance_schema.persisted_variables.
func readPersistedFlags(ctx context.Context, db *sql.DB) (flagValues, error) {
	var p flagValues
	rows, err := db.QueryContext(ctx, "SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables "+
		"WHERE VARIABLE_NAME IN ('read_only', 'super_read_only')")
	if err != nil {
		return p, fmt.Errorf("baca persisted_variables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return p, err
		}
		switch strings.ToLower(name) {
		case "read_only":
			p.ReadOnly = storedFlag(value)
		case "super_read_only":
			p.SuperReadOnly = storedFlag(value)
		}
	}
	return p, rows.Err()
}

// printDefaultsTTL is how long a reading of the option files serves the
// health reports (M-9: its two mysqld runs were made every minute).
// dbpanel's own writes to the managed config end it at once
// (managedConfigStamp); an option file edited by hand is seen within it.
const printDefaultsTTL = 10 * time.Minute // M-9: was read twice a minute

// optionFlagsCache keeps the last reading of the option files' flags.
type optionFlagsCache struct {
	mu    sync.Mutex
	host  Host
	at    time.Time
	stamp configStamp
	flags []flagValues
}

// configStamp tells one state of a file from another: its identity,
// size and modification time; zero when it cannot be read.
type configStamp struct {
	dev, ino uint64
	size     int64
	mtime    int64
}

// managedConfigStamp is the stamp of the managed config of l (the file
// writeValidConfigLocked writes, from the agent or from a CLI command).
// writeFileAtomic replaces the file, so every write gives a new inode.
func managedConfigStamp(l Layout) configStamp {
	path, _, err := managedConfigPath(l)
	if err != nil {
		return configStamp{}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return configStamp{}
	}
	st := configStamp{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st.dev, st.ino = uint64(sys.Dev), sys.Ino
	}
	return st
}

// optionFileFlags are the flags the option files of h set, one entry per
// --print-defaults run of readEffectiveOptions (root's, then the service
// account's), read at most once per printDefaultsTTL, and again as soon
// as the managed config changed. When they cannot be read, the managed
// block's lines stand in for them (the one option file dbpanel writes
// read_only into).
func (d *Driver) optionFileFlags(ctx context.Context, h Host, now time.Time) []flagValues {
	c := &d.optFlags
	c.mu.Lock()
	defer c.mu.Unlock()
	stamp := managedConfigStamp(h.Layout())
	if c.host == h && !c.at.IsZero() && !now.Before(c.at) && now.Sub(c.at) < printDefaultsTTL && c.stamp == stamp {
		return c.flags
	}
	var flags []flagValues
	runs, err := readEffectiveOptions(ctx, h)
	if err == nil {
		for _, o := range runs {
			flags = append(flags, o.Flags)
		}
	} else {
		d.warnLimited("option files not read for the restart read-only check; the managed block stands in", "err", err)
		content, _, merr := readManagedContent(h.Layout())
		if merr != nil {
			d.warnLimited("managed config unreadable for the restart read-only check", "err", merr)
		}
		opts := parseOptions(content)
		var f flagValues
		if v, ok := opts["read_only"]; ok {
			f.ReadOnly = optionFlagValue("--read_only=" + v)
		}
		if v, ok := opts["super_read_only"]; ok {
			f.SuperReadOnly = optionFlagValue("--super_read_only=" + v)
		}
		flags = []flagValues{f}
	}
	c.host, c.at, c.stamp, c.flags = h, now, stamp, flags
	return flags
}

// restartReadOnlyNow is RestartReadOnly for s, the snapshot just read
// (its MySQL part, pins and start lock), with persisted the stored flags
// read with it (nil when they were not read: MySQL did not answer, a
// flag is ON now, or persisted_variables could not be read). It holds
// only on a server pinned master with no promote lock and no start lock
// (neither reported nor its line in the managed config) whose flags are
// both OFF now; anything that cannot be read answers false.
func (d *Driver) restartReadOnlyNow(ctx context.Context, h Host, s proto.HealthSnapshot, persisted *flagValues) bool {
	if persisted == nil || h == nil || !s.MySQLOK || s.ReadOnly || s.SuperReadOnly ||
		s.RolePin != roleMaster || s.PinError != "" || s.StartLock != nil || d.pins == nil {
		return false
	}
	if _, locked, err := d.pins.ReadLock(); err != nil || locked {
		return false
	}
	if present, err := startLockLinePresent(h.Layout()); err != nil || present {
		return false
	}
	for _, of := range d.optionFileFlags(ctx, h, d.now()) {
		if restartReadOnly(*persisted, of) {
			d.warnLimited("MySQL would start read-only at its next restart (stored or option-file read_only/super_read_only)",
				"read_only", persisted.ReadOnly, "super_read_only", persisted.SuperReadOnly,
				"option_read_only", of.ReadOnly, "option_super_read_only", of.SuperReadOnly)
			return true
		}
	}
	return false
}
