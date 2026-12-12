package mysql

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// The agent's and root CLI's own sessions (S5 step 2) are recognised by
// connection id through a registry beside the lift lock: each process keeps
// one file, own-sessions.<pid>, in every lift lock directory it knows (root
// only, mode 0600, the directory under the lift lock's rules). A session is
// written there before it sends its first statement that can queue and
// removed when that ends. Each id goes with the run of the server it was
// read on (server_uuid and the second the server started), so an id from
// an earlier run, which a new session may carry again, matches nothing. A
// client-settable mark (the program_name connection attribute) decides
// nothing here.

// ownSessionsPrefix names the registry files.
const ownSessionsPrefix = "own-sessions."

// serverRunCols is the server's run as two columns: server_uuid and its
// start second. An unreadable Uptime gives now, which matches no entry
// written earlier: the session is then not spared.
const serverRunCols = `@@server_uuid, CAST(UNIX_TIMESTAMP() - IFNULL((SELECT g.VARIABLE_VALUE FROM performance_schema.global_status g
		WHERE g.VARIABLE_NAME = 'Uptime'), 0) AS SIGNED)`

// ownIDQuery is a session's id with its server's run.
const ownIDQuery = "SELECT CONNECTION_ID(), " + serverRunCols

// serverRun is one run of a mysqld.
type serverRun struct {
	uuid string
	boot int64
}

// same reports whether r and o are one run: one server_uuid, start seconds
// within the rounding of the clock reads (sameBoot, the markers' rule).
func (r serverRun) same(o serverRun) bool {
	return r.uuid == o.uuid && r.uuid != "" && sameBoot(r.boot, o.boot)
}

type ownEntry struct {
	id  uint64
	run serverRun
}

// ownRegistry is a set of this process's sessions, kept in a file named
// prefix<pid> in every directory it knows.
type ownRegistry struct {
	prefix string
	mu     sync.Mutex
	ids    map[ownEntry]int
	dirs   []string
}

// ownSessions is the process's registry of its own sessions (S5 step 2).
var ownSessions = &ownRegistry{prefix: ownSessionsPrefix, ids: map[ownEntry]int{}}

// leftLocks is the process's registry of the quarantine lock statement it
// left queued (leaveLockQueued): an opening, in any process, ends that
// statement by its recorded connection id (endLeftLockStatements).
var leftLocks = &ownRegistry{prefix: "left-lock.", ids: map[ownEntry]int{}}

// addRegistryDir makes dir (a lift lock's directory) one that both
// registries are kept in and read from.
func addRegistryDir(dir string) {
	ownSessions.addDir(dir)
	leftLocks.addDir(dir)
}

// addDir makes dir (a lift lock's directory) one the registry is kept in
// and read from.
func (r *ownRegistry) addDir(dir string) {
	if dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.dirs {
		if d == dir {
			return
		}
	}
	r.dirs = append(r.dirs, dir)
	if len(r.ids) > 0 {
		r.writeLocked()
	}
}

// add registers the session id of run; the files are written before it
// returns.
func (r *ownRegistry) add(id uint64, run serverRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids[ownEntry{id, run}]++
	r.writeLocked()
}

// remove ends one add.
func (r *ownRegistry) remove(id uint64, run serverRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := ownEntry{id, run}
	if r.ids[e]--; r.ids[e] <= 0 {
		delete(r.ids, e)
	}
	r.writeLocked()
}

// writeLocked rewrites this process's file in every directory that passes
// the lift lock's checks; a failure is logged (the session is then spared
// by this process only).
func (r *ownRegistry) writeLocked() {
	var b bytes.Buffer
	for e := range r.ids {
		fmt.Fprintf(&b, "%d %s %d\n", e.id, e.run.uuid, e.run.boot)
	}
	name := r.prefix + strconv.Itoa(os.Getpid())
	for _, dir := range r.dirs {
		if err := writeOwnFile(dir, name, b.Bytes()); err != nil {
			slog.Warn("own session registry not written; the sessions are spared by this process only", "dir", dir, "err", err)
		}
	}
}

// ownDirOK reports whether dir is the lift lock's kind of directory: a
// directory (not a link) of the process's uid, closed to group and others.
func ownDirOK(dir string) (os.FileInfo, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || ownerUID(fi) != os.Geteuid() || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: not a 0700 directory of uid %d", dir, os.Geteuid())
	}
	return fi, nil
}

// writeOwnFile writes data as name in dir (a new 0600 file renamed over
// the old one); no data removes it.
func writeOwnFile(dir, name string, data []byte) error {
	fi, err := ownDirOK(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // no lift lock there yet: nothing to keep
	}
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(opened, fi) {
		return fmt.Errorf("%s changed while opened", dir)
	}
	if len(data) == 0 {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	tmp := name + ".tmp"
	if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		root.Remove(tmp)
		return err
	}
	return root.Rename(tmp, name)
}

// ownSet is a reading of every own session: this process's (true) and
// those the other processes' registry files in its directories name.
type ownSet map[ownEntry]bool

// has reports whether id is an own session of run, and whether it is this
// process's.
func (s ownSet) has(id uint64, run serverRun) (own, self bool) {
	for e, mine := range s {
		if e.id == id && e.run.same(run) {
			own = true
			self = self || mine
		}
	}
	return own, self
}

// snapshot reads the registry: this process's ids and every file that
// passes the checks (a regular file of the process's uid, mode 0600, in a
// directory that passes them). A file that fails them is skipped.
func (r *ownRegistry) snapshot() ownSet {
	r.mu.Lock()
	out := ownSet{}
	for e := range r.ids {
		out[e] = true
	}
	dirs := append([]string(nil), r.dirs...)
	r.mu.Unlock()
	for _, dir := range dirs {
		readOwnDir(dir, r.prefix, out)
	}
	return out
}

func readOwnDir(dir, prefix string, out ownSet) {
	fi, err := ownDirOK(dir)
	if err != nil {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(opened, fi) {
		return
	}
	d, err := root.Open(".")
	if err != nil {
		return
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return
	}
	mine := prefix + strconv.Itoa(os.Getpid())
	for _, name := range names {
		if !strings.HasPrefix(name, prefix) || strings.HasSuffix(name, ".tmp") || name == mine {
			continue
		}
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || ownerUID(st) != os.Geteuid() || st.Mode().Perm() != 0o600 {
			f.Close()
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) != 3 {
				continue
			}
			id, err1 := strconv.ParseUint(fs[0], 10, 64)
			boot, err2 := strconv.ParseInt(fs[2], 10, 64)
			if err1 != nil || err2 != nil {
				continue
			}
			if e := (ownEntry{id, serverRun{fs[1], boot}}); !out[e] {
				out[e] = false
			}
		}
		f.Close()
	}
}
