package mysql_test

// Measurement U4 of the R-135 design: a MySQL in a Docker container as seen
// from the host, over a published port (with and without docker-proxy) and
// over a socket shared by a bind mount. The containers run this machine's
// own mysqld from bind mounts, so no image is pulled. Docker runs in the
// test's own network, mount and PID namespaces, with its own configuration
// and directories, which leaves the host's network, /run and Docker alone.
// It runs only when DBPANEL_TEST_MYSQL_NAMESPACES is set. The results are in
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

const (
	r135DockerChild = "DBPANEL_R135_DOCKER_CHILD"
	// r135DockerDir hands dockerd's directory to the run in the namespaces.
	r135DockerDir = "DBPANEL_R135_DOCKER_DIR"
)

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

// try runs the docker client against this daemon.
func (d *r135Docker) try(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append([]string{"-H", "unix://" + d.dir + "/d.sock"}, args...)...)
	// The client's own settings are the test's, not the user's.
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+d.dir+"/client")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (d *r135Docker) run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := d.try(args...)
	if err != nil {
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return out
}

// start starts dockerd and skips the test when it cannot.
func (d *r135Docker) start(t *testing.T, extra ...string) {
	t.Helper()
	config := d.dir + "/daemon.json"
	if err := os.WriteFile(config, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"--config-file", config, "--data-root", d.dir + "/root", "--exec-root", d.dir + "/exec",
		"--pidfile", d.dir + "/pid", "-H", "unix://" + d.dir + "/d.sock", "--cgroup-parent", "/" + filepath.Base(d.dir)}, extra...)
	d.cmd = exec.Command("dockerd", args...)
	log, err := os.OpenFile(d.dir+"/log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	d.cmd.Stdout, d.cmd.Stderr = log, log
	d.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := d.cmd.Start(); err != nil {
		d.cmd = nil
		t.Skipf("dockerd cannot start: %v", err)
	}
	d.done = make(chan struct{})
	go func(cmd *exec.Cmd, done chan struct{}) { cmd.Wait(); close(done) }(d.cmd, d.done)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		if _, err := d.try("version"); err == nil {
			return
		}
		exited := false
		select {
		case <-d.done:
			exited = true
		default:
		}
		if exited || time.Now().After(deadline) {
			b, _ := os.ReadFile(d.dir + "/log")
			t.Skipf("dockerd cannot start here:\n%s", b)
		}
	}
}

// stop removes the containers and ends dockerd. It never fails fast: what
// the docker client answers, dockerd and its process group are ended. The
// PID namespace takes whatever is left.
func (d *r135Docker) stop(t *testing.T) {
	t.Helper()
	if d.cmd == nil {
		return
	}
	if ids, err := d.try("ps", "-aq"); err != nil {
		t.Logf("docker ps: %v %s", err, ids)
	} else if ids != "" {
		if out, err := d.try(append([]string{"rm", "-f"}, strings.Fields(ids)...)...); err != nil {
			t.Errorf("docker rm: %v %s", err, out)
		}
	}
	d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.done:
	case <-time.After(time.Minute):
		syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
		<-d.done
		t.Error("dockerd did not stop on SIGTERM")
	}
	d.cmd = nil
}

// r135RemoveCgroups removes the empty control groups a dockerd with this
// cgroup parent leaves behind; a group in use is not empty and stays.
func r135RemoveCgroups(parent string) {
	for _, pattern := range []string{"/sys/fs/cgroup/*/" + parent + "/*", "/sys/fs/cgroup/*/" + parent,
		"/sys/fs/cgroup/" + parent + "/*", "/sys/fs/cgroup/" + parent} {
		dirs, _ := filepath.Glob(pattern)
		for _, dir := range dirs {
			os.Remove(dir)
		}
	}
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
	if parent := r135Comm(r135PPid(pid)); !strings.HasPrefix(parent, "containerd-shim") {
		t.Errorf("%s, socket: parent is %s, want containerd-shim", how, parent)
	}
	if r135Comm(pid) != "mysqld" || !ownSame || serviceSame != wantSame {
		t.Errorf("%s, socket: comm %s, own datadir %v, service datadir %v; want mysqld, true, %v", how, r135Comm(pid), ownSame, serviceSame, wantSame)
	}
	if got := strings.TrimSpace(string(pidFile)); got != "1" {
		t.Errorf("%s: pid file of the container's mysqld = %q, want 1 (its pid inside the container)", how, got)
	}
}

func TestR135Measure_U4(t *testing.T) {
	r135OptIn(t)
	for _, tool := range []string{"dockerd", "docker", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	if os.Getenv(r135DockerChild) == "" {
		// Made and removed out here, so that a run that dies leaves
		// neither dockerd's directory nor its control groups.
		dir, err := os.MkdirTemp("/var/tmp", "mysqltest-docker-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			r135RemoveCgroups(filepath.Base(dir))
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
		t.Setenv(r135DockerDir, dir)
		r135Reexec(t, r135DockerChild, "-n", "-m")
		return
	}
	r135LoopbackUp(t)
	// Nothing of the host's Docker is read or written.
	r135PrivateDirs(t, "/run", "/etc/docker", "/etc/containerd", "/var/lib/docker", "/var/lib/containerd")
	dir := os.Getenv(r135DockerDir)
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
	// A container with a published port has to work here at all.
	if out, err := d.try("run", "--rm", "-p", "18080:18080", "-v", "/usr:/usr:ro", "r135base", "/usr/bin/true"); err != nil {
		t.Skipf("docker cannot run a container here: %v %s", err, out)
	}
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
			t.Errorf("no userland proxy, %s: host has a listening socket=%v (inode %q); connect: %v", host, listening, linode, err)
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
