package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Texts of unlock-master where another program answers MySQL's stored
// address (P491, P492) and the command goes through the server's socket.
const (
	// textUnlockSocketUsed is P504: the socket, the account.
	textUnlockSocketUsed = "Port MySQL yang tersimpan dijawab program yang bukan MySQL atau yang pemiliknya tidak bisa dipastikan, jadi perintah ini masuk ke MySQL " +
		"lewat soket %s sebagai %s. Bila di panel agent server ini tetap tidak masuk ke MySQL, pakai Hubungkan MySQL di halaman server ini: " +
		"kosongkan Host dan Port; bila itu gagal, isi keduanya dengan alamat dan port mysqld (bukan port 33060) di sudo ss -ltnp."
	unlockSocketNot = "Server ini belum dibuka: port MySQL yang tersimpan dijawab program yang bukan MySQL atau yang pemiliknya tidak bisa dipastikan, dan "
	// textUnlockSocketYa is P505: the socket, MySQL's refusal.
	textUnlockSocketYa = unlockSocketNot + "MySQL di soket %s menolak akun agent dan root tanpa kata sandi (%v). Jalankan perintah ini tanpa --ya: " +
		"sudo dbpanel agent unlock-master, lalu ketik kata sandi root MySQL saat diminta."
	// textUnlockSocketDenied is P506: the socket, MySQL's refusal.
	textUnlockSocketDenied = unlockSocketNot + "MySQL di soket %s menolak kata sandi root MySQL itu (%v). Siapkan kata sandi root MySQL yang benar, " +
		"lalu jalankan lagi: sudo dbpanel agent unlock-master"
	// textUnlockSocketDown is P507: the socket, the error.
	textUnlockSocketDown = unlockSocketNot + "MySQL tidak bisa dihubungi lewat soket %s (%v). Pastikan MySQL menyala; bila MySQL tidak mau menyala karena " +
		"portnya dipakai, hentikan dulu program yang memakainya (lihat dengan sudo ss -ltnp). Lalu jalankan lagi: sudo dbpanel agent unlock-master"
	// textUnlockSocketForeign is P508: the socket, why its owner is not
	// trusted.
	textUnlockSocketForeign = unlockSocketNot + "soket %s tidak bisa dipercaya sebagai soket MySQL (%v), jadi tidak ada kata sandi yang dikirim. " +
		"Lihat program itu dengan sudo ss -xlp, hentikan, nyalakan MySQL, lalu jalankan lagi: sudo dbpanel agent unlock-master"
)

// unlockSocketHost is mysql.SocketHost; tests replace it.
var unlockSocketHost = mysql.SocketHost

// unlockReachMySQL finds unlock-master a way into MySQL before anything
// else: while checkListener refuses the stored address, over the server's
// socket, as the stored account, as root without a password, and as root
// with the password typed at the terminal (never asked with --ya). A login
// that works serves the whole command until restore; ok false: said, and
// the command ends. Any other state of MySQL is left to the command. It
// runs before the first flock, since it may ask, and changes nothing.
func unlockReachMySQL(dir string, yes bool, in io.Reader, rd *bufio.Reader, stdout, stderr io.Writer) (restore func(), ok bool) {
	restore = func() {}
	try := func(h mysql.Host) error {
		ctx, cancel := context.WithTimeout(context.Background(), cliDBTimeout)
		defer cancel()
		db, err := h.Open(ctx)
		if err == nil {
			db.Close()
		}
		return err
	}
	h, err := cliMySQLHost(dir)
	if err != nil || !mysql.ListenerRefused(try(h)) {
		return restore, true
	}
	var found mysql.Host
	// login keeps the host that logged in; a nil error with none found is a
	// Host that has no such login.
	login := func(root bool, password string) error {
		s, have, err := unlockSocketHost(h, root, password)
		if err != nil || !have {
			return err
		}
		if err := try(s); err != nil {
			return err
		}
		found = s
		return nil
	}
	socket, who, typed := h.Layout().Socket, "akun agent", false
	err = login(false, "")
	if found == nil && (err == nil || mysql.LoginRefused(err)) {
		who = "root MySQL"
		err = login(true, "")
	}
	if found == nil && mysql.LoginRefused(err) && !yes {
		fmt.Fprint(stdout, textRootPassword)
		pw, rerr := (&promptReader{in: in, r: rd}).secret()
		fmt.Fprintln(stdout)
		if typed = true; rerr == nil {
			err = login(true, pw)
		}
	}
	if found != nil {
		old := cliMySQLHost
		cliMySQLHost = func(string) (mysql.Host, error) { return found, nil }
		fmt.Fprintf(stdout, textUnlockSocketUsed+"\n", socket, who)
		return func() { cliMySQLHost = old }, true
	}
	text := textUnlockSocketDown
	_, foreign := errors.AsType[*mysql.SocketOwnerError](err)
	switch {
	case err == nil: // no way over the socket is known: the command says so
		return restore, true
	case foreign:
		text = textUnlockSocketForeign
	case mysql.LoginRefused(err) && typed:
		text = textUnlockSocketDenied
	case mysql.LoginRefused(err):
		text = textUnlockSocketYa
	}
	fmt.Fprintf(stderr, text+"\n", socket, err)
	return restore, false
}
