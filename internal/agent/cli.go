package agent

import (
	"bufio"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"log/syslog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/agent/monitor"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
	"github.com/husmin-fajrin/db-panel/internal/version"
)

const usage = `Penggunaan:
  dbpanel agent [--dir DIR] [--panel URL]                jalankan agent; di host panel, berpasangan
                                                         dulu lewat DIR/local-pair-token bila belum
  DBPANEL_TOKEN=TOKEN dbpanel agent pair --panel URL --ca-sha256 HEX
      [--agent-addr HOST:PORT] [--dir DIR]               pasangkan agent ke panel
  dbpanel agent pair --panel URL --ca-sha256 HEX --token-stdin [--dir DIR]
                                                         idem, token dari stdin
  dbpanel agent pair --panel URL --token-file PATH [--dir DIR]
                                                         idem, token dan pin dari berkas (dihapus
                                                         setelah berhasil)
  dbpanel agent set-role {master|replica|quarantined|unassigned} [--ya] [--dir DIR]
                                                         ubah peran yang dipin; --ya: tanpa pertanyaan
  dbpanel agent set-source HOST:PORT [--dir DIR]         ubah sumber replikasi yang dipin
  dbpanel agent lock-master [--dir DIR]                  kunci master (super_read_only, juga
                                                         setelah restart) tanpa kandidat promosi
  dbpanel agent unlock-master [--ya] [--dir DIR]         pada master (atau server tanpa peran yang
                                                         dikunci dengan lock-master): buka kunci master
                                                         dan hapus kunci promosi; pada server lain:
                                                         hanya hapus kunci promosi lama atau kunci
                                                         lock-master, sesudah bertanya; --ya: tanpa
                                                         pertanyaan
  dbpanel agent forget-replica <host> [--dir DIR] [--ya] hapus replika dari daftar replika dan dari kunci
                                                         promosi yang sedang berdiri (host:port juga
                                                         diterima; portnya diabaikan)
                                                         replika yang masih tersambung: ditanya dulu
                                                         (--ya: tanpa pertanyaan)
  dbpanel agent forget-replica-port {<port>|semua} [--dir DIR]
                                                         hapus port dari daftar port replika; semua hanya
                                                         menghapus port yang terbukti tidak dipakai, dan menghapus tanda daftar port
                                                         penuh; port replika yang tidak tersambung tidak
                                                         masuk daftar lagi dengan sendirinya
  dbpanel agent approve <kode> [--dir DIR]               setujui bangun ulang server yang dikarantina;
                                                         kode dari form "Bangun ulang sebagai replika"
  dbpanel agent approve batal [--dir DIR]                hapus persetujuan dan permintaan bangun ulang
  dbpanel agent drop-database <nama> [--ke FOLDER] [--pengguna NAMA] [--dir DIR]
                                                         di server yang dikarantina (quarantined): buat
                                                         cadangan satu database ke FOLDER (bawaan
                                                         /var/lib/dbpanel/dibuang), periksa, lalu hapus
                                                         database itu; --pengguna: akun administrator
                                                         MySQL selain root
  dbpanel agent grant-admin [--pengguna NAMA] [--dir DIR]
                                                         di server yang dikarantina (quarantined): beri
                                                         akun MySQL agent hak yang masih kurang
  dbpanel agent reset-admin [--pengguna NAMA] [--dir DIR]
                                                         di server yang dikarantina (quarantined): buat
                                                         ulang akun dbpanel_admin@localhost dan simpan
                                                         sebagai akun MySQL agent
  dbpanel agent version                                  tampilkan versi
`

// tokenEnv carries the pairing token. Unlike argv (/proc/<pid>/cmdline),
// a process's environment is readable only by its owner and root.
const tokenEnv = "DBPANEL_TOKEN"

// webPinEnv carries the SPKI pin of the panel's HTTPS certificate from the
// install script to "agent pair".
const webPinEnv = "DBPANEL_WEB_PIN"

// Files in the agent directory for MySQL credentials: the key that seals
// them and the sealed admin account.
const (
	secretsKeyFile = "secrets.key"
	credFile       = "mysql.cred"
)

// cliSeenPath and cliSeenPortsPath are the replicas-seen and replica-ports
// files forget-replica and forget-replica-port edit; tests replace them.
var (
	cliSeenPath      = mysql.SeenFile
	cliSeenPortsPath = mysql.SeenPortsFile
)

// getenv and stdin are replaced by tests.
var (
	getenv           = os.Getenv
	stdin  io.Reader = os.Stdin
)

// cliHostname and cliNow are what "agent approve" shows and dates the
// approval by, and cliLookupIP resolves the source's name (nil: the
// system resolver); tests replace them.
var (
	cliHostname = os.Hostname
	cliNow      = time.Now
	cliLookupIP func(context.Context, string) ([]net.IP, error)
)

// Main runs the "dbpanel agent" command; args exclude "agent" itself. It
// returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	return RunCLI(args, stdin, stdout, stderr)
}

// RunCLI is Main with the input the prompts read (approve, set-role); Main
// passes the package's stdin. "pair --token-stdin" still reads the
// package's stdin.
func RunCLI(args []string, in io.Reader, stdout, stderr io.Writer) int {
	return RunCLIWith(args, in, stdout, stderr, CLISeams{})
}

// CLISeams are what a CLI run reaches on this machine beyond its --dir and
// its input and output: this server's MySQL layout (the start lock that
// set-role master releases) and the system log (approve). A nil field is
// the machine's own. Tests in other packages pass their own, so a test run
// never touches the machine's MySQL configuration or system log; Main and
// RunCLI always use the machine's.
type CLISeams struct {
	// LayoutHost is this server's MySQL as far as the start lock needs it.
	LayoutHost func(config.Config) (mysql.Host, error)
	// Syslog writes one line to the system log.
	Syslog func(line string) error
	// MySQLHost is the agent's MySQL in a --dir, for the commands that open
	// a connection to it (lock-master, unlock-master, forget-replica). Nil: the
	// machine's.
	MySQLHost func(dir string) (mysql.Host, error)
	// SeenPath and SeenPortsPath are the replicas-seen and replica-ports
	// files forget-replica and forget-replica-port edit. Empty: the
	// machine's.
	SeenPath, SeenPortsPath string
}

// RunCLIWith is RunCLI with seams in place of the machine's MySQL layout
// and system log (see CLISeams); e2e tests run the CLI through it.
func RunCLIWith(args []string, in io.Reader, stdout, stderr io.Writer, seams CLISeams) int {
	if seams.LayoutHost == nil {
		seams.LayoutHost = cliLayoutHost
	}
	if seams.Syslog == nil {
		seams.Syslog = cliSyslog
	}
	if seams.MySQLHost != nil {
		old := cliMySQLHost
		cliMySQLHost = seams.MySQLHost
		defer func() { cliMySQLHost = old }()
	}
	if seams.SeenPath != "" {
		old := cliSeenPath
		cliSeenPath = seams.SeenPath
		defer func() { cliSeenPath = old }()
	}
	if seams.SeenPortsPath != "" {
		old := cliSeenPortsPath
		cliSeenPortsPath = seams.SeenPortsPath
		defer func() { cliSeenPortsPath = old }()
	}
	if len(args) > 0 {
		switch args[0] {
		case "pair":
			return mainPair(args[1:], stdout, stderr)
		case "set-role":
			return mainSetRole(args[1:], in, stdout, stderr, seams.LayoutHost)
		case "approve":
			return mainApprove(args[1:], in, stdout, stderr, seams.Syslog)
		case "drop-database":
			return mainDropDatabase(args[1:], in, stdout, stderr, seams.Syslog)
		case "grant-admin":
			return mainGrantAdmin(args[1:], in, stdout, stderr, seams.Syslog)
		case "reset-admin":
			return mainResetAdmin(args[1:], in, stdout, stderr, seams.Syslog)
		case "set-source":
			return mainSetSource(args[1:], stdout, stderr)
		case "lock-master":
			return mainLockMaster(args[1:], stdout, stderr)
		case "unlock-master":
			return mainUnlockMaster(args[1:], in, stdout, stderr)
		case "forget-replica":
			return mainForgetReplica(args[1:], in, stdout, stderr)
		case "forget-replica-port":
			return mainForgetReplicaPort(args[1:], stdout, stderr)
		case "version":
			fmt.Fprintf(stdout, "dbpanel agent %s\n", version.Version)
			return 0
		case "help", "-h", "--help":
			fmt.Fprint(stdout, usage)
			return 0
		}
	}
	return mainRun(args, stderr)
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	return fs
}

