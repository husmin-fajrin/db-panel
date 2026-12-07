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
	for i, c := range []struct {
		dir    string
		maxAge int
		gen    int64
	}{
		{"/srv/a", 48, 1}, {"/srv/b", 48, 2}, {"/srv/b", 48, 2}, {"/srv/b", 24, 2},
		{"/srv/a", 24, 3}, {"", 24, 4}, {"", 48, 4}, {"/srv/a", 48, 5},
	} {
		if err := s.SetServerBackup(srv.ID, c.dir, c.maxAge); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetServer(srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.BackupGen != c.gen || got.BackupDir != c.dir || got.BackupMaxAgeHours != c.maxAge {
			t.Fatalf("save %d (%q, %d): dir %q, max age %d, gen %d; want gen %d",
				i+1, c.dir, c.maxAge, got.BackupDir, got.BackupMaxAgeHours, got.BackupGen, c.gen)
		}
		list, err := s.ListServers()
		if err != nil || len(list) != 1 || list[0].BackupGen != got.BackupGen {
			t.Fatalf("ListServers = %+v, %v", list, err)
		}
	}
	// A refused save (unknown server) moves nothing.
	if err := s.SetServerBackup(srv.ID+100, "/srv/c", 48); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetServerBackup on an unknown server = %v", err)
	}
}
