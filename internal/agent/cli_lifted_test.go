package agent

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestCLILiftPutBackFailsP426: root's lifted command whose put-back is held
// up (a session under LOCK TABLES ... WRITE holds the global lock and KILL
// QUERY does not end it) gives up after 60 s with P426: the SQL sentence is
// always there, the agent sentence only while a promote lock file stands
// (none here); the command fails (exit 1 at main) and the error is logged.
func TestCLILiftPutBackFailsP426(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	r := newDropRig(t)
	s := r.session()
	pool := r.db()
	if _, err := pool.ExecContext(ctx, "SET GLOBAL super_read_only = OFF"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"CREATE DATABASE IF NOT EXISTS p426", "CREATE TABLE IF NOT EXISTS p426.t (v INT)", "SET GLOBAL super_read_only = ON"} {
		if _, err := pool.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	var logBuf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	start := time.Now()
	err = runLifted(ctx, s, r.dir, r.lock, noRecheck, func(ctx context.Context, c *sql.Conn) error {
		_, err := holder.ExecContext(ctx, "LOCK TABLES p426.t WRITE")
		return err
	})
	took := time.Since(start)
	t.Logf("runLifted with the put-back held up: %v after %v", err, took.Round(time.Millisecond))
	var relock *relockError
	if !errors.As(err, &relock) {
		t.Fatalf("err = %v, want a relockError (exit 1)", err)
	}
	msg := relock.Error()
	for _, want := range []string{"sambungan id", "KILL <id>", "SET GLOBAL super_read_only"} {
		if !strings.Contains(msg, want) {
			t.Errorf("P426 lacks %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "Bila agent server ini berjalan") {
		t.Errorf("P426 has the agent sentence without a promote lock file: %s", msg)
	}
	if took < 55*time.Second || took > 90*time.Second {
		t.Errorf("gave up after %v, want about 60 s", took)
	}
	if !strings.Contains(logBuf.String(), "read-only not put back after a lifted command") {
		t.Errorf("P426 not logged:\n%s", logBuf.String())
	}
	if _, err := holder.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
}