func mainRun(args []string, stderr io.Writer) int {
	fs := newFlagSet("agent", stderr)
	dir := fs.String("dir", config.DefaultDir, "direktori konfigurasi agent")
	panelURL := fs.String("panel", localPanelURL, "alamat panel untuk berpasangan lewat "+LocalPairTokenFile)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	// A pairing a crash cut short is finished or discarded before anything
	// reads the configuration. If the staging cannot be read or removed the
	// set may be mixed: do not start on it.
	if _, err := config.SettleStaged(*dir); err != nil {
		fmt.Fprintf(stderr, "gagal membaca konfigurasi: %v\n", err)
		return 1
	}
	// The panel host: install.sh left the panel's token for its own server.
	if needsLocalPair(*dir) {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		cfg, err := pairFromFile(ctx, *panelURL, filepath.Join(*dir, LocalPairTokenFile), *dir, "")
		stop()
		if code, ok := localPairFailed(err, true, stderr); ok {
			return code
		}
		if err != nil {
			fmt.Fprintf(stderr, "pemasangan gagal: %s\n", panelText(err.Error(), maxPairErr))
			return 1
		}
		fmt.Fprintf(stderr, "Agent terpasang sebagai server #%d (panel %s)\n", cfg.ServerID, cfg.PanelAddr)
	}
	cfg, err := config.Load(*dir)
	if errors.Is(err, config.ErrNotPaired) {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "gagal membaca konfigurasi: %v\n", err)
		return 1
	}

	logger := slog.New(slog.NewTextHandler(stderr, nil))
	reg := commands.NewRegistry()
	sys := probe.RealSystem()
	probe.Register(reg, sys, version.Version)
	a := New(cfg, reg, logger)
	runner := jobs.NewRunner(a, logger)
	runner.Register(reg)
	drv := RegisterMySQL(reg, cfg, *dir, sys, runner, logger)
	drv.Events = a
	mon := monitor.New(drv, a, logger, monitor.Options{Pins: drv.Pins()})
	mon.Register(reg)
	reg.SetLogger(logger)
	if err := ApplyPolicy(reg, *dir, logger); err != nil {
		// A policy the operator wrote but the agent cannot trust: refuse to
		// run rather than run without it.
		fmt.Fprintf(stderr, "kebijakan lokal agent: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger.Info("agent starting", "version", version.Version, "panel", cfg.PanelAddr, "server_id", cfg.ServerID)
	monDone := make(chan struct{})
	go func() {
		defer close(monDone)
		mon.Run(ctx)
	}()
	err = a.Run(ctx)
	stop()
	<-monDone
	if err != nil {
		fmt.Fprintf(stderr, "agent berhenti: %v\n", err)
		return 1
	}
	logger.Info("agent stopped")
	return 0
}

// RegisterMySQL adds the mysql.* commands (tests use it for in-process
// agents too). Without a MySQL installation the driver has no Host and its
// commands report that MySQL is missing until mysql.install installs it. The admin account the user connects with is
// kept sealed in dir/mysql.cred, whether or not MySQL is installed yet. It
// returns the driver, which the health monitor reads its snapshots from. The
// role and source pins (mysql.Pins) live in dir too.
func RegisterMySQL(reg *commands.Registry, cfg config.Config, dir string, sys probe.System, runner *jobs.Runner, logger *slog.Logger) *mysql.Driver {
	d := &mysql.Driver{Jobs: runner, Logger: logger, Sys: sys, Cfg: cfg, PinDir: dir}
	// agent.key is the TLS private key, so the sealing key is a separate file.
	box, err := secrets.LoadOrCreate(filepath.Join(dir, secretsKeyFile))
	if err != nil {
		logger.Error("cannot open the credential sealing key; MySQL cannot be connected", "err", err)
	} else {
		d.Creds = mysql.NewFileCredentialStore(filepath.Join(dir, credFile), box)
	}
	host, err := mysql.NewRealHost(cfg, d.Creds, sys, logger)
	if err != nil {
		logger.Warn("mysql not available", "err", err)
	} else {
		l := host.Layout()
		logger.Info("mysql layout", "mysqld", l.MysqldPath, "config", l.ConfigFile, "include_dir", l.IncludeDir,
			"datadir", l.DataDir, "socket", l.Socket, "service", l.ServiceKind, "service_name", l.ServiceName)
		d.Host = host
	}
	d.Register(reg)
	return d
}

// pinsUpdated is what set-role and set-source print once the file is
// written; the agent stats the pins on every guarded command.
const pinsUpdated = "diperbarui; agent membacanya ulang pada perintah berikutnya"

// parsePinArgs parses "[--dir DIR] VALUE [--dir DIR]": exactly one value,
// with the flag before or after it.
func parsePinArgs(name string, args []string, stderr io.Writer) (dir, value string, ok bool) {
	fs := newFlagSet(name, stderr)
	d := fs.String("dir", config.DefaultDir, "direktori konfigurasi agent")
	if err := fs.Parse(args); err != nil {
		return "", "", false
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return "", "", false
	}
	value = fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil {
		return "", "", false
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", "", false
	}
	return *d, value, true
}

// loadPinsForCLI opens the pins in dir. Files the agent would not trust
// are reported and then overwritten: the CLI is how they get repaired.
func loadPinsForCLI(dir string, stderr io.Writer) *mysql.Pins {
	p, err := mysql.LoadPins(dir)
	if err != nil {
		fmt.Fprintf(stderr, "Peringatan: pin lama tidak bisa dipakai (%v); ditimpa\n", err)
	}
	return p
}

// Texts of set-role on a quarantined server (what the operator gives up).
const (
	setRoleQuarantinedWithSource = "Server ini dikarantina (quarantined) mengikuti sumber %s.\n"
	setRoleQuarantinedNoSource   = "Server ini dikarantina (quarantined) tanpa sumber yang dipin.\n"
	setRoleGiveUpMaster          = `Setelah perintah ini:
- kunci start (start lock) dilepas sekarang, jadi MySQL tidak lagi dipaksa baca-saja (read-only) saat menyala;
- server ini dipin sebagai master dan bisa dibuka untuk ditulis. Bila master baru masih dipakai aplikasi, Anda akan punya dua master yang bisa ditulis.
`
	setRoleGiveUpUnassigned = `Setelah perintah ini:
- agent melepas kunci start (start lock) setelah MySQL menyala dengan baca-saja (read-only) tersimpan;
- server ini tanpa peran: panel boleh menyiapkannya ulang, termasuk membuang semua datanya, tanpa persetujuan di server ini.
`
	setRoleGiveUpReplica = `Setelah perintah ini:
- agent melepas kunci start (start lock) setelah MySQL menyala dengan baca-saja (read-only) tersimpan;
- server ini dipin sebagai replika: panel boleh membuang datanya dan menyalin ulang dari sumber yang dipin tanpa persetujuan di server ini.
`
	setRoleUnreadable = "Pin server ini tidak bisa dibaca (%v); server ini mungkin dikarantina (quarantined).\n"
	setRoleChanged    = "Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi."
	setRoleLockGone   = "Kunci start sudah dilepas, tetapi peran belum diubah. Jalankan perintah ini lagi; sampai itu MySQL tidak dipaksa baca-saja (read-only) saat menyala."
	setRoleAsk        = "Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	setRoleCancelled  = "Dibatalkan; peran tidak diubah."
	setRoleReleased   = "Kunci start dilepas: baris init_file dan berkas kuncinya dihapus dari konfigurasi MySQL."
	setRoleNoLock     = "Kunci start tidak ditemukan; tidak ada yang dilepas."
	setRoleNoMysqld   = "MySQL tidak ditemukan di server ini; tidak ada kunci start yang perlu dilepas."
	setRoleNoCheck    = "kunci start tidak bisa diperiksa (%v); peran tidak diubah. Bila agent tidak bisa dijalankan, lepas dengan tangan: lihat README, bagian \"Melepas kunci start dengan tangan\"."
	// setRoleMarkerKept is P343 (not in the spec), printed after the role was
	// changed: the promote lock marker could not be checked or replaced
	// before the change. Argument: why.
	setRoleMarkerKept = "Peran sudah diubah, tetapi tanda kunci promote di MySQL server ini tidak bisa diperiksa atau diganti dengan dbp-nobody (%v). Agent mencoba lagi sendiri tiap beberapa menit begitu MySQL bisa dihubungi dengan akun adminnya. Sampai itu beres, anggap server ini belum aman dipakai sebagai master"
	// setRoleMarkerKeptUnpaired is P378 (not in the spec): P343 when the
	// agent is not paired (no agent.yaml): no agent runs, so the retry
	// waits for pairing, whose exits are P361's. The record is written all
	// the same; the guard's round makes the step once the agent runs
	// (guardLoadMarker, every role but quarantined).
	setRoleMarkerKeptUnpaired = "Peran sudah diubah, tetapi tanda kunci promote di MySQL server ini belum diperiksa atau diganti dengan dbp-nobody, karena agent belum dipasangkan. Agent memeriksanya sendiri sesudah dipasangkan dan berjalan, begitu MySQL bisa dihubungi dengan akun adminnya. Untuk memasangkan: buka halaman server ini di panel (Tambah server bila belum ada) dan jalankan perintah pemasangan yang ditampilkan; bila tidak ada perintah, klik Buat token baru, atau Pasang ulang agent bila server ini pernah terpasang. Di host panel: jalankan ulang install.sh. Sampai itu beres, anggap server ini belum aman dipakai sebagai master"
	// setRoleMarkerNoRecord is P344 (not in the spec): the role was not
	// changed because the record that lets the agent finish the marker check
	// could not be written first. Argument: why.
	setRoleMarkerNoRecord = "Peran tidak diubah: catatan pemeriksaan tanda kunci promote tidak bisa ditulis di direktori agent (%v). Perbaiki sebabnya, lalu jalankan lagi perintah ini"
	setRoleNextMaster     = "Langkah berikutnya: bila MySQL di server ini masih baca-saja (read-only) dan server ini memang akan dipakai aplikasi sebagai master, pastikan master lain tidak lagi dipakai, lalu buka dengan: sudo dbpanel agent unlock-master"
	setRoleNextUnassigned = "Langkah berikutnya: bila server ini sudah dihapus dari panel, tambahkan lagi lewat Tambah server, lalu jalankan Buat replika, atau (bila server ini memang akan menjadi master) sudo dbpanel agent set-role master di server ini lalu Siapkan master. Perhatian: server ini tidak lagi dikarantina; agent tidak lagi menjaga MySQL-nya tetap baca-saja (read-only)."
)

// Texts of the set-role question before a change that can stop a master or
// open a replicating server (R-187).
const (
	// setRoleThisServer is C1: the kernel host name, the role now, the
	// new role.
	setRoleThisServer = "Server ini: %s. Peran sekarang: %s. Peran baru: %s."
	// setRoleToQuarantined is C2: any role but quarantined to quarantined.
	setRoleToQuarantined = "Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server lain menjadi master. Untuk membatalkan: sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master."
	// setRoleUnreadableToQuarantined is P315 (spec AG-7): C2 when the pins
	// cannot be read, where the role this server had is not known, so the
	// way back is "the role as before" and master only if it follows nobody.
	setRoleUnreadableToQuarantined = "Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server lain menjadi master. Untuk membatalkan: kembalikan peran server ini seperti sebelumnya dengan sudo dbpanel agent set-role <peran>; jadikan master hanya bila server ini tidak mengikuti master lain."
	// setRoleMySQLUnreadable is P314 (spec AG-6): printed before C1 when
	// this server's MySQL cannot be opened for the check. Argument: why.
	setRoleMySQLUnreadable = "MySQL server ini tidak bisa diperiksa (%v), jadi tidak diketahui apakah ia masih mengikuti master lain."
	// textNotPairedCause is P362: the cause printed inside other texts'
	// parentheses (P314, textNoLayout, P316, P317, P343) when the agent
	// has no agent.yaml; config.ErrNotPaired itself is a whole instruction.
	textNotPairedCause = "agent belum dipasangkan"
	// setRoleReplicaToQuarantined is P57 (not in the spec): replica to
	// quarantined; %s is the role it was, which set-role undoes it with
	// (the agent then releases the start lock, and the replica stays
	// read-only as before). From unassigned C2 stays: set-role unassigned
	// would leave MySQL read-only, which it may not have been before.
	setRoleReplicaToQuarantined = "Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Peran karantina biasanya hanya untuk master lama. Untuk membatalkan: sudo dbpanel agent set-role %s."
	// setRoleMasterToReplica is C3.
	setRoleMasterToReplica = "Setelah perintah ini: server ini tidak lagi dijaga sebagai master. Panel boleh membuang datanya dan menyalin ulang dari server lain tanpa persetujuan di server ini."
	// setRoleMasterToUnassigned is C4.
	setRoleMasterToUnassigned = "Setelah perintah ini: server ini tanpa peran. Panel boleh menyiapkannya ulang, termasuk membuang semua datanya, tanpa persetujuan di server ini."
	// setRoleToMaster is C5: replica to master, and unassigned to master
	// when MySQL may still follow another master.
	setRoleToMaster = "Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Perintah ini tidak menghentikan replikasi: bila server ini masih mengikuti master lain, Anda akan punya dua server yang bisa ditulis."
	// setRoleQuarantinedDone is C6, printed in place of "peran diperbarui;
	// …" once set-role quarantined succeeded.
	setRoleQuarantinedDone = "Peran diperbarui. Dalam beberapa detik agent membuat MySQL server ini baca-saja dan memasang kunci start."
	// setRoleYaHelp is C8, the help text of --ya.
	setRoleYaHelp = "tanpa pertanyaan"
	// setRoleUnknownHost is P40 (not in the spec): it stands for the host
	// name in C1 when the kernel does not give one.
	setRoleUnknownHost = "(nama host tidak diketahui)"
)

// setRoleMySQLWait bounds set-role's read of this server's MySQL (login and
// query): a MySQL that is down or hung neither holds the command up nor
// raises the question.
const setRoleMySQLWait = 5 * time.Second

// setRoleQuestion is what changing the pinned role from was to role does
// that root must agree to (C2 to C5), and whether set-role asks at all.
// mysqlFollows is whether this server's MySQL answered and has a
// replication channel or both read-only flags persisted ON; it matters
// only from unassigned to master. Leaving quarantined is asked elsewhere
// (the existing question).
func setRoleQuestion(was, role string, mysqlFollows bool) (consequence string, ask bool) {
	switch {
	case role == "quarantined" && was == "replica":
		return fmt.Sprintf(setRoleReplicaToQuarantined, was), true
	case role == "quarantined" && was != "quarantined":
		return setRoleToQuarantined, true
	case was == "master" && role == "replica":
		return setRoleMasterToReplica, true
	case was == "master" && role == "unassigned":
		return setRoleMasterToUnassigned, true
	case was == "replica" && role == "master":
		return setRoleToMaster, true
	case was == "unassigned" && role == "master" && mysqlFollows:
		return setRoleToMaster, true
	}
	return "", false
}

// cliMySQLFollowsHost reports whether the agent's MySQL on h may follow
// another master: it answers within setRoleMySQLWait and has a replication
// channel or both read-only flags persisted ON (mysql.FollowsOrLocked), or
// it answers with an error (a refused login or statement: what it holds
// cannot be read, so it may follow one). A MySQL that is not running or
// does not answer within the bound is false.
func cliMySQLFollowsHost(h mysql.Host) bool {
	ctx, cancel := context.WithTimeout(context.Background(), setRoleMySQLWait)
	defer cancel()
	db, err := h.Open(ctx)
	if err != nil {
		return mysql.ServerAnswered(err)
	}
	defer db.Close()
	follows, err := mysql.FollowsOrLocked(ctx, db)
	if err != nil {
		return mysql.ServerAnswered(err)
	}
	return follows
}

// setRoleThisServerLine is C1 with the kernel host name, the role now and
// the new role, as one line.
func setRoleThisServerLine(was, role string) string {
	host, err := cliHostname()
	if err != nil || host == "" {
		host = setRoleUnknownHost
	}
	return fmt.Sprintf(setRoleThisServer+"\n", host, was, role)
}

// askSetRole shows head (C1, or setRoleUnreadable when the pins cannot be
// read), the consequence and the question, and reports whether root typed
// "ya".
func askSetRole(in io.Reader, stdout io.Writer, head, consequence string) bool {
	fmt.Fprint(stdout, head)
	fmt.Fprint(stdout, consequence+"\n\n"+setRoleAsk)
	line, _ := bufio.NewReader(in).ReadString('\n')
	return strings.TrimSpace(line) == "ya"
}

// parseSetRoleArgs parses "[--dir DIR] [--ya] ROLE [--dir DIR] [--ya]":
// exactly one role, the flags before or after it.
func parseSetRoleArgs(args []string, stderr io.Writer) (dir, role string, yes, ok bool) {
	fs := newFlagSet("agent set-role", stderr)
	d := fs.String("dir", config.DefaultDir, "direktori konfigurasi agent")
	y := fs.Bool("ya", false, setRoleYaHelp)
	if err := fs.Parse(args); err != nil {
		return "", "", false, false
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return "", "", false, false
	}
	role = fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil {
		return "", "", false, false
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", "", false, false
	}
	return *d, role, *y, true
}

// mainSetRole is "agent set-role"; layout is this server's MySQL layout
// (cliReleaseStartLock).
func mainSetRole(args []string, in io.Reader, stdout, stderr io.Writer, layout func(config.Config) (mysql.Host, error)) int {
	dir, role, yes, ok := parseSetRoleArgs(args, stderr)
	if !ok {
		return 2
	}
	if role != "master" && role != "replica" && role != "quarantined" && role != "unassigned" {
		fmt.Fprintf(stderr, "peran harus master, replica, quarantined atau unassigned: %q\n", role)
		return 2
	}
	p := loadPinsForCLI(dir, stderr)
	was, readErr := p.RoleErr()
	// Pins that cannot be read may hide a quarantine: the server counts
	// as possibly quarantined.
	if (was == "quarantined" || readErr != nil) && role != "quarantined" && !yes {
		if readErr != nil {
			fmt.Fprintf(stdout, setRoleUnreadable, readErr)
		} else if host, port, has := p.Source(); has {
			fmt.Fprintf(stdout, setRoleQuarantinedWithSource, net.JoinHostPort(host, strconv.Itoa(port)))
		} else {
			fmt.Fprint(stdout, setRoleQuarantinedNoSource)
		}
		switch role {
		case "master":
			fmt.Fprint(stdout, setRoleGiveUpMaster)
			if text := setRoleRecordText(p, mysql.ReplicaEvidence{}); text != "" {
				fmt.Fprint(stdout, "\n"+text+"\n")
			}
		case "unassigned":
			fmt.Fprint(stdout, setRoleGiveUpUnassigned)
		case "replica":
			fmt.Fprint(stdout, setRoleGiveUpReplica)
		}
		fmt.Fprint(stdout, "\n"+setRoleAsk)
		line, _ := bufio.NewReader(in).ReadString('\n')
		if strings.TrimSpace(line) != "ya" {
			fmt.Fprintln(stdout, setRoleCancelled)
			return 1
		}
		// The role may have changed while root read the screen.
		if now, err := p.RoleErr(); now != was || (err != nil) != (readErr != nil) {
			fmt.Fprintln(stderr, setRoleChanged)
			return 1
		}
	} else if readErr == nil && !yes {
		// R-187: ask before a change that can stop a master or open a
		// server that may still replicate. This server's MySQL is read
		// only for unassigned to master.
		var follows bool
		var hostErr error
		var ev mysql.ReplicaEvidence
		if role == "master" && (was == "unassigned" || was == "replica") {
			ev, follows, hostErr = cliSetRoleEvidence(dir, p)
			if was == "replica" {
				// A replica is asked whatever MySQL says: no P314.
				hostErr = nil
			}
		}
		consequence, ask := setRoleQuestion(was, role, follows)
		head := setRoleThisServerLine(was, role)
		if hostErr != nil {
			// P314: MySQL could not be examined, so the question is asked.
			consequence, ask = setRoleToMaster, true
			head = fmt.Sprintf(setRoleMySQLUnreadable+"\n", hostErr) + head
		}
		if ev.Has() {
			// Evidence of a former replica (spec 5.3): always asked, with
			// P394 in place of C5, also when MySQL follows nothing now.
			consequence, ask = setRoleEvidenceText(ev, cliSetRoleGreeted(ev)), true
			if text := setRoleRecordText(p, ev); text != "" {
				consequence += " " + text
			}
		}
		if ask {
			if !askSetRole(in, stdout, head, consequence) {
				fmt.Fprintln(stdout, setRoleCancelled)
				return 1
			}
			// The role may have changed while root read the screen.
			if now, err := p.RoleErr(); err != nil || now != was {
				fmt.Fprintln(stderr, setRoleChanged)
				return 1
			}
		}
	} else if readErr != nil && role == "quarantined" && !yes {
		// Pins that cannot be read may hide a live master (R46): asked
		// with P315 (C2 reworded), the unreadable line in place of C1. Pins that became
		// readable meanwhile are a changed role.
		if !askSetRole(in, stdout, fmt.Sprintf(setRoleUnreadable, readErr), setRoleUnreadableToQuarantined) {
			fmt.Fprintln(stdout, setRoleCancelled)
			return 1
		}
		if _, err := p.RoleErr(); err == nil {
			fmt.Fprintln(stderr, setRoleChanged)
			return 1
		}
	}
	// Away from quarantined (or from pins that may hide one) the promote
	// lock marker the server holds may be a copy of another server's, or
	// the one its quarantine kept, or none at all (an old agent's lock): it
	// is dbp-nobody before the role changes (no account leaves none). Root decides the role, so a marker that cannot be
	// replaced does not stop the change; the record that lets the agent
	// finish the step goes first, and the role stays as it was when it
	// cannot be written (P344).
	//
	// Every set-role master makes the same step, from replica, unassigned
	// and master as well: a candidate's live record that is not re-keyed
	// passes the finishing rule beside an absent marker on the server it
	// came from, whatever role that server had (audit AG2 section 4). A
	// promote lock that stands is the exception: the lock comes back with
	// the master pin and is guarded again, and its marker is the agent's,
	// so a lock that stands or cannot be read leaves the marker alone.
	markerWarn, ok := "", true
	if (role != "quarantined" && (was == "quarantined" || readErr != nil)) || (role == "master" && !lockStands(p)) {
		markerWarn, ok = cliResetMarker(dir, p, stderr)
		if !ok {
			return 1
		}
	}
	// A master never keeps a quarantine's start lock: it goes first, and
	// the role stays as it was when it cannot.
	var released bool
	if role == "master" {
		ok, found := cliReleaseStartLock(dir, stdout, stderr, layout)
		if !ok {
			return 1
		}
		released = found
	}
	if err := p.SetRole(role); err != nil {
		kept, written := (*mysql.PromoteRecordKeptError)(nil), (*mysql.RoleWrittenError)(nil)
		if errors.As(err, &kept) || errors.As(err, &written) {
			// The role is written; the text says what is left (P329, P335).
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stderr, "gagal mengubah peran: %v\n", err)
		if released {
			fmt.Fprintln(stderr, setRoleLockGone)
		}
		return 1
	}
	if role == "quarantined" {
		fmt.Fprintln(stdout, setRoleQuarantinedDone)
	} else {
		fmt.Fprintln(stdout, "peran "+pinsUpdated)
	}
	if markerWarn != "" {
		fmt.Fprintln(stderr, markerWarn)
	}
	// A record is never removed here: this step read the marker as it is
	// now, which says nothing about a copy that runs or died; the agent's
	// guard removes it after a read that follows the copy.
	switch {
	case role == "master":
		fmt.Fprintln(stdout, setRoleNextMaster)
	// Unreadable pins may have hidden a quarantine (the operator was told
	// so): said as for one.
	case role == "unassigned" && (was == "quarantined" || readErr != nil):
		fmt.Fprintln(stdout, setRoleNextUnassigned)
	}
	return 0
}

// lockStands reports whether a promote lock file stands, or cannot be read
// (unreadable is never "none").
func lockStands(p *mysql.Pins) bool {
	_, locked, err := p.ReadLock()
	return locked || err != nil
}

// cliResetMarker makes the marker step of set-role (away from quarantined, or to master) on
// this server's MySQL (mysql.ResetMarkerBeforeRoleChange). A server with no
// MySQL has no marker. When the marker cannot be read or replaced, warn is
// P343 (printed once the role has changed) and the record for the agent's
// guard is written first; ok is false, with P344 printed, only when that
// record cannot be written.
func cliResetMarker(dir string, p *mysql.Pins, stderr io.Writer) (warn string, ok bool) {
	h, err := cliMySQLHost(dir)
	if errors.Is(err, mysql.ErrNoMysqld) {
		return "", true
	}
	if err == nil {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		// A lift half done by a dropped SSH session (SIGHUP) would leave
		// super_read_only OFF: the signals are held for the whole step.
		hold, unhold := holdSignals()
		hold()
		err = resetMarkerStep(ctx, h, p, cliLiftLock)
		unhold()
	}
	if err == nil {
		return "", true
	}
	// A set-role record that stands already is left as it is. Any other
	// record (a load running or one that died, whose own retry leaves an
	// absent marker alone) is replaced by a set-role record, as is one that
	// cannot be read (review W6 m-2); a load that ends later finds another
	// generation and keeps it.
	if gen, pending, rerr := p.LoadMarkerPending(); !pending || rerr != nil || !mysql.IsRoleMarkerRecord(gen) {
		// A set-role record: the agent's retry writes dbp-nobody over an
		// absent marker too, as this step does (review W6 rr1-1).
		if _, perr := p.SetRoleMarkerPending(); perr != nil {
			fmt.Fprintf(stderr, setRoleMarkerNoRecord+"\n", perr)
			return "", false
		}
	}
	if errors.Is(err, config.ErrNotPaired) {
		// No agent runs to retry until it is paired.
		return setRoleMarkerKeptUnpaired, true
	}
	return fmt.Sprintf(setRoleMarkerKept, cliLiftCause(err)), true
}

// resetMarkerStep is set-role's marker step; tests replace it.
var resetMarkerStep = mysql.ResetMarkerBeforeRoleChange

// textCLILiftHeld is P355 (not in the spec): the cause a root command
// prints when its lift of read-only found the lift lock held by another
// holder (an agent job, or another dbpanel agent command). The agent job's
// own text for that (T12, mysql.ErrLiftHeldByCommand) names the panel's
// "Ulangi dari tahap ini", which does nothing for a root command, and
// assumes the holder is a command; ErrLiftBusy's "coba lagi" would be wrong
// too (a lock-master run again is refused by its own lock). It names no
// action: each text it is printed in names its own.
const textCLILiftHeld = "kunci baca-saja server ini sedang dibuka pekerjaan atau perintah lain"

// cliLiftCause is err as a cause in a root command's text: the agent job's
// lift-lock text becomes P355; any other error is returned as it is.
func cliLiftCause(err error) error {
	if errors.Is(err, mysql.ErrLiftHeldByCommand) {
		return errors.New(textCLILiftHeld)
	}
	return err
}

// mainApprove is "agent approve <kode>|batal": root approves the rebuild
// the panel asked for, after seeing which source and address it gets the
// data from, or removes the approval and the request; each is recorded with
// writeSyslog (approvalSyslog).
func mainApprove(args []string, in io.Reader, stdout, stderr io.Writer, writeSyslog func(string) error) int {
	dir, arg, ok := parsePinArgs("agent approve", args, stderr)
	if !ok {
		return 2
	}
	if arg == "batal" {
		// Clearing does not depend on the pins being readable.
		p, _ := mysql.LoadPins(dir)
		a, _, _ := p.ReadRebuildApproval()
		r, _, _ := p.ReadRebuildRequest()
		if err := p.ClearRebuild(); err != nil {
			fmt.Fprintf(stderr, "Gagal menghapus: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "Persetujuan dan permintaan bangun ulang di server ini dihapus.")
		approvalSyslog("rebuild approval cancelled", a, r.Created, stderr, writeSyslog)
		return 0
	}
	p, err := mysql.LoadPins(dir)
	if err != nil {
		fmt.Fprintf(stderr, "Pin server ini tidak bisa dibaca (%v); persetujuan tidak ditulis.\n", err)
		return 1
	}
	if role := p.Role(); role != "quarantined" {
		fmt.Fprintf(stderr, "Server ini tidak dikarantina (peran: %s); persetujuan bangun ulang tidak diperlukan.\n", role)
		return 1
	}
	host, port, has := p.Source()
	if !has {
		fmt.Fprintln(stderr, "Server ini dikarantina tanpa sumber yang dipin; pin master barunya dulu: sudo dbpanel agent set-source <host:port>")
		return 1
	}
	source := net.JoinHostPort(host, strconv.Itoa(port))
	now := cliNow()
	req, valid, err := p.ValidRebuildRequest(now)
	if err != nil {
		fmt.Fprintf(stderr, "Pin server ini tidak bisa dibaca (%v); persetujuan tidak ditulis.\n", err)
		return 1
	}
	if !valid || !sameSourceText(req.Source, source) {
		fmt.Fprintln(stderr, `Tidak ada permintaan persetujuan yang berlaku di server ini. Buka form "Bangun ulang sebagai replika" di panel, klik Periksa lagi, lalu jalankan perintah yang ditampilkan.`)
		return 1
	}
	if subtle.ConstantTimeCompare([]byte(arg), []byte(req.Code)) != 1 {
		fmt.Fprintln(stderr, `Kode salah. Salin perintah dari form "Bangun ulang sebagai replika" di panel.`)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	addr, err := p.RebuildApprovalAddr(ctx, cliLookupIP)
	var (
		lookup *mysql.SourceLookupError
		multi  *mysql.SourceAddrsError
		moved  *mysql.SourceMovedError
	)
	switch {
	case errors.As(err, &lookup):
		fmt.Fprintf(stderr, "Alamat untuk nama sumber %s tidak ditemukan (DNS: %v); persetujuan tidak ditulis.\n", lookup.Source, lookup.Err)
		return 1
	case errors.As(err, &multi), errors.As(err, &moved):
		fmt.Fprintln(stderr, err)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "Pin server ini tidak bisa dibaca (%v); persetujuan tidak ditulis.\n", err)
		return 1
	}
	name, err := cliHostname()
	if err != nil {
		name = "(tidak diketahui)"
	}
	fmt.Fprintf(stdout, "Persetujuan bangun ulang (rebuild) server ini\n\nServer ini  : %s\nPeran       : dikarantina (quarantined)\nSumber data : %s\nAlamat IP   : %s\n", name, source, addr)
	fmt.Fprint(stdout, `
Bila disetujui, SEMUA data MySQL di server ini dibuang dan diganti salinan dari sumber di atas. Data yang dibuang tidak bisa dikembalikan.
Selama persetujuan berlaku (24 jam), panel juga boleh mengubah pengaturan replikasi, akun replikasi, pengaturan dan sertifikat MySQL di server ini, dan memulai ulang MySQL.
Pastikan nama dan alamat IP di atas memang master baru Anda, yaitu server yang sekarang dipakai aplikasi.
Bila promote tadi promote darurat, jalankan dulu "Periksa data tertinggal" (dan "Amankan data tertinggal" bila ada) di halaman server ini di panel.
Persetujuan berlaku 24 jam, hanya untuk sumber di atas.

Ketik ya untuk menyetujui, atau apa saja untuk membatalkan: `)
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(line) != "ya" {
		fmt.Fprintln(stdout, "Dibatalkan; tidak ada yang disetujui.")
		return 1
	}
	// The request may have changed while root read the screen.
	again, valid, err := p.ValidRebuildRequest(cliNow())
	if err != nil || !valid || again.Code != req.Code || !sameSourceText(again.Source, source) {
		fmt.Fprintln(stderr, "Permintaan berubah selama Anda membaca; jalankan perintah ini lagi.")
		return 1
	}
	// From here on the approval is rolled back when a step fails: the
	// operator is told it failed, so it must not stay valid on disk.
	rollback := func() {
		if err := p.RemoveRebuildApproval(); err != nil {
			fmt.Fprintf(stderr, "Berkas persetujuan tidak bisa dihapus (%v), jadi persetujuan mungkin tetap berlaku. Batalkan dengan: sudo dbpanel agent approve batal\n", err)
		}
	}
	approval := mysql.NewRebuildApproval(source, addr, now)
	if err := p.WriteRebuildApproval(approval); err != nil {
		fmt.Fprintf(stderr, "Gagal menulis persetujuan: %v\n", err)
		rollback()
		return 1
	}
	if err := p.RemoveRebuildRequest(); err != nil {
		fmt.Fprintf(stderr, "Gagal menghapus permintaan: %v; persetujuan dibatalkan. Jalankan perintah ini lagi.\n", err)
		rollback()
		return 1
	}
	fmt.Fprintf(stdout, "Disetujui sampai %s. Kembali ke panel dan klik Periksa lagi. Untuk membatalkan: sudo dbpanel agent approve batal\n",
		approval.Expires.Local().Format("2006-01-02 15:04 MST"))
	approvalSyslog("rebuild approval written", approval, req.Created, stderr, writeSyslog)
	return 0
}

// cliSyslog writes line to the system log (facility auth, tag
// dbpanel-agent); tests in this package replace it, others pass CLISeams.
var cliSyslog = func(line string) error {
	w, err := syslog.New(syslog.LOG_AUTH|syslog.LOG_NOTICE, "dbpanel-agent")
	if err != nil {
		return err
	}
	defer w.Close()
	return w.Notice(line)
}

// approvalSyslog records an approval written or cancelled (action) in the
// system log through writeSyslog: its source, address and expiry, when the
// request it answered was made, and who ran the command. The code is never
// logged. A log that cannot be written is a warning on stderr; the outcome
// stands.
func approvalSyslog(action string, a mysql.RebuildApproval, requested time.Time, stderr io.Writer, writeSyslog func(string) error) {
	or := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	at := func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.UTC().Format(time.RFC3339)
	}
	line := fmt.Sprintf("%s: source=%s addr=%s expires=%s request_created=%s %s", action,
		or(a.Source), or(a.Addr), at(a.Expires), at(requested), syslogWho())
	if err := writeSyslog(line); err != nil {
		fmt.Fprintf(stderr, "Peringatan: catatan ke log sistem gagal ditulis (%v).\n", err)
	}
}

// syslogWho is who ran a command, for its system log line: the uid, and
// the sudo user (quoted) and uid when it ran through sudo.
func syslogWho() string {
	who := "uid=" + strconv.Itoa(os.Getuid())
	if u := getenv("SUDO_USER"); u != "" {
		uid := getenv("SUDO_UID")
		if uid == "" {
			uid = "-"
		}
		who = fmt.Sprintf("user=%s sudo_uid=%s %s", strconv.Quote(u), uid, who)
	}
	return who
}

// sameSourceText reports whether a and b are the same host:port (host
// without case).
func sameSourceText(a, b string) bool {
	ha, pa, err := mysql.ParseSource(a)
	if err != nil {
		return false
	}
	hb, pb, err := mysql.ParseSource(b)
	return err == nil && strings.EqualFold(ha, hb) && pa == pb
}

func mainSetSource(args []string, stdout, stderr io.Writer) int {
	dir, src, ok := parsePinArgs("agent set-source", args, stderr)
	if !ok {
		return 2
	}
	host, port, err := mysql.ParseSource(src)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := loadPinsForCLI(dir, stderr).SetSourceCLI(host, port); err != nil {
		fmt.Fprintf(stderr, "gagal mengubah sumber: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "sumber "+pinsUpdated)
	return 0
}

// cliLayoutHost is the MySQL of this server as far as the start lock needs
// it: the discovered layout, no admin account. Tests in this package
// replace it; others pass CLISeams.
var cliLayoutHost = func(cfg config.Config) (mysql.Host, error) {
	return mysql.NewRealHost(cfg, nil, probe.RealSystem(), slog.New(slog.DiscardHandler))
}

// cliReleaseStartLock releases the start lock of the MySQL layout gives.
// It needs neither the agent's secrets nor an admin account: only the
// layout (the agent configuration is read best effort, for a socket
// override). It prints the outcome and returns ok (the role may
// go on: the lock is released, or there is none to release) and found
// (a lock existed and was released).
func cliReleaseStartLock(dir string, stdout, stderr io.Writer, layout func(config.Config) (mysql.Host, error)) (ok, found bool) {
	cfg, err := config.Load(dir)
	if err != nil {
		cfg = config.Config{}
	}
	h, err := layout(cfg)
	if errors.Is(err, mysql.ErrNoMysqld) {
		fmt.Fprintln(stdout, setRoleNoMysqld)
		return true, false
	}
	if err != nil {
		fmt.Fprintf(stderr, setRoleNoCheck+"\n", err)
		return false, false
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	found, err = mysql.ReleaseStartLock(ctx, h)
	if fe := (*mysql.StartLockFileError)(nil); errors.As(err, &fe) {
		fmt.Fprintf(stderr, "Baris init_file sudah dihapus dari konfigurasi MySQL, tetapi berkas kunci start tidak bisa dihapus (%v); "+
			"peran tidak diubah. Jalankan perintah ini lagi.\n", fe.Err)
		return false, found
	}
	if err != nil {
		fmt.Fprintf(stderr, "kunci start tidak bisa dilepas (%v); peran tidak diubah\n", err)
		return false, found
	}
	if found {
		fmt.Fprintln(stdout, setRoleReleased)
	} else {
		fmt.Fprintln(stdout, setRoleNoLock)
	}
	return true, found
}

// errNotPairedCause is config.ErrNotPaired as a cause only (P362).
type errNotPairedCause struct{}

func (errNotPairedCause) Error() string        { return textNotPairedCause }
func (errNotPairedCause) Is(target error) bool { return target == config.ErrNotPaired }

// cliConfigLoad is config.Load for the commands that print a config error
// inside another text: ErrNotPaired comes back as its cause only, so that
// text names no exit of its own and nests no parentheses.
func cliConfigLoad(dir string) (config.Config, error) {
	cfg, err := config.Load(dir)
	if errors.Is(err, config.ErrNotPaired) {
		return cfg, errNotPairedCause{}
	}
	return cfg, err
}

// cliMySQLHost is the MySQL of the agent in dir, logged in to with the
// admin account the agent stores there (as RegisterMySQL wires it). It
// writes no file (cliCreds). Tests replace it.
var cliMySQLHost = func(dir string) (mysql.Host, error) {
	cfg, err := cliConfigLoad(dir)
	if err != nil {
		return nil, err
	}
	creds, err := cliCreds(dir)
	if err != nil {
		return nil, err
	}
	return cliRealHost(cfg, creds, probe.RealSystem(), slog.New(slog.DiscardHandler))
}

// cliCreds is the admin account the agent in dir stores, opened with its
// sealing key, which it reads but never creates: set-role reads MySQL
// before root answers its question, and nothing is written before the
// answer. Without a key no stored account can be opened: there is none
// when the account file is missing too (MySQL is then logged in to as
// root over the socket, as by the agent before it was connected), and
// the missing key is the error otherwise.
func cliCreds(dir string) (mysql.CredentialStore, error) {
	box, err := secrets.Load(filepath.Join(dir, secretsKeyFile))
	switch {
	case err == nil:
		return mysql.NewFileCredentialStore(filepath.Join(dir, credFile), box), nil
	case errors.Is(err, os.ErrNotExist):
		return noKeyCreds{path: filepath.Join(dir, credFile), err: fmt.Errorf("kunci kredensial: %w", err)}, nil
	}
	return nil, fmt.Errorf("kunci kredensial: %w", err)
}

// noKeyCreds is the stored account of an agent with no sealing key: none
// while the account file at path is missing, else err.
type noKeyCreds struct {
	path string
	err  error
}

func (c noKeyCreds) Load() (proto.ConnectParams, bool, error) {
	if _, err := os.Lstat(c.path); errors.Is(err, os.ErrNotExist) {
		return proto.ConnectParams{}, false, nil
	}
	return proto.ConnectParams{}, false, c.err
}

func (c noKeyCreds) Save(proto.ConnectParams) error { return c.err }
func (c noKeyCreds) Clear() error                   { return c.err }

// cliRealHost finds this server's MySQL installation for cliMySQLHost.
// Tests replace it.
var cliRealHost = mysql.NewRealHost

// parseDirOnly parses "[--dir DIR]" with no other argument.
func parseDirOnly(name string, args []string, stderr io.Writer) (dir string, ok bool) {
	fs := newFlagSet(name, stderr)
	d := fs.String("dir", config.DefaultDir, "direktori konfigurasi agent")
	if err := fs.Parse(args); err != nil {
		return "", false
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", false
	}
	return *d, true
}

// cliDBTimeout is how long cliDB gives f; tests shorten it.
var cliDBTimeout = time.Minute

// unlockMarkerStep is unlock-master's marker step; tests replace it.
var unlockMarkerStep = mysql.UnlockMasterMarker

// cliDB runs f on the agent's MySQL in dir, within cliDBTimeout, with
// SIGINT, SIGTERM and SIGHUP held (holdSignals).
func cliDB(dir string, f func(ctx context.Context, db *sql.DB) error) error {
	h, err := cliMySQLHost(dir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, cliDBTimeout)
	defer cancel()
	db, err := h.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	// lock-master's and unlock-master's steps lift super_read_only for the
	// marker: SIGHUP (a dropped SSH session) must not end one half done, and
	// SIGINT and SIGTERM only end the context above.
	hold, unhold := holdSignals()
	hold()
	defer unhold()
	return f(ctx, db)
}

// cliLockFor is how long a lock-master lock lasts on paper; a lock with
// no candidate is never lifted automatically, whatever its deadline.
const cliLockFor = 24 * time.Hour

// lockMasterBetweenHolds runs in lock-master between its hold of the lock
// file's flock (the marker step) and the one that writes its lock file;
// tests replace it to put a candidate's lock between the two.
var lockMasterBetweenHolds = func() {}

// mainLockMaster is "agent lock-master": root makes MySQL read-only, also
// across restarts, and writes the promote lock with no candidate
// (mysql.CLILockCandidate), so the panel cannot make it writable again.
func mainLockMaster(args []string, stdout, stderr io.Writer) int {
	dir, ok := parseDirOnly("agent lock-master", args, stderr)
	if !ok {
		return 2
	}
	p, _ := mysql.LoadPins(dir) // the lock does not depend on the role or source pins
	// A note of a candidate that may have opened (R278, R280): no new lock
	// beside it (P465); unlock-master is the exit. Read again under the flock
	// in both holds below (a guard round may write it in between).
	if n, stands := p.ReadLeftoverNote(); stands {
		fmt.Fprintln(stderr, mysql.LeftoverNoteLockText(mysql.LeftoverNoteLockMaster, n))
		return 1
	}
	// An early read, outside the flock, so that a lock that stands is refused
	// with no MySQL connection; the read that counts is the one under the
	// flock below.
	if l, locked, err := p.ReadLock(); err != nil {
		fmt.Fprintf(stderr, "kunci promosi tidak bisa dibaca: %v\n", err)
		return 1
	} else if locked {
		lockMasterRefuse(stderr, l)
		return 1
	}
	// One hold of the lock file's flock: the lock is read again, and when
	// none stands the promote lock marker becomes dbp-nobody, so that a
	// marker copied or left by hand never names a candidate under this lock
	// (mysql.LockMasterMarker; it lifts super_read_only through the lift
	// gate only when it is ON already, read_only stays ON). A lock that
	// stands now keeps the marker, the flags and the lock. A marker that
	// cannot be written never stops the lock: it is said once the lock is
	// taken (P317, P345).
	//
	// mysql.LockWrites, as the promote lock: both flags ON and persisted. A
	// failure of its second statement leaves MySQL locked (now and after a
	// restart): it is said, and the lock file is still written.
	var (
		warnErr, markErr, readErr error
		standing                  mysql.PromoteLock
		stands                    bool
		markLeft                  *mysql.MarkerLeftError
		noted                     *mysql.LeftoverNoteStands
		armedErr                  error
	)
	var (
		l       mysql.PromoteLock
		written bool
		wErr    error
	)
	err := cliDB(dir, func(ctx context.Context, db *sql.DB) error {
		standing, stands, readErr, markErr = mysql.LockMasterMarker(ctx, db, p, cliLiftLock)
		if stands || readErr != nil {
			return nil
		}
		// The note, read under the flock (before the marker step, or
		// written by it): nothing is locked (P465).
		if n, ok := errors.AsType[*mysql.LeftoverNoteStands](markErr); ok {
			noted = n
			return nil
		}
		// An armed entry whose note could not be written (P471), or an armed
		// record that cannot be read (P476): nothing is locked (ruling R284
		// 3.2).
		if cliArmedRefusal(markErr) {
			armedErr = markErr
			return nil
		}
		// A -u marker left over that cannot be replaced: nothing is locked
		// (P418; the agent keeps trying every 30 s).
		if left, ok := errors.AsType[*mysql.MarkerLeftError](markErr); ok {
			markLeft = left
			return nil
		}
		// A marker step that ran long never takes the time the lock needs.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cliDBTimeout)
		defer cancel()
		locked, err := mysql.CLILockWrites(ctx, db)
		if locked {
			warnErr = err
		} else if err != nil {
			return err
		}
		// The hold above and this write are not one step: write only when no
		// lock appeared meanwhile (a planned promotion's), under the lock
		// file's flock (FR-14). A lock that did keeps its marker, which
		// lockForPromote wrote under that flock; this command never touches
		// it. In the same hold the marker is read again: a candidate's lock
		// that came and went in between leaves its marker with no lock, and
		// it must not stand under this lock (I1). The lock is written even
		// when that marker cannot be made dbp-nobody (P317).
		lockMasterBetweenHolds()
		// This read is the one that counts: it replaces the first step's.
		l, written, markErr, wErr = mysql.LockMasterWriteLock(ctx, db, p, cliLiftLock,
			mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(cliLockFor)})
		return nil
	})
	if err != nil {
		fmt.Fprintf(stderr, "gagal mengunci MySQL: %v\n", err)
		return 1
	}
	if readErr != nil {
		fmt.Fprintf(stderr, "kunci promosi tidak bisa dibaca: %v\n", readErr)
		return 1
	}
	if stands {
		lockMasterRefuse(stderr, standing)
		return 1
	}
	if noted != nil {
		fmt.Fprintln(stderr, noted.Error())
		return 1
	}
	if armedErr != nil {
		fmt.Fprintln(stderr, armedErr.Error())
		return 1
	}
	if markLeft != nil {
		fmt.Fprintln(stderr, markLeft.Error())
		return 1
	}
	if warnErr != nil {
		fmt.Fprintf(stderr, "Perhatian: %v\n", warnErr)
	}
	if stands := (*mysql.LockStandsUnsyncedError)(nil); errors.As(wErr, &stands) {
		fmt.Fprintf(stderr, "MySQL sudah read-only, dan %v\n", stands)
		return 1
	}
	if wErr != nil {
		// Also a note or an armed entry that appeared between the two holds
		// (P465, P471, P476): MySQL is read-only by now, which the refusal
		// itself does not say, and no lock file is written.
		fmt.Fprintf(stderr, "MySQL sudah read-only, tetapi kunci promosi gagal ditulis: %v\n", wErr)
		return 1
	}
	if !written {
		fmt.Fprintf(stderr, "MySQL sudah read-only, tetapi sementara itu master dikunci untuk promosi (kandidat %s, sampai %s); "+
			"kunci itu dibiarkan dan kunci lock-master tidak ditulis\n", l.Candidate, l.Deadline.Local().Format(time.RFC3339))
		return 1
	}
	// The success line and P317 name, per role, what unlock-master does
	// with this lock there (one read of the role): on a master or an
	// unassigned server it opens it; on a replica or quarantined server it
	// removes only the lock file (P352, P354); with pins that cannot be read
	// it refuses (P353, P345, which name no command).
	role, rerr := p.RoleErr()
	switch {
	case rerr != nil:
		fmt.Fprintf(stdout, lockMasterDoneUnreadPins+"\n", rerr)
	case role == "replica" || role == "quarantined":
		fmt.Fprintln(stdout, lockMasterDoneElsewhere)
	default:
		fmt.Fprintln(stdout, lockMasterDone)
	}
	if markErr != nil {
		markErr = cliLiftCause(markErr)
		switch {
		case rerr != nil:
			fmt.Fprintf(stderr, lockMasterMarkerWarnNoExit+"\n", markErr)
		case role == "replica" || role == "quarantined":
			fmt.Fprintf(stderr, lockMasterMarkerWarnRemove+"\n", markErr)
		default:
			fmt.Fprintf(stderr, lockMasterMarkerWarn+"\n", markErr)
		}
	}
	return 0
}

const (
	// lockMasterDone is lock-master's success line on a server pinned
	// master or unassigned, where unlock-master opens the lock.
	lockMasterDone = "master dikunci (super_read_only, juga setelah restart); buka dengan: sudo dbpanel agent unlock-master"
	// lockMasterDoneElsewhere is P352 (not in the spec): the success line
	// on a server pinned replica or quarantined, where unlock-master removes
	// only the lock file (unlockCLILockElsewhere).
	lockMasterDoneElsewhere = "server ini dikunci (super_read_only, juga setelah restart); hapus kunci ini dengan: sudo dbpanel agent " +
		"unlock-master (di server ini perintah itu hanya menghapus berkas kunci; MySQL tidak dibuka)"
	// lockMasterDoneUnreadPins is P353 (not in the spec): the success line
	// when the pins cannot be read (the cause), where unlock-master refuses
	// to open or remove the lock.
	lockMasterDoneUnreadPins = "server ini dikunci (super_read_only, juga setelah restart), tetapi pin peran server ini tidak bisa dibaca " +
		"(%v); unlock-master menolak membuka atau menghapus kunci ini sampai pin itu bisa dibaca lagi"
)

// lockMasterRefuse is the refusal of lock-master under a promote lock that
// stands.
func lockMasterRefuse(stderr io.Writer, l mysql.PromoteLock) {
	fmt.Fprintf(stderr, "master sudah dikunci (kandidat %s, sampai %s); buka dulu dengan: sudo dbpanel agent unlock-master\n",
		l.Candidate, l.Deadline.Local().Format(time.RFC3339))
}

const (
	// lockMasterMarkerWarn is P317: lock-master took its lock, but the
	// promote lock marker could not be replaced with dbp-nobody (the cause).
	// Printed only after the lock is written and only where unlock-master
	// opens that lock.
	lockMasterMarkerWarn = "Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); kunci ini tetap dipasang. " +
		"Selama kunci ini berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka tulis sebagai master baru. " +
		"Buka kunci ini dengan sudo dbpanel agent unlock-master bila tidak lagi diperlukan; bila tanda itu saat itu masih tidak bisa diganti, " +
		"perintah itu belum membuka server ini dan menawarkan jalan terakhir \"buka paksa\" dengan syaratnya."
	// lockMasterMarkerWarnNoExit is P345 (not in the spec): P317 for a
	// server whose pins cannot be read, where unlock-master refuses to open
	// or remove the lock, so its last sentence, which names that command, is
	// left out.
	lockMasterMarkerWarnNoExit = "Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); kunci ini tetap dipasang. " +
		"Selama kunci ini berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka tulis sebagai master baru."
	// lockMasterMarkerWarnRemove is P354 (not in the spec): P345 for a
	// server pinned replica or quarantined, naming the removal unlock-master
	// does there (the lock file only; MySQL is not opened).
	lockMasterMarkerWarnRemove = lockMasterMarkerWarnNoExit + " Kunci ini bisa dihapus dengan sudo dbpanel agent unlock-master " +
		"bila tidak lagi diperlukan; di server ini perintah itu hanya menghapus berkas kunci dan tidak membuka MySQL."
	// unlockMasterMarkerWarn is P316: unlock-master on a master opened
	// writes and removed the lock, but the promote lock marker could not be
	// replaced with dbp-nobody (the cause). Printed after the done message.
	unlockMasterMarkerWarn = "Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); server ini tetap bisa ditulis. " +
		"Tanda itu diganti saat server ini dikunci lagi."
)

// parseUnlockMasterArgs parses "[--ya] [--dir DIR]" with no other argument.
func parseUnlockMasterArgs(args []string, stderr io.Writer) (dir string, yes, ok bool) {
	fs := newFlagSet("agent unlock-master", stderr)
	d := fs.String("dir", config.DefaultDir, "direktori konfigurasi agent")
	y := fs.Bool("ya", false, "tanpa pertanyaan")
	if err := fs.Parse(args); err != nil {
		return "", false, false
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", false, false
	}
	return *d, *y, true
}

// mainUnlockMaster is "agent unlock-master": MySQL writable again (also
// after a restart) and the promote lock removed. Running it again on a
// master is harmless. It runs only on a server pinned master, or an
// unassigned one holding a lock-master lock (candidate "cli"): a replica
// or quarantined server is never made writable by it. On a server pinned
// replica, quarantined or unassigned that holds a candidate's lock left
// from when it was a master, it only removes that lock file, after asking
// (unlockCandidateLock, R113); so it does with a lock-master lock on a
// server pinned replica or quarantined (unlockCLILockElsewhere, M1).
//
// Under a promote lock with a candidate it asks first (C9; --ya skips the
// question and prints what it bypasses instead): it opens only on "ya",
// and only when the lock and the role on disk are still the ones the
// question was asked about. A lock file that cannot be read is asked
// about the same way (P82; --ya: P83), since it may hold a candidate's
// lock.
//
// The opening itself goes under this server's unlock sign (review W5 U1),
// taken without waiting and held across a re-read of the role and the lock
// and the opening statements (on the sign's own session). A sign held by
// another session is asked about (P386; --ya: P387), so that this command
// stays the exit P311 names. The candidate's open sign is not read: the CLI
// holds no account for the candidate (the agent gets it from the panel).
func mainUnlockMaster(args []string, in io.Reader, stdout, stderr io.Writer) int {
	dir, yes, ok := parseUnlockMasterArgs(args, stderr)
	if !ok {
		return 2
	}
	// Its texts carry names and errors from MySQL.
	stdout, stderr = terminalWriter{stdout}, terminalWriter{stderr}
	p, _ := mysql.LoadPins(dir)
	// Before its question the command only reads (ruling R292): every armed
	// entry with no lock file is shown with the note (ReadLeftoverNoteArmed)
	// and becomes the note only after "ya", under the flock
	// (unlockConvertAfterYa); a question declined, or a --ya refused, leaves
	// the agent directory and MySQL as they were.
	// One reader for every question: a second bufio.Reader on in would
	// lose what the first one buffered.
	rd := bufio.NewReader(in)
	// One read: pins that cannot be read are never taken for a role.
	role, perr := p.RoleErr()
	l, locked, lerr := p.ReadLock()
	cliLocked := perr == nil && role == "unassigned" && lerr == nil && locked && l.Candidate == mysql.CLILockCandidate
	if perr == nil && role != "master" {
		// The note of a candidate that may have opened, on a server that is
		// not master (R282, I-2): the exit P466 names. Only the note goes
		// (and a lock file as the non-master rules remove it); MySQL is not
		// reached.
		if n, noted := p.ReadLeftoverNoteArmed(); noted {
			return unlockNoteNonMaster(p, role, n, l, locked, lerr, yes, rd, stdout, stderr)
		}
	}
	if perr == nil && (role == "master" || cliLocked) {
		// The roles whose MySQL this command opens: it must get in, also while
		// another program answers the stored address.
		restore, ok := unlockReachMySQL(dir, yes, in, rd, stdout, stderr)
		if !ok {
			return 1
		}
		defer restore()
	}
	if perr == nil && lerr == nil && locked && l.Candidate != mysql.CLILockCandidate {
		// A candidate's lock, whatever the role (spec 6.4): its claim is read
		// first, dbp-nobody goes first and the claim must be free
		// (unlockCandidateLock, cli_unlock_claimed.go).
		return unlockCandidateLock(p, role, l, yes, rd, stdout, stderr)
	}
	if perr == nil && (role == "replica" || role == "quarantined") && lerr == nil && locked && l.Candidate == mysql.CLILockCandidate {
		return unlockCLILockElsewhere(p, role, l, yes, in, stdout, stderr)
	}
	if perr == nil && role == "master" && lerr == nil && !locked {
		// No lock file: a marker of the -u form, or one that cannot be read,
		// is replaced before anything opens (spec 6.4 item 3, task 10 carry).
		if code, handled := unlockNoLockFile(p, yes, rd, stdout, stderr); handled {
			return code
		}
	}
	if role != "master" && !cliLocked {
		switch {
		case perr != nil:
			fmt.Fprintf(stderr, "pin peran tidak bisa dibaca (%v); unlock-master hanya untuk master\n", perr)
		case lerr != nil:
			fmt.Fprintf(stderr, "server ini dipin sebagai %s dan kunci promosi tidak bisa dibaca (%v); unlock-master hanya untuk master\n", role, lerr)
		default:
			// Every lock on a server not pinned master is handled above:
			// what is left here holds none.
			fmt.Fprintf(stderr, unlockMasterNothing+"\n", role)
		}
		return 1
	}
	if perr == nil && (role == "master" || cliLocked) && (lerr != nil || (locked && l.Candidate == mysql.CLILockCandidate)) {
		// No candidate lock to take the order from (R258): the marker is read
		// first; a -u or unreadable one is replaced by dbp-nobody before any
		// opening, and MySQL not reached stops (P458).
		kind := "cli"
		if lerr != nil {
			kind = "unreadable"
		}
		if code, handled := unlockMarkerGuard(p, role, kind, l, lerr, yes, rd, stdout, stderr); handled {
			return code
		}
	}
	if lerr != nil {
		// A lock file that cannot be read may hold a candidate's lock (M-3):
		// asked as under one, with the read's error in place of the
		// candidate (--ya skips the question and says what it bypasses).
		if !yes {
			fmt.Fprintf(stdout, unlockMasterUnreadableAsk, lerr)
			line, _ := rd.ReadString('\n')
			if strings.TrimSpace(line) != "ya" {
				fmt.Fprintln(stdout, unlockMasterCancelled)
				return 1
			}
			// Nothing opens on what was shown unless the role is the same
			// and the file still cannot be read: one that reads now (or is
			// gone) is a changed lock.
			if now, err := p.RoleErr(); err != nil || now != role {
				fmt.Fprintln(stderr, setRoleChanged)
				return 1
			}
			if _, _, err := p.ReadLock(); err == nil {
				fmt.Fprintln(stderr, unlockMasterLockChanged)
				return 1
			}
		}
	}
	// The opening goes under this server's unlock sign (review W5 U1), as
	// the agent's own openings do: a candidate's last read refuses while it
	// is held. It is taken without waiting; held by another session, root
	// is asked (P386) or, with --ya, told afterwards what was bypassed
	// (P387). The role and the lock are read again under it: nothing opens
	// on what was decided unless it is still what is on disk.
	sign, signHolder, ok := cliUnlockSign(dir, yes, rd, stdout, stderr)
	if !ok {
		return 1
	}
	defer sign.Close()
	if now, err := p.RoleErr(); err != nil || now != role {
		fmt.Fprintln(stderr, setRoleChanged)
		return 1
	}
	if !unlockLockSame(p, l, locked, lerr) {
		fmt.Fprintln(stderr, unlockMasterLockChanged)
		return 1
	}
	// mysql.OpenWrites, as every other unlock: both flags OFF and
	// persisted, on the sign's session when the sign is held. On a failure
	// the lock file stays.
	var clearErr, flagsErr, markErr, unsynced error
	var ro, sro bool
	noteRootRelease(p, stderr)
	err := cliDB(dir, func(ctx context.Context, db *sql.DB) error {
		open := func() error { return mysql.CLIOpenWrites(ctx, db) }
		if sign != nil {
			open = func() error { return sign.OpenWrites(ctx) }
		}
		if err := open(); err != nil {
			return err
		}
		unlockAfterOpen()
		mysql.ClearPutBackRecord(cliLiftLock)
		clearErr = p.ClearLock()
		if errors.Is(clearErr, mysql.ErrUnsynced) {
			// The file is gone: the steps after it run all the same.
			unsynced, clearErr = clearErr, nil
		}
		if clearErr != nil || (role != "master" && !cliLocked) {
			return nil
		}
		// With the lock gone, on a master or an unassigned server that was
		// held by lock-master: the promote lock marker becomes dbp-nobody,
		// under the lock file's flock and only while no lock stands (a lock
		// taken meanwhile keeps its marker). Its error never changes the
		// result: it is P316 after the done message. It runs on a context of
		// its own, so that a slow step never uses up the time the flags read
		// (and the result) depend on, and before that read, so that what is
		// said about the flags is the final state.
		markErr = unlockMarkerStep(ctx, db, p, cliLiftLock)
		// An unassigned server's result is what it was before this step: its
		// flags are not read, since the texts for a flag that cannot be read
		// or reads ON say to run unlock-master again, which refuses once the
		// lock file is gone.
		if role != "master" {
			return nil
		}
		// On a master the guard may have locked MySQL again between the
		// open and the removal (Task 20a M1): it locks under the lock
		// file's flock, which ClearLock took, so the flags read now are
		// final for the guard. C7 is never said over a read-only master.
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), cliDBTimeout)
		defer fcancel()
		flagsErr = db.QueryRowContext(fctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro)
		return nil
	})
	if err != nil {
		fmt.Fprintf(stderr, "gagal membuka kunci MySQL: %v\n", err)
		return 1
	}
	if lerr != nil && yes {
		// P83 says MySQL was opened: printed only once it was (Task 20a M3).
		fmt.Fprintf(stderr, unlockMasterUnreadableYa+"\n", lerr)
	}
	if signHolder != "" && yes {
		// P387 says MySQL was opened: printed only once it was.
		fmt.Fprintf(stderr, unlockMasterSignBypassed+"\n", signHolder)
	}
	switch {
	case clearErr != nil:
		fmt.Fprintf(stderr, "MySQL sudah bisa ditulis, tetapi kunci promosi gagal dihapus: %v\n", clearErr)
		return 1
	case flagsErr != nil:
		fmt.Fprintf(stderr, unlockMasterFlagsUnread+"\n", flagsErr)
		return 1
	case ro || sro:
		fmt.Fprintf(stderr, unlockMasterRelocked+"\n", onOff(ro), onOff(sro))
		return 1
	}
	fmt.Fprintln(stdout, unlockMasterDone)
	if markErr != nil {
		fmt.Fprintf(stderr, unlockMasterMarkerWarn+"\n", cliLiftCause(markErr))
	}
	if unsynced != nil {
		fmt.Fprintf(stderr, unlockRemovedUnsynced+"\n", unsynced)
		return 1
	}
	return 0
}

// textReleaseNotRecorded is P802: unlock-master could not record that root
// opens this server.
const textReleaseNotRecorded = "Perhatian: pembukaan ini tidak bisa dicatat di direktori agent (%v), jadi panel mungkin tidak " +
	"tahu server ini sengaja dibuka."

// noteRootRelease records that root is about to open this server
// (mysql.RootReleaseFile), before MySQL is opened. A record that cannot be
// written never stops the opening: unlock-master is the exit of a locked
// master.
func noteRootRelease(p *mysql.Pins, stderr io.Writer) {
	if err := p.RecordRootRelease(); err != nil {
		fmt.Fprintf(stderr, textReleaseNotRecorded+"\n", err)
	}
}

// textArmedFlockFailed is unlock-master's refusal when the lock file's flock
// could not be taken to convert the armed record after "ya": why.
const textArmedFlockFailed = "berkas kunci promosi tidak bisa dikunci untuk membaca daftar tanda kunci promote: %v"

// cliArmedRefusal is whether err is the armed record's refusal: P471 (a note
// that could not be written) or P476 (a record that cannot be read).
func cliArmedRefusal(err error) bool {
	_, noteErr := errors.AsType[*mysql.ArmedNoteError](err)
	_, unread := errors.AsType[*mysql.ArmedUnreadError](err)
	return noteErr || unread
}

// takeCLIUnlockSign is mysql.TakeCLIUnlockSign; tests replace it.
var takeCLIUnlockSign = mysql.TakeCLIUnlockSign

// cliUnlockSign takes this server's unlock sign for unlock-master's opening,
// never waiting. When another session holds it, root is asked P386 (with
// --ya, nothing is asked): on "ya" the opening goes on without the sign
// (sign nil, holder the holder's id), on anything else P3 and ok false.
// unlock-master stays a working exit while the sign is held (it is the exit
// P311 names). A failure to reach MySQL is said as cliDB's and ok is false.
func cliUnlockSign(dir string, yes bool, rd *bufio.Reader, stdout, stderr io.Writer) (sign *mysql.CLIUnlockSign, holder string, ok bool) {
	h, err := cliMySQLHost(dir)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), cliDBTimeout)
		var held bool
		sign, holder, held, err = takeCLIUnlockSign(ctx, h)
		cancel()
		if err == nil && !held {
			return sign, "", true
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "gagal membuka kunci MySQL: %v\n", err)
		return nil, "", false
	}
	if !yes {
		fmt.Fprintf(stdout, unlockMasterSignAsk, holder)
		line, _ := rd.ReadString('\n')
		if strings.TrimSpace(line) != "ya" {
			fmt.Fprintln(stdout, unlockMasterCancelled)
			return nil, "", false
		}
	}
	return nil, holder, true
}

