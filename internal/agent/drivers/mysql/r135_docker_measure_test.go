package mysql_test

// Measurement U4 of the R-135 design: a MySQL in a Docker container as seen
// from the host, over a published port (with and without docker-proxy) and
// over a socket shared by a bind mount. The containers run this machine's
// own mysqld from bind mounts, so no image is pulled. Docker runs in the
// test's own network and mount namespace, which leaves the host's network
// and /run alone. The results are in
// docs/superpowers/ledgers/2026-12-29-r135-measurements.md.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

const r135DockerChild = "DBPANEL_R135_DOCKER_CHILD"

// r135LoopbackUp brings up lo of a new network namespace.
func r135LoopbackUp(t *testing.T) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	var req struct {
		name  [syscall.IFNAMSIZ]byte
		flags uint16
		_     [22]byte
	}
	copy(req.name[:], "lo")
	req.flags = syscall.IFF_UP
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&req))); errno != 0 {
		t.Fatal(errno)
	}
}

// r135Docker is a dockerd of the test's own.
type r135Docker struct {
	dir  string
	cmd  *exec.Cmd
	done chan struct{}
}

func (d *r135Docker) run(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", append([]string{"-H", "unix://" + d.dir + "/d.sock"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (d *r135Docker) start(t *testing.T, extra ...string) {
	t.Helper()
	args := append([]string{"--data-root", d.dir + "/root", "--exec-root", d.dir + "/exec", "--pidfile", d.dir + "/pid",
		"-H", "unix://" + d.dir + "/d.sock"}, extra...)
	d.cmd = exec.Command("dockerd", args...)
	log, err := os.OpenFile(d.dir+"/log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	d.cmd.Stdout, d.cmd.Stderr = log, log
	if err := d.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	d.done = make(chan struct{})
	go func(cmd *exec.Cmd, done chan struct{}) { cmd.Wait(); close(done) }(d.cmd, d.done)
	for deadline := time.Now().Add(time.Minute); exec.Command("docker", "-H", "unix://"+d.dir+"/d.sock", "version").Run() != nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(d.dir + "/log")
			t.Fatalf("dockerd did not start:\n%s", b)
		}
	}
}

// stop removes every container and ends dockerd (and its containerd).
func (d *r135Docker) stop(t *testing.T) {
	t.Helper()
	if d.cmd == nil {
		return
	}
	if ids := d.run(t, "ps", "-aq"); ids != "" {
		d.run(t, append([]string{"rm", "-f"}, strings.Fields(ids)...)...)
	}
	d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.done:
	case <-time.After(time.Minute):
		d.cmd.Process.Kill()
		<-d.done
		t.Error("dockerd did not stop on SIGTERM")
	}
	d.cmd = nil
}

// container runs inst's mysqld, with inst's config, in a container that
// publishes its port, and waits until it answers on the socket.
func (d *r135Docker) container(t *testing.T, name string, inst *testmysql.Instance) {
	t.Helper()
	exe, err := filepath.EvalSymlinks(inst.Layout().MysqldPath)
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(inst.Port)
	args := []string{"run", "-d", "--name", name, "-p", port + ":" + port,
		"-v", "/usr:/usr:ro", "-v", "/etc/passwd:/etc/passwd:ro", "-v", "/etc/group:/etc/group:ro",
		"-v", "/etc/ld.so.cache:/etc/ld.so.cache:ro", "-v", inst.Dir + ":" + inst.Dir}
	// Another build lives outside /usr: mount its tree.
	if rel, ok := strings.CutPrefix(exe, "/var/tmp/"); ok {
		top, _, _ := strings.Cut(rel, "/")
		args = append(args, "-v", "/var/tmp/"+top+":/var/tmp/"+top+":ro")
	}
	args = append(args, "r135base", exe, "--defaults-file="+inst.ConfigFile)
	d.run(t, args...)
	db := rootDB(t, inst)
	for deadline := time.Now().Add(time.Minute); db.Ping() != nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(inst.ErrorLog)
			t.Fatalf("mysqld in the container did not answer:\n%s\n%s", d.run(t, "logs", name), b)
		}
	}
}

// r135SocketFacts are what the host reads through a socket shared with the
// container, against the service's data directory.
func r135SocketFacts(t *testing.T, how string, inst *testmysql.Instance, service string, wantSame bool) {
	t.Helper()
	pid := r135PeerPID(t, inst.Socket)
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		t.Fatal(err)
	}
	pidFile, _ := os.ReadFile(inst.PIDFile)
	ownSame, serviceSame := r135SameDir(t, pid, inst.DataDir), r135SameDir(t, pid, service)
	t.Logf("%s, socket: SO_PEERCRED pid=%d comm=%s parent=%s cwd=%q same-inode-as-its-datadir=%v same-inode-as-service-datadir=%v pid file=%q",
		how, pid, r135Comm(pid), r135Comm(r135PPid(pid)), cwd, ownSame, serviceSame, strings.TrimSpace(string(pidFile)))
	if r135Comm(pid) != "mysqld" || !ownSame || serviceSame != wantSame {
		t.Errorf("%s, socket: comm %s, own datadir %v, service datadir %v; want mysqld, true, %v", how, r135Comm(pid), ownSame, serviceSame, wantSame)
	}
	if got := strings.TrimSpace(string(pidFile)); got != "1" {
		t.Errorf("%s: pid file of the container's mysqld = %q, want 1 (its pid inside the container)", how, got)
	}
}

