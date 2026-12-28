package mysql

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// "forget-replica-port semua" (R-119) drops a port only when it is proved
// unused: every host of the replicas-seen file refused (or reset) a TCP
// connection to it, and answered as MySQL on another recorded port, the rule
// by which lockForPromote's reads leave a refused pair out
// (unansweredAtLock). A host that answers nowhere may only have its MySQL
// stopped, and that MySQL may come back writable. Nothing logs in: only the
// start of what the server sends is read. It takes no lock: the guard is
// never kept waiting by it. It is bounded: at most maxLockReads
// connections, maxPeerReads at a time, peerTimeout each, probeBudget in
// all; a port not tried within those bounds stays.

// probeBudget bounds all of the resolving and connecting.
const probeBudget = 30 * time.Second

// probeDial connects to addr and reads the start of what the server sends:
// greeted when it is a MySQL greeting or error packet (peerWire.greeted).
// err is set only when the connection was not made. Tests replace it.
var probeDial = func(ctx context.Context, addr string) (greeted bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, peerTimeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, err
	}
	defer c.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := c.SetReadDeadline(deadline); err != nil {
			return false, nil
		}
	}
	// The header and the protocol byte. What does not come is no greeting.
	head := make([]byte, 5)
	n, _ := io.ReadFull(c, head)
	wire := &peerWire{}
	wire.note(head[:n])
	return wire.greeted(), nil
}

// Why a port was dropped or kept, as forget-replica-port shows it.
const (
	// textPortAnswered is P862.
	textPortAnswered = "ada yang menjawab di %s"
	// textPortUnused is P863.
	textPortUnused = "semua %d host di daftar replika menolak sambungan ke port itu, dan masing-masing menjawab sebagai MySQL " +
		"di port lain yang dicatat"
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
	// textPortHostNotUp is P879.
	textPortHostNotUp = "tidak terbukti tidak dipakai: %s menolak sambungan, tetapi host itu tidak menjawab sebagai MySQL di port " +
		"lain yang dicatat, jadi bisa saja MySQL-nya hanya sedang mati"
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
	// cannot be asked in full, so it has none here and proves nothing.
	addrs := map[string][]string{}
	var all []string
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
			addrs[h] = append(addrs[h], ip.String())
		}
		all = append(all, addrs[h]...)
	}
	all = slices.Compact(slices.Sorted(slices.Values(all)))

	type answer struct {
		greeted bool
		err     error
	}
	got := make([][]answer, len(ports)) // got[i][j]: ports[i] at all[j]
	sem := make(chan struct{}, maxPeerReads)
	var wg sync.WaitGroup
	used := 0
	for i, p := range ports {
		if used+len(all) > maxLockReads {
			checks[i].Why = tooMany
			continue
		}
		used += len(all)
		got[i] = make([]answer, len(all))
		for j, a := range all {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				r := &got[i][j]
				if r.err = ctx.Err(); r.err == nil {
					r.greeted, r.err = probeDial(ctx, net.JoinHostPort(a, strconv.Itoa(p)))
				}
			})
		}
	}
	wg.Wait()

	// The pairs as lockForPromote's reads give them to unansweredAtLock,
	// which says which of them prove nothing.
	var creds, dial []proto.PeerCred
	var of []int
	var sts []PeerState
	listening := make([]string, len(ports)) // where something accepted
	unsure := make([]string, len(ports))    // an error that is no refusal
	refusedAt := map[string]string{}        // host:port -> an address that refused
	for i, p := range ports {
		if got[i] == nil {
			continue
		}
		for _, h := range hosts {
			c := proto.PeerCred{Host: h, Port: p}
			creds = append(creds, c)
			for _, a := range addrs[h] {
				r := got[i][slices.Index(all, a)]
				at := net.JoinHostPort(a, strconv.Itoa(p))
				refused := errors.Is(r.err, syscall.ECONNREFUSED) || errors.Is(r.err, syscall.ECONNRESET)
				switch {
				case r.err == nil:
					listening[i] = at
				case refused:
					refusedAt[peerKey(c)] = at
				case unsure[i] == "":
					unsure[i] = fmt.Sprintf(textPortUnsure, at, cutText(r.err.Error(), maxPeerCause))
				}
				dial, of = append(dial, dialAt(c, a)), append(of, len(creds)-1)
				sts = append(sts, PeerState{Answered: r.greeted, Refused: refused})
			}
		}
	}
	unproven := map[int]string{} // port -> an address that refused it unproven
	for _, u := range unansweredAtLock(creds, dial, of, sts, "") {
		_, ps, err := net.SplitHostPort(u.Key)
		port, perr := strconv.Atoi(ps)
		if err == nil && perr == nil && unproven[port] == "" {
			unproven[port] = refusedAt[u.Key]
		}
	}
	for i, p := range ports {
		if got[i] == nil {
			continue
		}
		switch {
		case listening[i] != "":
			checks[i].Why = fmt.Sprintf(textPortAnswered, listening[i])
		case unresolved != "":
			checks[i].Why = unresolved
		case unsure[i] != "":
			checks[i].Why = unsure[i]
		case unproven[p] != "":
			checks[i].Why = fmt.Sprintf(textPortHostNotUp, unproven[p])
		default:
			checks[i].Dropped, checks[i].Why = true, fmt.Sprintf(textPortUnused, len(hosts))
		}
	}
	return checks
}