// unlockLockSame is whether the promote lock file is still what unlock-master
// decided on: unreadable when lerr was set, else l when locked, else none.
func unlockLockSame(p *mysql.Pins, l mysql.PromoteLock, locked bool, lerr error) bool {
	now, ok, err := p.ReadLock()
	switch {
	case lerr != nil:
		return err != nil
	case err != nil || ok != locked:
		return false
	case !locked:
		return true
	}
	return now.Candidate == l.Candidate && now.Deadline.Equal(l.Deadline)
}

// unlockCLILockElsewhere is unlock-master on a server pinned role (replica
// or quarantined) holding l, a lock-master lock (M1): unlock-master never
// opens MySQL there, so it removes only the lock file, as for a candidate's
// stale lock. It asks P347 (--ya skips the question and says P349 once the
// lock is gone), reads the role again after "ya", and removes the lock file
// under its flock only while it is still l. No MySQL connection is opened:
// the server stays read-only as its role and the guard keep it; the lock
// only held a pinned master read-only, and stood in the way of a rebuild's
// clone plugin (P100).
func unlockCLILockElsewhere(p *mysql.Pins, role string, l mysql.PromoteLock, yes bool, in io.Reader, stdout, stderr io.Writer) int {
	if !yes {
		fmt.Fprintf(stdout, unlockCLILockAsk, role)
		line, _ := bufio.NewReader(in).ReadString('\n')
		if strings.TrimSpace(line) != "ya" {
			fmt.Fprintln(stdout, unlockMasterCancelled)
			return 1
		}
		// Nothing is removed on what was shown unless the role is the same.
		if now, err := p.RoleErr(); err != nil || now != role {
			fmt.Fprintln(stderr, setRoleChanged)
			return 1
		}
	}
	// The lock is read again under its flock and removed only while it is
	// still the one shown (or, with --ya, read): another is a changed lock.
	removed, err := p.ClearCLILockOf(l)
	var unsynced error
	if errors.Is(err, mysql.ErrUnsynced) {
		removed, unsynced, err = true, err, nil
	}
	if err != nil {
		fmt.Fprintf(stderr, unlockCLILockFailed+"\n", err)
		return 1
	}
	if !removed {
		fmt.Fprintln(stderr, unlockMasterLockChanged)
		return 1
	}
	if yes {
		fmt.Fprintf(stderr, unlockCLILockYa+"\n", role)
	}
	fmt.Fprintln(stdout, unlockCLILockDone)
	if unsynced != nil {
		fmt.Fprintf(stderr, unlockRemovedUnsynced+"\n", unsynced)
		return 1
	}
	return 0
}

