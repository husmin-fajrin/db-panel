package mysql

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The reasons of checkServiceUnit: a systemd service that may start mysqld
// without reading the start lock, or one the agent cannot read.

// textStartUnitUnread is P884: the unit and the cause.
const textStartUnitUnread = "cara systemd menyalakan %s tidak bisa diperiksa (%s), jadi belum pasti MySQL membaca kunci start saat menyala; " +
	"minta administrator server memeriksa `systemctl show %[1]s`"

// textStartUnitAltered is P885: the unit, what was found and the way out.
const textStartUnitAltered = "layanan %s %s, jadi belum pasti MySQL membaca kunci start saat menyala. %s"

// textStartUnitExitUnit is P886.
const textStartUnitExitUnit = "Kembalikan unit atau drop-in itu (lihat `systemctl cat %s`), lalu jalankan `sudo systemctl daemon-reload`"

// textStartUnitExitManager is P887: the variable.
const textStartUnitExitManager = "Jalankan `sudo systemctl unset-environment %s`"

// textStartUnitStale is P888: the unit.
const textStartUnitStale = "unit %s sudah berubah di disk tetapi belum dimuat systemd, jadi belum pasti MySQL membaca kunci start saat menyala. " +
	"Jalankan `sudo systemctl daemon-reload`"

// textStartUnitExitFile is P889: the variable and the environment file.
const textStartUnitExitFile = "Hapus setelan %s dari %s"

// textStartUnitUser is P890: the unit's User= and mysqld's user.
const textStartUnitUser = "memakai User=%s, bukan %s"

// textStartUnitOption is P891: the option.
const textStartUnitOption = "memberi mysqld opsi %s"

// textStartUnitProgram is P892: the unit's program and mysqld's path.
const textStartUnitProgram = "menjalankan %s, bukan mysqld %s"

// textStartUnitNoExec is P893.
const textStartUnitNoExec = "tidak punya tepat satu ExecStart"

// textStartUnitEnv is P894: the variable.
const textStartUnitEnv = "menyetel %s di lingkungannya"

// textStartUnitRoot is P895: the setting and its value.
const textStartUnitRoot = "memakai %s=%s"

// hiddenFromAgent are the places the agent's own unit hides from it
// (scripts/systemd/dbpanel-agent.service: ProtectHome=yes, PrivateTmp=yes),
// while systemd reads them for MySQL. TestHiddenFromAgentMatchesUnit keeps
// the two together.
var hiddenFromAgent = append(slices.Clone(protectedHomePrefixes), "/tmp", "/var/tmp")

// textStartUnitHidden is P898, the cause in P884: the file.
const textStartUnitHidden = "%s tidak terlihat oleh agent (ProtectHome/PrivateTmp)"

// unitTimeout bounds the two systemctl questions.
const unitTimeout = 10 * time.Second

// maxEnvFile bounds an EnvironmentFile read.
const maxEnvFile = 64 << 10

// unitVar is a variable the service starts with and where it comes from:
// file is its EnvironmentFile, manager says it is systemd's own.
type unitVar struct {
	value, file string
	manager     bool
}

// unitWord is one argument of ExecStart and, when a variable gave it, that
// variable.
type unitWord struct {
	text, name string
	from       unitVar
}

