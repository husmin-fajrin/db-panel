package mysql

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// "forget-replica-port semua" (R-119) drops a port only when it is proved
// unused: every host of the replicas-seen file refused a plain TCP
// connection to it. Nothing logs in. It takes no lock: the guard is never
// kept waiting by it. It is bounded: at most maxLockReads connections,
// maxPeerReads at a time, peerTimeout each, probeBudget in all; a port
// not tried within those bounds stays.

// probeBudget bounds all of the resolving and connecting.
const probeBudget = 30 * time.Second

// probeDial connects to addr and closes; tests replace it.
var probeDial = func(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: peerTimeout}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

// Why a port was dropped or kept, as forget-replica-port shows it.
const (
	// textPortAnswered is P862.
	textPortAnswered = "ada yang menjawab di %s"
	// textPortUnused is P863.
	textPortUnused = "tidak ada yang mendengarkan di port itu pada semua %d host di daftar replika"
	// textPortNoHost is P864.
	textPortNoHost = "tidak ada host di daftar replika (%s), jadi tidak bisa dibuktikan bahwa port itu tidak dipakai"
	// textPortHostsUnread is P865.
	textPortHostsUnread = "daftar replika tidak terbaca (%v), jadi tidak bisa dibuktikan bahwa port itu tidak dipakai"
	// textPortTooMany is P866.
	textPortTooMany = "host di daftar replika terlalu banyak untuk diperiksa (paling banyak %d alamat:port sekali jalan)"
	// textPortUnresolved is P867.
	textPortUnresolved = "nama %s tidak bisa diterjemahkan ke alamat, atau alamatnya terlalu banyak untuk diperiksa semua"
	// textPortUnsure is P868.
	textPortUnsure = "tidak bisa dipastikan apakah ada yang mendengarkan di %s (%s)"
	// textPortRecordedAgain is P869.
	textPortRecordedAgain = "port itu baru saja dicatat lagi oleh agent"
)

// PortCheck is what ForgetUnusedReplicaPorts did with one port: Why is the
// reason, in the operator's language.
type PortCheck struct {
	Port    int
	Dropped bool
	Why     string
}

// ForgottenPorts is what ForgetUnusedReplicaPorts did: one PortCheck per
// port of the file, sorted; Full, whether the full mark was removed; Left,
// how many ports the file holds now.
type ForgottenPorts struct {
	Checks []PortCheck
	Full   bool
	Left   int
}

// ForgetUnusedReplicaPorts removes from the replica-ports file at portsPath
// every port proved unused on the hosts of the replicas-seen file at
// seenPath, and its full mark. A port recorded again while it was probed
// stays. Without anything to remove nothing is written.
func ForgetUnusedReplicaPorts(ctx context.Context, seenPath, portsPath string) (ForgottenPorts, error) {
	before, fullAt, err := readSeenPortsFull(portsPath)
	if err != nil {
		return ForgottenPorts{}, err
	}
	res := ForgottenPorts{Full: !fullAt.IsZero()}
	res.Checks = probePorts(ctx, seenPath, slices.Sorted(maps.Keys(before)))
	// Read again: the agent may have recorded ports meanwhile.
	seen, fullNow, err := readSeenPortsFull(portsPath)
	if err != nil {
		return ForgottenPorts{}, err
	}
	dropped := false
	for i, c := range res.Checks {
		if !c.Dropped {
			continue
		}
		if t, ok := seen[c.Port]; ok && !t.Equal(before[c.Port]) {
			res.Checks[i].Dropped, res.Checks[i].Why = false, textPortRecordedAgain
			continue
		}
		delete(seen, c.Port)
		dropped = true
	}
	res.Left = len(seen)
	if !dropped && fullNow.IsZero() {
		return res, nil
	}
	return res, writeSeenPorts(portsPath, seen, time.Time{})
}

// probePorts judges each of ports against the hosts of the replicas-seen
// file at seenPath. Unreadable is never none: whatever cannot be asked
// keeps the port.
func probePorts(ctx context.Context, seenPath string, ports []int) []PortCheck {
	checks := make([]PortCheck, len(ports))
	for i, p := range ports {
		checks[i].Port = p
	}
	keepAll := func(why string) []PortCheck {
		for i := range checks {
			checks[i].Why = why
		}
		return checks
	}
	seen, err := readSeen(seenPath)
	if err != nil {
		return keepAll(fmt.Sprintf(textPortHostsUnread, err))
	}
	hosts := slices.Sorted(maps.Keys(seen))
	tooMany := fmt.Sprintf(textPortTooMany, maxLockReads)
	switch {
	case len(hosts) == 0:
		return keepAll(fmt.Sprintf(textPortNoHost, seenPath))
	case len(hosts) > maxLockReads:
		return keepAll(tooMany)
	}
	ctx, cancel := context.WithTimeout(ctx, probeBudget)
	defer cancel()
	// Every address of every host; a name with more than maxAddrsPerName
	// cannot be asked in full, so it proves nothing.
	var addrs []string
	unresolved := ""
	for _, h := range hosts {
		ips := []net.IP{net.ParseIP(h)}
		if ips[0] == nil {
			lctx, lcancel := context.WithTimeout(ctx, peerTimeout)
			ips, err = lookupIP(lctx, h)
			lcancel()
		} else {
			err = nil
		}
		if err != nil || len(ips) == 0 || len(ips) > maxAddrsPerName {
			if unresolved == "" {
				unresolved = fmt.Sprintf(textPortUnresolved, h)
			}
			continue
		}
		for _, ip := range ips {
			addrs = append(addrs, ip.String())
		}
	}
	addrs = slices.Compact(slices.Sorted(slices.Values(addrs)))
	errs := make([][]error, len(ports))
	sem := make(chan struct{}, maxPeerReads)
	var wg sync.WaitGroup
	used := 0
	for i, p := range ports {
		if used+len(addrs) > maxLockReads {
			checks[i].Why = tooMany
			continue
		}
		used += len(addrs)
		errs[i] = make([]error, len(addrs))
		for j, a := range addrs {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				if errs[i][j] = ctx.Err(); errs[i][j] == nil {
					errs[i][j] = probeDial(ctx, net.JoinHostPort(a, strconv.Itoa(p)))
				}
			})
		}
	}
	wg.Wait()
	for i, p := range ports {
		if checks[i].Why != "" {
			continue
		}
		answered, unsure := "", unresolved
		for j, a := range addrs {
			at := net.JoinHostPort(a, strconv.Itoa(p))
			switch err := errs[i][j]; {
			case err == nil:
				if answered == "" {
					answered = fmt.Sprintf(textPortAnswered, at)
				}
			case !errors.Is(err, syscall.ECONNREFUSED):
				if unsure == "" {
					unsure = fmt.Sprintf(textPortUnsure, at, cutText(err.Error(), maxPeerCause))
				}
			}
		}
		switch {
		case answered != "":
			checks[i].Why = answered
		case unsure != "":
			checks[i].Why = unsure
		default:
			checks[i].Dropped, checks[i].Why = true, fmt.Sprintf(textPortUnused, len(hosts))
		}
	}
	return checks
}