const (
	// unlockCLILockAsk is P347 (not in the spec): unlock-master's question
	// on a server pinned replica or quarantined (%s, the role) that holds a
	// lock-master lock.
	unlockCLILockAsk = "Server ini dipin sebagai %s dan dikunci dengan lock-master. Perintah ini hanya menghapus berkas kunci " +
		"itu; MySQL server ini tidak dibuka dan tidak diubah, jadi tetap baca-saja (read-only) bila sekarang begitu. " +
		"Sesudah kunci ini dihapus, kunci itu tidak lagi menahan server ini baca-saja bila kelak ia menjadi master " +
		"(lewat promote atau sudo dbpanel agent set-role master). Ketik ya untuk melanjutkan, atau apa saja untuk " +
		"membatalkan: "
	// unlockCLILockDone is P348 (not in the spec).
	unlockCLILockDone = "Kunci lock-master dihapus. MySQL server ini tidak diubah."
	// unlockCLILockYa is P349 (not in the spec), what --ya bypasses: the
	// role.
	unlockCLILockYa = "Perhatian: kunci lock-master dihapus dari server yang dipin %s tanpa bertanya; kunci itu tidak lagi " +
		"menahan server ini baca-saja (read-only) bila kelak ia menjadi master. MySQL server ini tidak diubah."
	// unlockCLILockFailed is P350 (not in the spec): the lock file could
	// not be removed (its flock not had, or the removal failed): the cause.
	unlockCLILockFailed = "Kunci lock-master gagal dihapus (%v); MySQL server ini tidak diubah. Jalankan lagi: sudo dbpanel agent unlock-master"
	// unlockMasterNothing is P351 (not in the spec, replaces "...; unlock-master
	// hanya untuk master atau server yang dikunci dengan lock-master"):
	// unlock-master on a server pinned %s (not master) that holds no promote
	// lock.
	unlockMasterNothing = "server ini dipin sebagai %s dan tidak menyimpan kunci promosi; unlock-master tidak mengubah apa pun di sini"
)

