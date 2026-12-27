package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strings"
)

// MySQL's two read-only flags, measured on mysqld 8.0
// (readonly_mix_test.go): only both ON refuses every account; read_only ON
// with super_read_only OFF refuses ordinary accounts and lets SUPER or
// CONNECTION_ADMIN ones write; read_only OFF lets every account write,
// whatever super_read_only says (that mix only a restart produces). Every
// decision of the agent about whether a server takes writes, its own or
// another's, uses these two; read_only ON with super_read_only OFF is
// neither, and each place says what it does there.

// NoWrites: MySQL refuses writes from every account (both flags ON).
func NoWrites(readOnly, superReadOnly bool) bool { return readOnly && superReadOnly }

// AppsWrite: ordinary accounts can write (read_only OFF, whatever
// super_read_only says).
func AppsWrite(readOnly bool) bool { return !readOnly }

// writableFlags names, in a refusal, the flags of a server that is not
// NoWrites: "super_read_only=OFF" as before, or both for the mix, whose
// super_read_only is ON.
func writableFlags(st PeerState) string {
	if AppsWrite(st.ReadOnly) && st.SuperReadOnly {
		return "read_only=OFF, super_read_only=ON"
	}
	return "super_read_only=OFF"
}

// appsOnlyLocked describes read_only ON with super_read_only OFF in a
// refusal or a kept lock's reason: what was read and who can write.
const appsOnlyLocked = "terkunci untuk aplikasi saja (read_only=ON, super_read_only=OFF): aplikasi biasa tidak bisa menulis ke sana, " +
	"tetapi akun dengan hak SUPER atau CONNECTION_ADMIN bisa"

// relockThere is the way out named for a server read appsOnlyLocked: lock
// it fully with the panel's "Kunci kembali" on its replica page
// (mysql.setReadOnly on: both flags ON and stored), after a load running
// there has ended.
const relockThere = `kunci penuh server itu dulu dengan tombol "Kunci kembali" di halaman replikanya ` +
	`(bila server itu sedang memuat data, tunggu sampai selesai)`

// listHosts joins hosts for a text, at most n of them.
func listHosts(hosts []string, n int) string {
	if len(hosts) <= n {
		return strings.Join(hosts, ", ")
	}
	return strings.Join(hosts[:n], ", ") + fmt.Sprintf(", dan %d lainnya", len(hosts)-n)
}

// ListLockHosts joins the replicas a promote lock records for a text of the
// root commands, as many as a kept lock's reason names.
func ListLockHosts(hosts []string) string { return listHosts(hosts, maxReasonHosts) }

// ownWrites is what this server (db) executed that set, another server's
// gtid_executed, lacks: GTID_SUBTRACT on this server's MySQL, as caughtUp
// and repoint compare sets. Non-empty means this server took writes of its
// own (or holds transactions of a third server) the other has not.
func ownWrites(ctx context.Context, db *sql.DB, set string) (string, error) {
	var own string
	if err := db.QueryRowContext(ctx, "SELECT GTID_SUBTRACT(@@global.gtid_executed, ?)", set).Scan(&own); err != nil {
		return "", fmt.Errorf("bandingkan set GTID: %w", err)
	}
	return strings.ReplaceAll(own, "\n", ""), nil
}

// peerOwnWrites is what set, another server's gtid_executed, holds that
// this server (db) lacks, computed on this server's MySQL.
func peerOwnWrites(ctx context.Context, db *sql.DB, set string) (string, error) {
	var own string
	if err := db.QueryRowContext(ctx, "SELECT GTID_SUBTRACT(?, @@global.gtid_executed)", set).Scan(&own); err != nil {
		return "", fmt.Errorf("bandingkan set GTID: %w", err)
	}
	return strings.ReplaceAll(own, "\n", ""), nil
}

// maxGTIDText bounds a GTID set quoted in a text.
const maxGTIDText = 200

// textNothingByHand ends every text about two servers that may hold
// different writes.
const textNothingByHand = "Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan; " +
	"hubungi administrator MySQL untuk mencocokkan data kedua server"

// divergedText says that this server and the old master may hold
// different writes: head says why (ownWritesHead, ownSetUnreadHead,
// compareFailedHead); done says what the agent did (or did not do).
func divergedText(head, done string) string {
	return head + ": kedua server bisa berisi tulisan yang berbeda. " + done + " " + textNothingByHand
}

// ownWritesHead is divergedText's head when this server holds own,
// transactions the old master key lacks; oldMayWrite adds that the old
// master may still take writes.
func ownWritesHead(key, own string, oldMayWrite bool) string {
	head := fmt.Sprintf("server ini memuat transaksi yang tidak ada di master lama %s (%s)", key, cutText(own, maxGTIDText))
	if oldMayWrite {
		head += ", dan master lama itu mungkin masih menerima tulis"
	}
	return head
}

// ownSetUnreadHead (P54, not in the spec) is divergedText's head when this server's own
// gtid_executed could not be read (cause); the old master key may or may
// not have been read.
func ownSetUnreadHead(key, cause string) string {
	return fmt.Sprintf("gtid_executed server ini tidak bisa dibaca (%s), jadi tidak bisa dipastikan apakah server ini memuat "+
		"tulisan yang tidak ada di master lama %s", cutText(cause, maxPeerErr), key)
}