func TestR135Measure_U4(t *testing.T) {
	if _, err := exec.LookPath("dockerd"); err != nil {
		t.Skip("no dockerd")
	}
	if os.Getenv(r135DockerChild) == "" {
		r135Reexec(t, r135DockerChild, "-n", "-m")
		return
	}
	r135LoopbackUp(t)
	if err := syscall.Mount("tmpfs", "/run", "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("/var/tmp", "mysqltest-docker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	d := &r135Docker{dir: dir}

	open := testmysql.Options{ExtraArgs: []string{"bind-address=0.0.0.0"}}
	service := testmysql.Start(t, open)
	series := r135Series(t, service)
	other := testmysql.Start(t, open)
	// A container sees the client at Docker's bridge address: without an
	// account for it the server answers with a refusal and hangs up.
	for _, inst := range []*testmysql.Instance{service, other} {
		amExec(t, rootDB(t, inst), "CREATE USER e3@'%' IDENTIFIED BY '"+amPassword+"'")
		inst.Stop(t)
	}
	// Registered after the instances: the containers go before their
	// directories do.
	t.Cleanup(func() { d.stop(t) })

	image := filepath.Join(dir, "image")
	for _, sub := range []string{"usr", "etc", "var/tmp", "tmp", "proc", "sys", "dev"} {
		if err := os.MkdirAll(filepath.Join(image, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(image, "tmp"), 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"bin", "sbin", "lib", "lib64"} {
		if err := os.Symlink("usr/"+l, filepath.Join(image, l)); err != nil {
			t.Fatal(err)
		}
	}
	tarball := filepath.Join(dir, "image.tar")
	if out, err := exec.Command("tar", "-C", image, "-cf", tarball, ".").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}

	d.start(t)
	d.run(t, "import", tarball, "r135base")
	t.Logf("MySQL series %s, docker %s", series, d.run(t, "version", "--format", "{{.Server.Version}}"))

	// A second MySQL, its data its own, in a container.
	d.container(t, "other", other)
	addr := "127.0.0.1:" + strconv.Itoa(other.Port)
	holders, uid, found := r135TCPServer(t, addr)
	if !found || len(holders) != 1 {
		t.Fatalf("published port: found=%v holders=%v", found, holders)
	}
	proxy := holders[0]
	cwd, _ := os.Readlink("/proc/" + strconv.Itoa(proxy) + "/cwd")
	t.Logf("published port, userland proxy: server end held by pid=%d comm=%s uid=%d cwd=%q same-inode-as-service-datadir=%v same-inode-as-container-datadir=%v",
		proxy, r135Comm(proxy), uid, cwd, r135SameDir(t, proxy, service.DataDir), r135SameDir(t, proxy, other.DataDir))
	if r135Comm(proxy) != "docker-proxy" || uid != 0 || r135SameDir(t, proxy, service.DataDir) || r135SameDir(t, proxy, other.DataDir) {
		t.Errorf("published port: holder %s uid %d; want docker-proxy as root with a cwd that is neither data directory", r135Comm(proxy), uid)
	}
	r135SocketFacts(t, "other instance in a container", other, service.DataDir, false)
	d.run(t, "rm", "-f", "other")

	// The service's own data directory run by a container.
	d.container(t, "service", service)
	r135SocketFacts(t, "service datadir bind-mounted into a container", service, service.DataDir, true)
	d.stop(t)

	// Without the userland proxy the traffic is NAT only; a listening socket
	// on the port may still be there.
	d.start(t, "--userland-proxy=false")
	d.container(t, "other", other)
	for _, host := range []string{"127.0.0.1", "172.17.0.1"} {
		linode, _, listening := r135Inode(other.Port, 0, r135Listen)
		c, err := r135Greeting(host + ":" + strconv.Itoa(other.Port))
		if err != nil {
			t.Logf("no userland proxy, %s: host has a listening socket=%v (inode %q); connect: %v", host, listening, linode, err)
			if host != "127.0.0.1" {
				t.Errorf("no userland proxy: %s: %v", host, err)
			}
			continue
		}
		_, suid, found := r135Inode(c.remote, c.local, r135Established)
		c.close()
		var holders []string
		if listening {
			for _, pid := range r135Holders(linode) {
				holders = append(holders, r135Comm(pid))
			}
		}
		t.Logf("no userland proxy, %s: connected, handshake read; host listening socket=%v held by %v; server end of the connection in the host socket table=%v (uid %d)",
			host, listening, holders, found, suid)
		if !listening || fmt.Sprint(holders) != "[dockerd]" || found {
			t.Errorf("no userland proxy, %s: listener %v held by %v, server end %v; want dockerd's listener and no server end", host, listening, holders, found)
		}
	}
	d.stop(t)
}