const (
	// unlockStaleLockAsk is P174: the role, the candidate, the deadline.
	unlockStaleLockAsk = "Server ini dipin sebagai %s dan masih menyimpan kunci promote untuk kandidat %s (tenggat %s) dari " +
		"saat ia menjadi master. Perintah ini hanya menghapus berkas kunci itu; MySQL server ini tidak dibuka dan tidak " +
		"diubah. Sesudah kunci ini dihapus, server ini bisa dibuka tanpa pemeriksaan kandidat itu bila kelak dipin master " +
		"lagi; bila kandidat itu sudah menjadi master, Anda lalu punya dua master yang bisa ditulis. Ketik ya untuk " +
		"melanjutkan, atau apa saja untuk membatalkan: "
	// unlockStaleLockDone is P175.
	unlockStaleLockDone = "Kunci promote lama dihapus. MySQL server ini tidak diubah."
	// unlockStaleLockYa is P176, what --ya bypasses: the candidate, the
	// deadline, the role.
	unlockStaleLockYa = "Perhatian: kunci promote untuk kandidat %s (tenggat %s) dihapus dari server yang dipin %s tanpa " +
		"memeriksa kandidat itu; MySQL server ini tidak diubah."
	// P194 (not in the spec)
	// unlockStaleLockFailed: the lock file could not be removed: the cause.
	// unlockRemovedUnsynced is P768: unlock-master removed the lock, but the
	// removal is not surely on disk.
	unlockRemovedUnsynced = "Berkas kunci promosi sudah dihapus, tetapi penghapusan itu belum tentu tersimpan ke disk (%v): bila listrik " +
		"padam, berkas itu bisa muncul lagi dan mengunci server ini lagi. Periksa disk server ini; bila itu terjadi, jalankan lagi: " +
		"sudo dbpanel agent unlock-master"
	unlockStaleLockFailed = "Kunci promote lama gagal dihapus (%v); MySQL server ini tidak diubah. Jalankan lagi: sudo dbpanel agent unlock-master"
)