// checkServiceUnit is why the systemd service may start mysqld without
// reading the start lock at path, "" when it reads it: the loaded unit
// (drop-ins included) runs mysqld itself, as account, with no argument or
// variable that changes which option files or init_file it reads. A
// --defaults-file of the unit's own is judged by what --print-defaults says
// mysqld reads from it. Anything that cannot be read is a reason.
func checkServiceUnit(ctx context.Context, h Host, path, account string) string {
	l := h.Layout()
	unit := l.ServiceName
	ctx, cancel := context.WithTimeout(ctx, unitTimeout)
	defer cancel()
	unread := func(err error) string {
		cause := err.Error()
		room := maxStartLockReason - len(fmt.Sprintf(textStartUnitUnread, unit, ""))
		return fmt.Sprintf(textStartUnitUnread, unit, cutRunes(cause, max(room, 0)))
	}
	ask := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := h.Exec(ctx, nil, &out, "systemctl", args...)
		return out.String(), err
	}
	out, err := ask("show", unit, "--property=LoadState,NeedDaemonReload,User,RootDirectory,RootImage,ExecStart,Environment,EnvironmentFiles")
	if err != nil {
		return unread(err)
	}
	props := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			props[k] = append(props[k], v)
		}
	}
	one := func(k string) string { return strings.Join(props[k], " ") }
	if s := one("LoadState"); s != "loaded" {
		return unread(errors.New("LoadState=" + s))
	}
	if props["User"] == nil || props["ExecStart"] == nil {
		return unread(errors.New("jawaban systemctl show tidak lengkap"))
	}
	switch one("NeedDaemonReload") {
	case "no":
	case "yes":
		return fmt.Sprintf(textStartUnitStale, unit)
	default:
		return unread(errors.New("jawaban systemctl show tidak lengkap"))
	}

	// found is the reason for finding, cut so that the way out stays whole.
	found := func(finding, exit string) string {
		room := maxStartLockReason - len(fmt.Sprintf(textStartUnitAltered, unit, "", exit))
		return fmt.Sprintf(textStartUnitAltered, unit, cutRunes(finding, max(room, 0)), exit)
	}
	unitExit := fmt.Sprintf(textStartUnitExitUnit, unit)
	exitFor := func(name string, v unitVar) string {
		switch {
		case v.manager:
			return fmt.Sprintf(textStartUnitExitManager, name)
		case v.file != "":
			return fmt.Sprintf(textStartUnitExitFile, name, v.file)
		}
		return unitExit
	}
	for _, k := range []string{"RootDirectory", "RootImage"} {
		if v := one(k); v != "" {
			return found(fmt.Sprintf(textStartUnitRoot, k, v), unitExit)
		}
	}
	if len(props["ExecStart"]) != 1 {
		return found(textStartUnitNoExec, unitExit)
	}
	program, argv, ok := parseExecStart(props["ExecStart"][0])
	if !ok {
		return unread(errors.New("ExecStart tidak bisa diurai"))
	}
	if realPath(program) != realPath(l.MysqldPath) {
		return found(fmt.Sprintf(textStartUnitProgram, program, l.MysqldPath), unitExit)
	}
	environ, err := ask("show-environment")
	if err != nil {
		return unread(err)
	}
	vars, err := unitVars(environ, one("Environment"), props["EnvironmentFiles"])
	if err != nil {
		return unread(err)
	}

	words := expandWords(argv, vars)
	if len(words) > 0 && strings.HasPrefix(words[0].text, "--defaults-file=") {
		o, err := printDefaults(ctx, h, nil, l.MysqldPath, []string{words[0].text, "--print-defaults"}, "/nonexistent")
		if err != nil {
			return unread(err)
		}
		if _, reason := judgeInitFiles(o, path); reason != "" {
			return found(fmt.Sprintf(textStartUnitOption, words[0].text), exitFor(words[0].name, words[0].from))
		}
		account, words = o.User, words[1:]
	}
	if u := one("User"); u != "" && !sameAccount(u, account) {
		return found(fmt.Sprintf(textStartUnitUser, u, account), unitExit)
	}
	for _, name := range []string{"MYSQL_HOME", "MYSQL_GROUP_SUFFIX", "HOME"} {
		v, ok := vars[name]
		if !ok || v.value == "" {
			continue
		}
		// systemd's own HOME is replaced by the unit's account's.
		if name == "HOME" && (v.manager || isHomeOf(account, v.value)) {
			continue
		}
		return found(fmt.Sprintf(textStartUnitEnv, name), exitFor(name, v))
	}
	for i, w := range words {
		bad, value := "", ""
		switch {
		case strings.HasPrefix(w.text, "--"):
			name, _ := optionName(w.text)
			switch name {
			case "init_file", "defaults_file", "defaults_extra_file", "no_defaults", "defaults_group_suffix":
				bad = w.text
			case "user":
				_, v, eq := strings.Cut(w.text, "=")
				bad, value = w.text, v
				if !eq && i+1 < len(words) {
					bad, value = w.text+" "+words[i+1].text, words[i+1].text
				}
				if sameAccount(value, account) {
					bad = ""
				}
			}
		case strings.HasPrefix(w.text, "-u"):
			bad, value = w.text, strings.TrimPrefix(w.text[2:], "=")
			if value == "" && i+1 < len(words) {
				bad, value = w.text+" "+words[i+1].text, words[i+1].text
			}
			if sameAccount(value, account) {
				bad = ""
			}
		}
		if bad != "" {
			return found(fmt.Sprintf(textStartUnitOption, bad), exitFor(w.name, w.from))
		}
	}
	return ""
}

