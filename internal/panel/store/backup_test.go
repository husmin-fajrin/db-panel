package store

import (
	"errors"
	"testing"
)

// TestSetServerBackupRoundTrip: a new server has no backup folder and the
// default limit of 48 hours; SetServerBackup stores both as given, every
// reader of the server row sees them, and an unknown server is
// ErrNotFound.
func TestSetServerBackupRoundTrip(t *testing.T) {
	s := openTemp(t)
	srv, err := s.CreateServer("db1")
	if err != nil {
		t.Fatal(err)
	}
	if srv.BackupDir != "" || srv.BackupMaxAgeHours != 48 {
		t.Fatalf("new server: dir %q, max age %d; want \"\", 48", srv.BackupDir, srv.BackupMaxAgeHours)
	}
	if err := s.SetServerBackup(srv.ID, "/srv/backup/mysql", 24); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetServer(srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BackupDir != "/srv/backup/mysql" || got.BackupMaxAgeHours != 24 {
		t.Fatalf("after SetServerBackup: dir %q, max age %d", got.BackupDir, got.BackupMaxAgeHours)
	}
	list, err := s.ListServers()
	if err != nil || len(list) != 1 || list[0].BackupDir != "/srv/backup/mysql" || list[0].BackupMaxAgeHours != 24 {
		t.Fatalf("ListServers = %+v, %v", list, err)
	}

	// Clearing the folder keeps the limit given.
	if err := s.SetServerBackup(srv.ID, "", 48); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetServer(srv.ID); err != nil || got.BackupDir != "" || got.BackupMaxAgeHours != 48 {
		t.Fatalf("after clearing: %+v, %v", got, err)
	}

	if err := s.SetServerBackup(srv.ID+100, "/srv/backup", 48); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetServerBackup on an unknown server = %v, want ErrNotFound", err)
	}
}

// TestTwoQuickSavesDistinct (spec 5.10, ruling R100): every save that
// changes the backup folder, even two within the same second, gives the
// server a new generation, in the same UPDATE; a folder set again after
// another (A, B, A) is a new generation too. A save of the same folder,
// or of the age limit alone, keeps the generation, so reports about the
// folder still set keep counting. A new server is at generation 0.
func TestTwoQuickSavesDistinct(t *testing.T) {
	s := openTemp(t)
	srv, err := s.CreateServer("db1")
	if err != nil {
		t.Fatal(err)
	}
	if srv.BackupGen != 0 {
		t.Fatalf("new server: backup gen %d, want 0", srv.BackupGen)
	}
	// PC-4: a change of folder draws a new random generation, not the old
	// one plus 1 (a restored panel.db that rewound the counter could then
	// match a state the agent still holds); the same folder keeps it.
	prev, consecutive, changes := srv.BackupGen, 0, 0
	seen := map[int64]bool{0: true}
	for i, c := range []struct {
		dir    string
		maxAge int
		change bool
	}{
		{"/srv/a", 48, true}, {"/srv/b", 48, true}, {"/srv/b", 48, false}, {"/srv/b", 24, false},
		{"/srv/a", 24, true}, {"", 24, true}, {"", 48, false}, {"/srv/a", 48, true},
	} {
		if err := s.SetServerBackup(srv.ID, c.dir, c.maxAge); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetServer(srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.BackupDir != c.dir || got.BackupMaxAgeHours != c.maxAge {
			t.Fatalf("save %d (%q, %d): dir %q, max age %d", i+1, c.dir, c.maxAge, got.BackupDir, got.BackupMaxAgeHours)
		}
		switch {
		case !c.change && got.BackupGen != prev:
			t.Fatalf("save %d (%q, %d) kept the folder: gen %d -> %d", i+1, c.dir, c.maxAge, prev, got.BackupGen)
		case c.change && (got.BackupGen <= 0 || seen[got.BackupGen]):
			t.Fatalf("save %d (%q): gen %d is not a new positive value (seen %v)", i+1, c.dir, got.BackupGen, seen)
		case c.change:
			changes++
			if got.BackupGen == prev+1 {
				consecutive++
			}
		}
		seen[got.BackupGen], prev = true, got.BackupGen
		list, err := s.ListServers()
		if err != nil || len(list) != 1 || list[0].BackupGen != got.BackupGen {
			t.Fatalf("ListServers = %+v, %v", list, err)
		}
	}
	if consecutive == changes {
		t.Fatalf("every one of %d changes was the previous generation plus 1: the generation is still a counter", changes)
	}
	// A refused save (unknown server) moves nothing.
	if err := s.SetServerBackup(srv.ID+100, "/srv/c", 48); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetServerBackup on an unknown server = %v", err)
	}
}