// unlockAfterOpen runs in unlock-master between its open and the removal
// of the lock file; tests replace it to cross it with the guard.
var unlockAfterOpen = func() {}

// onOff is a flag as MySQL names it.
func onOff(on bool) string {
	if on {
		return "ON"
	}
	return "OFF"
}

const (
	// unlockMasterRelocked (P103, not in the spec): on a master, the
	// flags read after the lock file went show MySQL locked again (the
	// guard's round between the open and the removal, or a lock taken
	// meanwhile): read_only, then super_read_only. Running unlock-master
	// again opens it (no lock file now) or asks about a new lock.
	unlockMasterRelocked = "Kunci promosi sudah dihapus, tetapi MySQL server ini terkunci lagi sementara itu (read_only=%s, super_read_only=%s); jalankan lagi: sudo dbpanel agent unlock-master"
	// unlockMasterFlagsUnread (P104, not in the spec): on a master, the
	// flags could not be read after the lock file went: the cause.
	unlockMasterFlagsUnread = "Kunci promosi sudah dihapus, tetapi MySQL server ini tidak bisa dibaca untuk memastikan ia bisa ditulis (%v); jalankan lagi: sudo dbpanel agent unlock-master"
)

const (
	// unlockMasterAsk is the question under a candidate's promote lock
	// (C9): the candidate, then the deadline.
	unlockMasterAsk = "Server ini dikunci untuk promote kandidat %s (tenggat %s). Perintah ini membuka kunci tanpa memeriksa kandidat itu atau replika lain; bila salah satunya sudah menjadi master, Anda akan punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	// unlockMasterReplicas is P727, printed before unlockMasterAsk when the
	// lock records replicas: their host:port, those silent at lock time
	// marked (unlockMasterSilent, part of P727).
	unlockMasterReplicas = "Replika yang tercatat di kunci ini dan tidak diperiksa perintah ini: %s. Pastikan dulu tidak satu pun dari mereka sudah menjadi master."
	unlockMasterSilent   = " (tidak menjawab saat master dikunci)"
	// unlockMasterUnreadableAsk is the question when the promote lock file
	// cannot be read (P82, not in the spec): the read's error.
	unlockMasterUnreadableAsk = "Kunci promosi di server ini tidak bisa dibaca (%v); kunci itu mungkin dipasang untuk promote ke server lain. Perintah ini membuka MySQL server ini untuk ditulis dan menghapus berkas kunci itu tanpa memeriksa kandidat atau replika mana pun; bila salah satunya sudah menjadi master, Anda akan punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	// unlockMasterUnreadableYa is what --ya bypasses when the promote
	// lock file cannot be read (P83, not in the spec): the read's error.
	unlockMasterUnreadableYa = "Perhatian: kunci promosi di server ini tidak bisa dibaca (%v); MySQL dibuka untuk ditulis tanpa memeriksa kandidat atau replika mana pun. Bila salah satunya sudah menjadi master, kini ada dua master yang bisa ditulis."
	// unlockMasterSignAsk is P386 (review W5 U1, not in the spec): the
	// question when this server's unlock sign is held by another session:
	// its connection id, or "tidak diketahui".
	unlockMasterSignAsk = "Tanda \"sedang membuka kunci\" di MySQL server ini dipegang sambungan lain (id %s): agent sedang membuka kunci promote-nya sendiri atau membuka MySQL atas perintah panel, atau sambungan lain memakai nama itu. Promote ke server lain memeriksa tanda ini sebelum membuka tulis di sana. Bila perintah ini membuka MySQL server ini tanpa tanda itu, promote ke server lain yang sedang berjalan tidak melihatnya dan bisa tetap membuka tulis, sehingga dua server menerima tulisan. Sebaiknya batalkan dan jalankan perintah ini lagi sebentar lagi. Ketik ya untuk tetap membuka tanpa tanda itu, atau apa saja untuk membatalkan: "
	// unlockMasterSignBypassed is P387 (review W5 U1, not in the spec): what
	// --ya bypassed when the unlock sign was held by another session (its
	// connection id), printed once MySQL was opened.
	unlockMasterSignBypassed = "Perhatian: tanda \"sedang membuka kunci\" di MySQL server ini dipegang sambungan lain (id %s); MySQL dibuka tanpa tanda itu. Promote ke server lain yang sedang berjalan tidak melihat pembukaan ini; bila server lain itu juga membuka tulis, kini ada dua server yang bisa ditulis."
	// unlockMasterCancelled follows any answer but "ya" (P3).
	unlockMasterCancelled = "Dibatalkan; kunci tidak dibuka."
	// unlockMasterLockChanged: the lock was removed, or its candidate or
	// deadline changed, while root read the question (P4).
	unlockMasterLockChanged = "Kunci promosi di server ini berubah selama Anda membaca; jalankan perintah ini lagi."
)