// realPath is path with its symlinks followed, or cleaned when it cannot be.
func realPath(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	return filepath.Clean(path)
}

// sameAccount reports whether a (a name or a uid) is the account b.
func sameAccount(a, b string) bool {
	if a == b {
		return true
	}
	u, err := lookupUser(b)
	return err == nil && u.Uid == a
}

// isHomeOf reports whether home is account's home directory.
func isHomeOf(account, home string) bool {
	u, err := lookupUser(account)
	return err == nil && filepath.Clean(u.HomeDir) == filepath.Clean(home)
}

// parseExecStart is the program and the arguments of one ExecStart line of
// systemctl show: "{ path=P ; argv[]=P a b ; ignore_errors=no ; ... }".
func parseExecStart(line string) (program string, args []string, ok bool) {
	rest, ok := strings.CutPrefix(line, "{ path=")
	if !ok {
		return "", nil, false
	}
	program, rest, ok = strings.Cut(rest, " ; argv[]=")
	end := strings.LastIndex(rest, " ; ignore_errors=")
	if !ok || end < 0 {
		return "", nil, false
	}
	f := strings.Fields(rest[:end])
	if len(f) == 0 {
		return "", nil, false
	}
	return program, f[1:], true
}

// unitVars are the variables the service starts with: systemd's own
// (show-environment), then the unit's Environment=, then its
// EnvironmentFiles, each over the one before.
func unitVars(manager, environment string, files []string) (map[string]unitVar, error) {
	vars := map[string]unitVar{}
	for _, line := range strings.Split(manager, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			if q, quoted := strings.CutPrefix(v, "$'"); quoted {
				v = strings.TrimSuffix(q, "'")
			}
			vars[k] = unitVar{value: v, manager: true}
		}
	}
	last := ""
	for _, w := range splitQuoted(environment) {
		if k, v, ok := strings.Cut(w, "="); ok && !strings.HasPrefix(k, "-") {
			vars[k], last = unitVar{value: v}, k
		} else if last != "" {
			// An older systemctl prints a value with spaces unquoted.
			vars[last] = unitVar{value: vars[last].value + " " + w}
		}
	}
	for _, f := range files {
		name, ignore, ok := strings.Cut(f, " (ignore_errors=")
		if !ok || strings.ContainsAny(name, "*?[") {
			return nil, fmt.Errorf("EnvironmentFile %s tidak bisa diurai", f)
		}
		b, err := readEnvFile(name)
		// What the agent's sandbox hides looks absent to it: that is
		// unreadable, never "no file".
		if errors.Is(err, fs.ErrNotExist) && hidden(name) {
			return nil, fmt.Errorf(textStartUnitHidden, name)
		}
		if errors.Is(err, fs.ErrNotExist) && ignore == "yes)" {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] == '#' || line[0] == ';' {
				continue
			}
			if strings.HasSuffix(line, `\`) {
				return nil, fmt.Errorf("baris bersambung di %s", name)
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			if v != "" && (v[0] == '"' || v[0] == '\'') {
				if len(v) < 2 || v[len(v)-1] != v[0] {
					return nil, fmt.Errorf("kutipan tidak ditutup di %s", name)
				}
				v = v[1 : len(v)-1]
			}
			vars[strings.TrimSpace(k)] = unitVar{value: v, file: name}
		}
	}
	return vars, nil
}

// hidden reports whether path, its symlinks followed one by one (the rest
// may not exist), lies at or under a hiddenFromAgent entry. A path that
// cannot be followed counts as hidden.
func hidden(path string) bool {
	path = filepath.Clean(path)
	for range 40 {
		at, rest := "/", strings.TrimPrefix(path, "/")
		followed := false
		for rest != "" && !followed {
			var name string
			name, rest, _ = strings.Cut(rest, "/")
			at = filepath.Join(at, name)
			if slices.Contains(hiddenFromAgent, at) {
				return true
			}
			fi, err := os.Lstat(at)
			if errors.Is(err, fs.ErrNotExist) {
				// Nothing to follow below this: only the names are left.
				return slices.ContainsFunc(hiddenFromAgent, func(p string) bool { return strings.HasPrefix(path, p+"/") })
			}
			if err != nil {
				return true
			}
			if fi.Mode()&fs.ModeSymlink == 0 {
				continue
			}
			to, err := os.Readlink(at)
			if err != nil {
				return true
			}
			if !filepath.IsAbs(to) {
				to = filepath.Join(filepath.Dir(at), to)
			}
			path, followed = filepath.Join(to, rest), true
		}
		if !followed {
			return false
		}
	}
	return true
}

// readEnvFile reads a regular file of at most maxEnvFile bytes.
func readEnvFile(name string) ([]byte, error) {
	fi, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxEnvFile {
		return nil, fmt.Errorf("%s bukan berkas biasa yang bisa dibaca", name)
	}
	return os.ReadFile(name)
}

// splitQuoted splits s at spaces outside quotes, removing the quotes and
// the backslashes.
func splitQuoted(s string) []string {
	var out []string
	var b strings.Builder
	var quote rune
	escaped, has := false, false
	for _, r := range s {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped, has = true, true
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			b.WriteRune(r)
		case r == '"' || r == '\'':
			quote, has = r, true
		case r == ' ' || r == '\t':
			if has {
				out = append(out, b.String())
				b.Reset()
				has = false
			}
		default:
			b.WriteRune(r)
			has = true
		}
	}
	if has {
		out = append(out, b.String())
	}
	return out
}

// expandWords is args as systemd passes them on: a word that is $NAME is
// that variable split at spaces, and ${NAME} inside a word is replaced.
func expandWords(args []string, vars map[string]unitVar) []unitWord {
	var out []unitWord
	for _, a := range args {
		if name, ok := strings.CutPrefix(a, "$"); ok && name != "" && !strings.ContainsAny(name, "{}$") {
			for _, w := range splitQuoted(vars[name].value) {
				out = append(out, unitWord{w, name, vars[name]})
			}
			continue
		}
		w := unitWord{text: a}
		names := make([]string, 0, len(vars))
		for name := range vars {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if ref := "${" + name + "}"; strings.Contains(w.text, ref) {
				w.text = strings.ReplaceAll(w.text, ref, vars[name].value)
				w.name, w.from = name, vars[name]
			}
		}
		// What is left names unset variables.
		for {
			before, rest, ok := strings.Cut(w.text, "${")
			_, after, closed := strings.Cut(rest, "}")
			if !ok || !closed {
				break
			}
			w.text = before + after
		}
		if w.text != "" {
			out = append(out, w)
		}
	}
	return out
}