// compareFailedHead (P99, not in the spec) is divergedText's head when the
// old master key was read but its gtid_executed could not be compared
// with this server's (cause): the comparison runs on this server's MySQL.
func compareFailedHead(key, cause string) string {
	return fmt.Sprintf("gtid_executed master lama %s terbaca, tetapi tidak bisa dibandingkan dengan gtid_executed server ini "+
		"(%s), jadi tidak bisa dipastikan apakah server ini memuat tulisan yang tidak ada di master lama itu", key,
		cutText(cause, maxPeerErr))
}

// A candidate that holds transactions this master lacks keeps this master
// locked: the guard keeps the lock past its deadline (keptOwnText) and
// mysql.unlockPromote is refused (unlockOwnText). Neither text names a
// panel button: the panel sends the unlock only for a planned promote that
// was not sent (or was proven over), and it refuses the retry of such a
// job while its lock stands. What opens this master is the root command,
// once someone has made sure of the two things the text names. The guard's
// report can also appear while a promote still waits for its answer, so it
// points at that job's own instructions first.

// textOwnAdmin ends both texts: the exit that works.
const textOwnAdmin = "Hubungi administrator MySQL. Administrator membuka master ini dengan menjalankan sudo dbpanel agent " +
	"unlock-master di server master ini, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan kandidat itu " +
	"bukan master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri"

// candidateOwnHead says that the candidate key, read at readAt, holds own,
// transactions this master lacks, and what that does to this master's
// lock (what: "tidak dibuka", "dipertahankan").
func candidateOwnHead(key, readAt, own, what string) string {
	return fmt.Sprintf("kandidat %s (dibaca di %s) memuat transaksi yang tidak ada di master ini (%s), jadi kunci master ini %s: "+
		"bila dibuka, kedua server bisa berisi data yang berbeda. ", key, readAt, cutText(own, maxGTIDText), what)
}

// unlockOwnText is mysql.unlockPromote's refusal for such a candidate.
func unlockOwnText(key, readAt, own string) string {
	return candidateOwnHead(key, readAt, own, "tidak dibuka") + textOwnAdmin
}

// keptOwnText is the guard's reason for keeping the lock for such a
// candidate.
func keptOwnText(key, readAt, own string) string {
	return candidateOwnHead(key, readAt, own, "dipertahankan") + "Bila halaman Pekerjaan menampilkan promote ke kandidat itu " +
		"yang masih menunggu jawaban, ikuti petunjuk pada pekerjaan itu dulu. " + textOwnAdmin
}

// candidateSetUnknown reports whether the candidate's gtid_executed, as
// read, says nothing of its transactions (Task 20a M5): empty, or holding
// no GTID (or not a GTID set at all). A replica of this master holds this
// master's transactions, so such a read is not "nothing of its own": a
// comparison against it would find nothing own whatever the candidate
// took (GTIDs off, a set reset), and the lock is kept as for one that
// holds own transactions.
func candidateSetUnknown(set string) bool {
	n, err := gtidCount(set)
	return err != nil || n == 0
}

// candidateSetUnknownText (P91, not in the spec) is the guard's reason
// (what "dipertahankan", with the pending job's sentence) and
// mysql.unlockPromote's refusal (what "tidak dibuka") for a candidate key,
// read at readAt, whose set says nothing (candidateSetUnknown). It names
// the exit that works there, the root command, as textOwnAdmin does: the
// unlock is refused the same way, and the guard keeps the lock while the
// set reads so.
func candidateSetUnknownText(key, readAt, what string) string {
	s := fmt.Sprintf("gtid_executed kandidat %s (dibaca di %s) kosong atau tidak memuat GTID, jadi tidak bisa dipastikan bahwa "+
		"kandidat itu tidak memuat transaksi yang tidak ada di master ini; kunci master ini %s. ", key, readAt, what)
	if what == "dipertahankan" {
		s += "Bila halaman Pekerjaan menampilkan promote ke kandidat itu yang masih menunggu jawaban, ikuti petunjuk pada " +
			"pekerjaan itu dulu. "
	}
	return s + "Hubungi administrator MySQL. Administrator membuka master ini dengan menjalankan sudo dbpanel agent " +
		"unlock-master di server master ini, hanya sesudah memastikan kandidat itu tidak memuat transaksi yang tidak ada di " +
		"master ini dan kandidat itu bukan master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri"
}

// forgetCommands is "sudo dbpanel agent forget-replica <host>" for each of
// hosts (host:port; at most n named), joined for a text.
func forgetCommands(hosts []string, n int) string {
	var cmds []string
	for i, e := range hosts {
		if i == n {
			break
		}
		h, _, err := net.SplitHostPort(e)
		if err != nil {
			h = e
		}
		cmds = append(cmds, "sudo dbpanel agent forget-replica "+h)
	}
	return strings.Join(cmds, ", lalu ")
}