// unlockMasterDone is what unlock-master says once MySQL is open (C7).
const unlockMasterDone = "MySQL server ini bisa ditulis lagi, dan tetap begitu sesudah MySQL di-restart."

// The question of forget-replica about a replica connected now (R-120).
const (
	// textForgetConnectedAsk is P899, %[1]s the host.
	textForgetConnectedAsk = "%[1]s masih tersambung ke server ini dan membaca binary log-nya sekarang. Bila dilupakan, " +
		"penjaga kunci promosi tidak lagi menunggunya, dan selama tersambung agent bisa mencatatnya lagi. Bila " +
		"replikasinya baru saja dihentikan, sambungannya bisa masih terlihat sebentar: batalkan, tunggu satu menit, lalu " +
		"jalankan perintah ini lagi. Bila replika itu masih mereplikasi padahal tidak dipakai lagi, batalkan, hentikan dulu " +
		"replikasinya (Lepas replika di panel, atau sebagai root MySQL di replika itu: STOP REPLICA; RESET REPLICA ALL;), " +
		"tunggu satu menit, lalu jalankan perintah ini lagi. " + textForgetConfirm
	// textForgetConfirm ends P899 and P909.
	textForgetConfirm = "Ketik ya untuk tetap melupakannya, atau apa saja untuk membatalkan: "
	// textForgetNamesAsk is P909: the host, the cause, then where the
	// binary log is read from.
	textForgetNamesAsk = "Tidak bisa dipastikan apakah %[1]s masih tersambung ke server ini: pencarian nama (DNS) gagal " +
		"(%[2]v), sedangkan binary log server ini sedang dibaca dari %[3]s. Bila salah satunya %[1]s dan ia dilupakan, " +
		"penjaga kunci promosi tidak lagi menunggunya. Pastikan %[1]s tidak menerima tulisan aplikasi. " + textForgetConfirm
	// textForgetNamesYa is P910: the host, then the cause.
	textForgetNamesYa = "Perhatian: tidak bisa dipastikan apakah %s masih tersambung ke server ini (pencarian nama gagal: " +
		"%v); tetap dilupakan karena --ya."
	// textForgetCancelled is P900.
	textForgetCancelled = "Dibatalkan; daftar replika dan kunci promosi tidak diubah."
	// textForgetConnectedYa is P901, what --ya bypasses: the host.
	textForgetConnectedYa = "Perhatian: %s masih tersambung ke server ini dan membaca binary log-nya; tetap dilupakan " +
		"karena --ya. Selama tersambung, agent bisa mencatatnya lagi di daftar replika."
	// textForgetUnread is P902: the cause, then the host twice.
	textForgetUnread = "Perhatian: MySQL server ini tidak bisa dibaca (%v), jadi tidak diperiksa apakah %s masih " +
		"tersambung ke server ini. Perintah tetap diteruskan. Pastikan %s tidak menerima tulisan aplikasi."
)

// forgetReadWait bounds forget-replica's look at MySQL: a server that does
// not answer must not take the exit away.
var forgetReadWait = 10 * time.Second

// replicaConnectedNow asks the MySQL of the agent in dir whether host reads
// its binary log now.
func replicaConnectedNow(dir, host string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), forgetReadWait)
	defer cancel()
	h, err := cliMySQLHost(dir)
	if err != nil {
		return false, err
	}
	return mysql.ReplicaConnected(ctx, h, host)
}

// parseForgetReplicaArgs parses "<host> [--dir DIR] [--ya]", the flags
// before or after the host.
func parseForgetReplicaArgs(args []string, stderr io.Writer) (dir, host string, yes, ok bool) {
	fs := newFlagSet("agent forget-replica", stderr)
	d := fs.String("dir", config.DefaultDir, "direktori konfigurasi agent")
	y := fs.Bool("ya", false, "tanpa pertanyaan")
	if err := fs.Parse(args); err != nil {
		return "", "", false, false
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return "", "", false, false
	}
	host = fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil {
		return "", "", false, false
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", "", false, false
	}
	return *d, host, *y, true
}

// mainForgetReplica is "agent forget-replica HOST": host leaves the
// replicas-seen file and the readable replicas of the standing promote
// lock, whose guard then no longer waits for it. A host that reads this
// server's binary log now is forgotten only after "ya" or --ya; with MySQL
// unreadable the command says so and goes on. It is local only: the panel
// has no command for it.
func mainForgetReplica(args []string, in io.Reader, stdout, stderr io.Writer) int {
	dir, host, yes, ok := parseForgetReplicaArgs(args, stderr)
	if !ok {
		return 2
	}
	// Its texts carry names and errors from outside.
	stdout, stderr = terminalWriter{stdout}, terminalWriter{stderr}
	// host:port as an alert names it: the host is what is recorded.
	if h, _, err := net.SplitHostPort(host); err == nil && h != "" {
		host = h
	}
	connected, err := replicaConnectedNow(dir, host)
	var names *mysql.LookupError
	ask := ""
	switch {
	case errors.As(err, &names) && yes:
		fmt.Fprintf(stderr, textForgetNamesYa+"\n", host, names.Err)
	case names != nil:
		ask = fmt.Sprintf(textForgetNamesAsk, host, names.Err, strings.Join(names.Shown, ", "))
	case err != nil:
		fmt.Fprintf(stderr, textForgetUnread+"\n", err, host, host)
	case connected && yes:
		fmt.Fprintf(stderr, textForgetConnectedYa+"\n", host)
	case connected:
		ask = fmt.Sprintf(textForgetConnectedAsk, host)
	}
	if ask != "" {
		fmt.Fprint(stdout, ask)
		answer, err := newPromptReader(in).line()
		if err != nil {
			fmt.Fprintln(stdout)
		}
		if err != nil || strings.TrimSpace(answer) != "ya" {
			fmt.Fprintln(stdout, textForgetCancelled)
			return 1
		}
	}
	p, _ := mysql.LoadPins(dir) // the lock does not depend on the role or source pins
	n, err := p.ForgetLockHost(host)
	if err != nil {
		fmt.Fprintf(stderr, "kunci promosi tidak bisa diubah: %v\n", err)
		return 1
	}
	seen, err := mysql.ForgetReplica(cliSeenPath, host)
	if err != nil {
		fmt.Fprintf(stderr, "daftar replika tidak bisa diubah (%d entri kunci promosi sudah dihapus): %v\n", n, err)
		return 1
	}
	if !seen && n == 0 {
		fmt.Fprintf(stderr, "%s tidak ada di daftar replika\n", host)
		return 1
	}
	fmt.Fprintf(stdout, "replika %s dihapus dari daftar replika (%d entri kunci promosi ikut dihapus)\n", host, n)
	// What it bypasses (SA-11).
	fmt.Fprintf(stdout, "Penjaga kunci promosi tidak lagi menunggu %s terbaca: bila replika itu sudah menjadi master, "+
		"master ini bisa terbuka dalam beberapa menit dan ada dua master yang bisa ditulis.\n", host)
	return 0
}

// mainForgetReplicaPort is "agent forget-replica-port {PORT|semua}": the
// port leaves the replica-ports file; "semua" drops the ports proved
// unused and removes the full mark (SA-4), which lets planned promotions
// lock again. The ports of the replicas connected now are recorded again
// by the agent within seconds. It is local only: the panel has no command
// for it.
func mainForgetReplicaPort(args []string, stdout, stderr io.Writer) int {
	_, arg, ok := parsePinArgs("agent forget-replica-port", args, stderr)
	if !ok {
		return 2
	}
	port := 0
	if arg != "semua" {
		n, err := strconv.Atoi(arg)
		if err != nil || n < 1 || n > 65535 {
			fmt.Fprintf(stderr, "%q bukan port (1-65535) atau semua\n", arg)
			return 2
		}
		port = n
	}
	if port == 0 {
		return forgetAllReplicaPorts(stdout, stderr)
	}
	changed, err := mysql.ForgetReplicaPort(cliSeenPortsPath, port)
	if err != nil {
		fmt.Fprintf(stderr, "daftar port replika tidak bisa diubah: %v\n", err)
		return 1
	}
	if !changed {
		fmt.Fprintf(stderr, "port %d tidak ada di daftar port replika\n", port)
		return 1
	}
	fmt.Fprintf(stdout, "port %d dihapus dari daftar port replika; bila replika di port itu sekarang tidak tersambung "+
		"ke master ini, port itu tidak masuk daftar lagi dengan sendirinya dan replika itu tidak dibaca sebelum master "+
		"dibuka pada promosi terencana berikutnya; port replika yang masih tersambung masuk daftar lagi\n", port)
	full, err := mysql.ReplicaPortsFull(cliSeenPortsPath)
	if err != nil {
		fmt.Fprintf(stderr, "daftar port replika tidak terbaca sesudah diubah: %v\n", err)
		return 1
	}
	if full {
		fmt.Fprintln(stdout, textPortsMarkStays)
	}
	return 0
}

// The lines of "forget-replica-port semua" (R-119).
const (
	// textPortKeptLine is P860.
	textPortKeptLine = "port %d: dipertahankan; %s. Bila Anda tahu port itu sudah tidak dipakai: sudo dbpanel agent forget-replica-port %d\n"
	// textPortDroppedLine is P861.
	textPortDroppedLine = "port %d: dihapus; %s\n"
	// textPortsFullCleared is P870.
	textPortsFullCleared = "tanda daftar port penuh dihapus. Port yang tadinya tidak muat di daftar tidak diperiksa perintah ini: " +
		"replika di port seperti itu baru masuk daftar bila tersambung ke master ini."
	// textPortsDroppedCaution is P871.
	textPortsDroppedCaution = "Port yang dihapus tidak masuk daftar lagi dengan sendirinya selama replikanya tidak tersambung ke master ini; port replika " +
		"yang masih tersambung masuk daftar lagi dalam beberapa detik. Perhatian: port dihapus bila setiap host menolaknya dan " +
		"menjawab sebagai MySQL di port lain. Bila sebuah host menjalankan dua MySQL dan yang di port itu sedang mati, atau " +
		"firewall menolak hanya port itu, replika itu tidak dibaca sebelum master dibuka: sambungkan lagi replika seperti itu " +
		"sebelum promosi terencana berikutnya."
	// textPortsStillFull is P872.
	textPortsStillFull = "daftar masih berisi %d port (paling banyak %d): bila replika di port lain tersambung, daftar akan ditandai " +
		"penuh lagi. " + textPortsFullAgain + "\n"
	// textPortsFullAgain is P880.
	textPortsFullAgain = "Bila daftarnya penuh lagi: pilih port yang boleh dibuang; bila port itu dipakai replika yang masih tersambung, lepas dulu replika itu (Lepas replika di panel; untuk replika di luar panel, hentikan replikasinya di server itu), karena port replika yang tersambung masuk daftar lagi; hapus port itu dengan sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua (menghapus satu port saja tidak menghapus tanda penuh)."
	// textPortsMarkStays is P881.
	textPortsMarkStays = "tanda daftar port penuh masih ada, jadi promote terencana masih ditolak. Hapus tanda itu dengan: " +
		"sudo dbpanel agent forget-replica-port semua"
	// textPortsNoneDropped is P873.
	textPortsNoneDropped = "tidak ada port yang dihapus"
)

