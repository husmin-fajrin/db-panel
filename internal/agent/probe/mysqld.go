package probe

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// `mysqld --verbose --help` creates and deletes a file in the data directory
// to learn whether its file system tells names apart by case. That directory
// belongs to the MySQL account, which can put a symlink under the file's
// name, so the run is never root's (CWE-59, CWE-250).
//
// Nor is it the MySQL account's: the agent, as root, acts on the answer
// (which option file it writes), and a process of that account could attach
// to the run and change what it prints. It gets ids that no account has.
// Those can read neither a root-only option file nor the data directory, so
// it reads no option file at all (--no-defaults). What the files set is read
// by --print-defaults, which writes nothing, and handed back to mysqld on
// its command line, so mysqld itself still works out and prints every value.

// helpOptions are the values the agent reads from the help that an option
// file can set. None can be persisted in the data directory (SET PERSIST),
// and none is a secret.
var helpOptions = map[string]bool{"basedir": true, "datadir": true, "pid_file": true, "port": true, "socket": true}

// Uids systemd gives out only for as long as a service runs; no account has
// one for good.
const (
	firstSpareID = 61184
	lastSpareID  = 65519
)

const (
	printDefaultsWait = 10 * time.Second
	helpWait          = 30 * time.Second
)

// textNoSpareID is P976.
const textNoSpareID = "tidak ada nomor akun kosong untuk menjalankan mysqld tanpa hak; agent tidak menjalankan mysqld sebagai root"

// spareCredential is a uid and gid that no account or group of this server
// has, chosen anew for each run, without supplementary groups.
func spareCredential() (*syscall.Credential, error) {
	for range 100 {
		id := firstSpareID + rand.IntN(lastSpareID-firstSpareID+1)
		s := strconv.Itoa(id)
		var noUser user.UnknownUserIdError
		var noGroup user.UnknownGroupIdError
		if _, err := user.LookupId(s); !errors.As(err, &noUser) {
			continue
		}
		if _, err := user.LookupGroupId(s); !errors.As(err, &noGroup) {
			continue
		}
		return &syscall.Credential{Uid: uint32(id), Gid: uint32(id)}, nil
	}
	return nil, errors.New(textNoSpareID)
}

// MysqldHelp is what `mysqld --verbose --help` prints for this server's
// option files, without running mysqld as root on the data directory. env
// are variables both runs get on top of the clean environment. Every failure
// is an error: there is no run as root to fall back to.
func MysqldHelp(ctx context.Context, sys System, mysqld string, env []string) ([]byte, error) {
	// The HOME of no account: mysqld reads $HOME/.my.cnf.
	env = append([]string{"HOME=/nonexistent"}, env...)
	pctx, cancel := context.WithTimeout(ctx, printDefaultsWait)
	defer cancel()
	set, err := sys.OutputCleanEnv(pctx, env, mysqld, "--print-defaults")
	if err != nil {
		return nil, fmt.Errorf("mysqld --print-defaults: %w", err)
	}
	args, err := helpArgs(set)
	if err != nil {
		return nil, err
	}

	var cred *syscall.Credential
	if os.Geteuid() == 0 {
		if cred, err = spareCredential(); err != nil {
			return nil, err
		}
	}
	hctx, cancel := context.WithTimeout(ctx, helpWait)
	defer cancel()
	// mysqld may exit non-zero after printing the full help, so what it
	// wrote is used.
	out, errText, err := sys.OutputAs(hctx, cred, env, mysqld, args...)
	if len(out) == 0 {
		if err == nil {
			err = errors.New("no output")
		}
		if t := strings.TrimSpace(string(errText)); t != "" {
			err = fmt.Errorf("%w: %s", err, t)
		}
		return nil, err
	}
	return out, nil
}

// helpArgs are the arguments of the help run for what --print-defaults
// printed: for each of helpOptions the last value the files set.
func helpArgs(printed []byte) ([]string, error) {
	head, rest, ok := strings.Cut(string(printed), "\n")
	if !ok || !strings.Contains(head, "would have been started with the following arguments") {
		// The output is not quoted: an option file may hold a password.
		return nil, errors.New("keluaran mysqld --print-defaults tidak dikenal")
	}
	// Values are printed as they are, spaces included: a word that does
	// not start an option continues the one before.
	var words []string
	for _, w := range strings.Fields(rest) {
		if strings.HasPrefix(w, "--") || len(words) == 0 {
			words = append(words, w)
		} else {
			words[len(words)-1] += " " + w
		}
	}
	var names []string
	values := map[string]string{}
	for _, w := range words {
		k, v, ok := strings.Cut(strings.TrimPrefix(w, "--"), "=")
		name := strings.TrimPrefix(strings.ReplaceAll(k, "-", "_"), "loose_")
		if !ok || !helpOptions[name] {
			continue
		}
		if _, seen := values[name]; !seen {
			names = append(names, name)
		}
		values[name] = v
	}
	args := []string{"--no-defaults", "--verbose", "--help"}
	for _, n := range names {
		args = append(args, "--"+strings.ReplaceAll(n, "_", "-")+"="+values[n])
	}
	return args, nil
}