// forgetAllReplicaPorts is "forget-replica-port semua": it names the file
// and says for each port whether it went or stayed, and why (R-119).
func forgetAllReplicaPorts(stdout, stderr io.Writer) int {
	f, err := mysql.ForgetUnusedReplicaPorts(context.Background(), cliSeenPath, cliSeenPortsPath)
	if err != nil {
		fmt.Fprintf(stderr, "daftar port replika tidak bisa diubah: %v\n", err)
		return 1
	}
	if len(f.Checks) == 0 && !f.Full {
		fmt.Fprintf(stderr, "daftar port replika sudah kosong (%s); tidak ada yang dihapus\n", cliSeenPortsPath)
		return 1
	}
	fmt.Fprintf(stdout, "daftar port replika: %s\n", cliSeenPortsPath)
	if len(f.Checks) == 0 {
		// Only the full mark: no port was lost.
		fmt.Fprintln(stdout, "tidak ada port di daftar; hanya tanda daftar port penuh yang dihapus")
		return 0
	}
	dropped := false
	for _, c := range f.Checks {
		if c.Dropped {
			dropped = true
			fmt.Fprintf(stdout, textPortDroppedLine, c.Port, c.Why)
		} else {
			fmt.Fprintf(stdout, textPortKeptLine, c.Port, c.Why, c.Port)
		}
	}
	if !dropped {
		fmt.Fprintln(stdout, textPortsNoneDropped)
	}
	if f.Full {
		fmt.Fprintln(stdout, textPortsFullCleared)
	}
	if f.Left >= mysql.MaxReplicaPorts {
		fmt.Fprintf(stdout, textPortsStillFull, f.Left, mysql.MaxReplicaPorts)
	}
	if dropped {
		fmt.Fprintln(stdout, textPortsDroppedCaution)
	}
	return 0
}

// exitPairRateLimited is the exit status of "agent pair" when the panel
// answered 429 (ErrPanelRateLimited): the install script tells it from
// other failures, whose advice names the token and the panel address.
const exitPairRateLimited = 3

// exitPairSpent is the exit status of "agent pair" for a failure after the
// panel answered 200 (PairSpentError, ErrBadAgentAddr): the agent's text
// says the token may be spent and names the exit, and the install script
// adds no line telling to check the token and run it again.
const exitPairSpent = 4

// pairFailed reports a failed "agent pair" and returns its exit status: a
// rate-limited request is P64 alone with exitPairRateLimited; a failure
// after the panel answered is its cause (bounded) with P356 or P357 and
// P358, or P346, with exitPairSpent; anything else "pemasangan gagal:
// <err>" with 1.
func pairFailed(err error, stderr io.Writer) int {
	var spent *PairSpentError
	switch {
	case errors.Is(err, ErrPanelRateLimited):
		fmt.Fprintln(stderr, textPanelRateLimited)
		return exitPairRateLimited
	case errors.As(err, &spent):
		fmt.Fprintf(stderr, "pemasangan gagal: %s. %s %s\n", panelText(spent.Cause.Error(), maxPairErr), spent.tokenText(), textPairSpentRemote)
		return exitPairSpent
	case errors.Is(err, ErrBadAgentAddr):
		fmt.Fprintf(stderr, "pemasangan gagal: %s\n", err)
		return exitPairSpent
	}
	fmt.Fprintf(stderr, "pemasangan gagal: %s\n", panelText(err.Error(), maxPairErr))
	return 1
}

// badAddrLocal prints P346 for a pairing from a local-pair-token file and
// returns 1. Only the panel writes that file, for its own server, so the
// exit named is the panel host's (install.sh run again), not the server
// page's action.
func badAddrLocal(stderr io.Writer) int {
	fmt.Fprintf(stderr, "pemasangan gagal: %s %s\n", textBadAddrBase, textBadAddrLocal)
	return 1
}

// localPairFailed reports a failed pairing from the panel host's
// local-pair-token file (mainRun, "agent pair --token-file") when it has a
// text of its own there and returns 1 with ok true: P346, a failure after
// the panel answered (its cause, P356 or P357, then the local exit), and,
// with refused, the panel's refusal of the token (P359). The exit named is
// install.sh run again: the server page's actions are not the panel host's.
func localPairFailed(err error, refused bool, stderr io.Writer) (code int, ok bool) {
	var spent *PairSpentError
	switch {
	case errors.Is(err, ErrBadAgentAddr):
		return badAddrLocal(stderr), true
	case errors.As(err, &spent):
		fmt.Fprintf(stderr, "pemasangan gagal: %s. %s %s\n", panelText(spent.Cause.Error(), maxPairErr), spent.tokenText(), spent.localExit())
		return 1, true
	case refused && errors.Is(err, errTokenRefused):
		fmt.Fprintf(stderr, "pemasangan gagal: %s. %s\n", errTokenRefused, textTokenRefusedLocal)
		return 1, true
	}
	return 0, false
}

func mainPair(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("agent pair", stderr)
	panelURL := fs.String("panel", "", "alamat panel, mis. https://192.168.1.10:8080")
	tokenFlag := fs.String("token", "", "token pemasangan (usang: terlihat di daftar proses; pakai "+tokenEnv+")")
	tokenStdin := fs.Bool("token-stdin", false, "baca token pemasangan dari baris pertama stdin")
	tokenFile := fs.String("token-file", "", "baca token dan pin sertifikat panel dari berkas ini (baris 1 dan 2); dihapus setelah berhasil")
	caPin := fs.String("ca-sha256", "", "sha256 sertifikat CA panel (64 digit heksadesimal, dari perintah pairing di panel)")
	skipPin := fs.Bool("insecure-skip-ca-pin", false, "terima CA apa pun dari jawaban pairing (tidak aman)")
	agentAddr := fs.String("agent-addr", "", "HOST:PORT listener agent di panel (menimpa jawaban pairing)")
	webPin := fs.String("web-pin", "", "pin kunci sertifikat HTTPS panel (sha256//..., dari perintah pasang; atau "+webPinEnv+")")
	dir := fs.String("dir", config.DefaultDir, "direktori konfigurasi agent")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	webPinFlag := *webPin
	if *webPin == "" {
		*webPin = strings.TrimSpace(getenv(webPinEnv))
	}
	if *webPin != "" && !validSPKIPin(*webPin) {
		fmt.Fprintln(stderr, "--web-pin harus berbentuk sha256//<base64 dari 32 byte>")
		return 2
	}
	if *panelURL == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "--panel wajib diisi")
		fs.Usage()
		return 2
	}
	if *tokenFile != "" {
		return mainPairTokenFile(*panelURL, *tokenFile, *tokenFlag != "" || *tokenStdin || webPinFlag != "", *agentAddr, *dir, stdout, stderr)
	}
	// The pairing answer may come over plain HTTP or an unverified TLS link; without a pin an on-path
	// attacker could hand the agent its own CA and impersonate the panel.
	switch {
	case *caPin != "" && !validSHA256Hex(*caPin):
		fmt.Fprintln(stderr, "--ca-sha256 harus 64 digit heksadesimal")
		return 2
	case *caPin == "" && !*skipPin:
		fmt.Fprintln(stderr, "--ca-sha256 wajib (lihat perintah pairing di panel)")
		fs.Usage()
		return 2
	case *caPin == "":
		fmt.Fprintln(stderr, "Peringatan: verifikasi CA panel dimatikan")
	}
	if *agentAddr != "" {
		if host, port, err := net.SplitHostPort(*agentAddr); err != nil || host == "" || port == "" {
			fmt.Fprintln(stderr, "--agent-addr harus berbentuk HOST:PORT")
			return 2
		}
	}
	token, err := pairToken(*tokenFlag, *tokenStdin, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		fs.Usage()
		return 2
	}
	// The panel keeps its CA in the same default directory; pairing here
	// would mix the agent's files into the panel's config.
	if _, err := os.Stat(filepath.Join(*dir, "ca.key")); err == nil {
		fmt.Fprintln(stderr, panelDirMessage)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := Pair(ctx, *panelURL, token, *dir, nil, PairOptions{CASHA256: *caPin, AgentAddr: *agentAddr, WebPin: *webPin})
	if err != nil {
		return pairFailed(err, stderr)
	}
	fmt.Fprintf(stdout, "Agent terpasang sebagai server #%d (panel %s). Jalankan: dbpanel agent --dir %s\n",
		cfg.ServerID, cfg.PanelAddr, *dir)
	return 0
}

// panelDirMessage refuses pairing into a directory holding the panel's CA.
var panelDirMessage = "Direktori ini milik panel (ada ca.key). Pasang agent di direktorinya sendiri (" +
	config.DefaultDir + "); di host panel, install.sh sudah memasangkannya."

// mainPairTokenFile is "agent pair --token-file": the token and the panel's
// web pin come from the file (the panel host's local-pair-token), which is
// deleted once the agent is paired. The pin authenticates the panel, so no
// --ca-sha256 is needed.
// textTokenFileRefused is P381 (replaces P374): "pair --token-file"'s exit
// for a token the panel refused (403). The panel refuses the panel host's
// token from an address other than loopback without spending it
// (refuseLocal on the peek), so both cases are named. Arguments: the token
// file, config.DefaultDir.
const textTokenFileRefused = "Token di %s ditolak panel. Bila panel menolaknya hanya karena perintah ini tidak menghubungi panel lewat 127.0.0.1 atau ::1, token itu belum terpakai: jalankan lagi perintah ini di host panel dengan --panel yang menunjuk ke 127.0.0.1 (seperti https://127.0.0.1:8080, alamat yang dipakai agent host panel). Selain itu token itu tidak bisa dipakai lagi; token baru untuk agent host panel hanya dibuat oleh install.sh, yang memasangkan agent di %s: jalankan ulang install.sh di host panel (perintah yang sama dengan bagian Pasang panel di README)."

// textTokenFilePaired is P372 (replaces P363): "agent pair --token-file"
// refused because the agent in dir is paired already (agent.yaml exists),
// in install.sh's directory (config.DefaultDir). The route is install.sh's:
// without its agent.yaml it releases this host's server in the panel
// (reset-local-agent) and hands the new token over. Arguments: dir, the
// agent.yaml path twice.
const textTokenFilePaired = "agent di %s sudah dipasangkan (berkas %s ada); token tidak dikirim ke panel. Untuk memasangkan ulang agent host panel: pindahkan %s ke tempat lain, lalu jalankan ulang install.sh di host panel (perintah yang sama dengan bagian Pasang panel di README)."

// textTokenFilePairedElsewhere is P373: the same refusal in a directory
// install.sh does not pair; there the command itself goes on once
// agent.yaml is moved aside. Arguments: dir, the agent.yaml path,
// config.DefaultDir, dir, the agent.yaml path.
const textTokenFilePairedElsewhere = "agent di %s sudah dipasangkan (berkas %s ada); token tidak dikirim ke panel. install.sh hanya memasangkan agent di %s. Untuk memasangkan ulang agent di %s dengan token ini: pindahkan %s ke tempat lain, lalu jalankan lagi perintah ini."

func mainPairTokenFile(panelURL, path string, otherSource bool, agentAddr, dir string, stdout, stderr io.Writer) int {
	if otherSource {
		fmt.Fprintln(stderr, "--token-file tidak bisa digabung dengan --token, --token-stdin atau --web-pin")
		return 2
	}
	if _, _, err := readTokenFile(path); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if _, err := os.Stat(filepath.Join(dir, "ca.key")); err == nil {
		fmt.Fprintln(stderr, panelDirMessage)
		return 1
	}
	// C13-r4: an agent paired already keeps its pairing; the token is not
	// spent on a pairing install.sh would not finish here (it hands a token
	// over only while agent.yaml is absent).
	yaml := filepath.Join(dir, "agent.yaml")
	if _, err := os.Stat(yaml); err == nil {
		if filepath.Clean(dir) == filepath.Clean(config.DefaultDir) {
			fmt.Fprintf(stderr, textTokenFilePaired+"\n", dir, yaml, yaml)
		} else {
			fmt.Fprintf(stderr, textTokenFilePairedElsewhere+"\n", dir, yaml, config.DefaultDir, dir, yaml)
		}
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := pairFromFile(ctx, panelURL, path, dir, agentAddr)
	// A refused token (403) is P381, not P359: the panel's loopback refusal
	// answers 403 without spending the token, and this command may have
	// reached the panel by another address.
	if code, ok := localPairFailed(err, false, stderr); ok {
		return code
	}
	if errors.Is(err, errTokenRefused) {
		fmt.Fprintf(stderr, "pemasangan gagal: %s. "+textTokenFileRefused+"\n", errTokenRefused, path, config.DefaultDir)
		return 1
	}
	if err != nil {
		return pairFailed(err, stderr)
	}
	fmt.Fprintf(stdout, "Agent terpasang sebagai server #%d (panel %s). Jalankan: dbpanel agent --dir %s\n",
		cfg.ServerID, cfg.PanelAddr, dir)
	return 0
}

// validSPKIPin reports whether s is an SPKI pin in curl --pinnedpubkey form:
// "sha256//" and the standard base64 of a sha256.
func validSPKIPin(s string) bool {
	b64, ok := strings.CutPrefix(s, "sha256//")
	if !ok {
		return false
	}
	b, err := base64.StdEncoding.DecodeString(b64)
	return err == nil && len(b) == 32
}

// validSHA256Hex reports whether s is a sha256 in hex (either case).
func validSHA256Hex(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32
}

// pairToken picks the pairing token: from stdin with --token-stdin, else
// from --token (with a warning: argv is visible to every local user), else
// from DBPANEL_TOKEN.
func pairToken(flagValue string, fromStdin bool, stderr io.Writer) (string, error) {
	switch {
	case fromStdin && flagValue != "":
		return "", errors.New("pilih salah satu: --token-stdin atau --token")
	case fromStdin:
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("baca token dari stdin: %w", err)
		}
		if t := strings.TrimSpace(line); t != "" {
			return t, nil
		}
		return "", errors.New("token kosong di stdin")
	case flagValue != "":
		fmt.Fprintln(stderr, "Peringatan: --token terlihat di daftar proses; gunakan "+tokenEnv)
		return flagValue, nil
	}
	if t := strings.TrimSpace(getenv(tokenEnv)); t != "" {
		return t, nil
	}
	return "", errors.New("token pemasangan wajib diisi lewat " + tokenEnv + " atau --token-stdin")
}
