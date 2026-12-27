package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The replicas that did not answer when the promote lock was set
// (PromoteLock.Unanswered, spec 5.9). One of them may have been promoted
// while it could not be read, so every path that opens the master by
// itself (guardExpired, and openUnderSign for the guard and
// mysql.unlockPromote) reads each once more, at the addresses tried then,
// with the candidate's check login. Read-only with nothing of its own (a set
// that names no transaction included, as listedVerdict judges a listed
// replica), or
// silent again (a name the resolver still cannot answer included, whatever
// the failure), does not keep the master locked. Everything else does:
// writable, transactions of its own, a refused login, a certificate that
// is not accepted, and any read whose outcome is unknown (refused before
// dialling by this agent's own configuration, not made before the round's
// context ended, another failure). None of them quarantines this server.

// The texts of the replicas silent at lock time.
const (
	// textUnansweredKept is P554: the server (host:port), what it is now,
	// and its host.
	textUnansweredKept = "master tetap terkunci: server %s tidak menjawab saat kunci dipasang dan sekarang %s. " +
		"Pastikan server itu tidak menerima tulisan aplikasi. Bila server itu bukan lagi replika master ini, jalankan di master ini: " +
		"sudo dbpanel agent forget-replica %s. Bila Anda sudah memastikan tidak ada master lain, jalankan: sudo dbpanel agent unlock-master"
	// The fills of P554's second %s.
	textUnansweredWritable = "bisa ditulis"                          // P554
	textUnansweredOwn      = "punya transaksi sendiri"               // P554
	textUnansweredLogin    = "menolak login pemeriksaan"             // P554
	textUnansweredCert     = "memakai sertifikat yang tidak dikenal" // P554
	// textUnansweredUnknown is P717 (not in the spec), P554's fill for a
	// read whose outcome is unknown; %s is why.
	textUnansweredUnknown = "tidak bisa diperiksa (%s)"
	// textUnansweredCut is P720 (not in the spec), a cause of P717.
	textUnansweredCut = "waktu pemeriksaan habis sebelum server itu selesai dibaca"
	// textUnansweredOthers is P721 (not in the spec), after P554 when more
	// than one server keeps the lock: the others as "host:port (fill)",
	// worst first, then textUnansweredCutList or textUnansweredCutWritable
	// when the list was cut.
	textUnansweredOthers = ". Server lain yang tidak menjawab saat kunci dipasang dan juga menahan kunci: %s%s. " +
		"Pastikan semuanya tidak menerima tulisan aplikasi sebelum menjalankan unlock-master"
	// textSilentStillHolds is P722 (not in the spec): after a kept reason
	// that says the master will open itself, when its lock holds replicas
	// silent at lock time.
	textSilentStillHolds = "; itu pun hanya bila tidak ada server yang tidak menjawab saat kunci dipasang yang masih menahan kunci"
	// textUnansweredCutList is P723 and textUnansweredCutWritable P724 (not
	// in the spec); %d is how many writable servers P721 left out.
	textUnansweredCutList     = " (daftar lengkap ada di log agent)"
	textUnansweredCutWritable = " (%d server yang tidak disebut bisa ditulis; daftar lengkap ada di log agent)"
)

// The verdicts of a second read, in rising order: the worst of a pair's
// addresses is the pair's.
const (
	unansweredClear = iota // read-only with nothing of its own, or silent
	unansweredUnknown
	unansweredCert
	unansweredLogin
	unansweredOwn
	unansweredWritable
)

// unansweredVerdict is what the second read of one Unanswered pair says.
// Fill is P554's second fill when the pair keeps the master locked, else
// "". Silent: every address of it was dialled and was silent again, or
// (Unresolved) its name still has no address to dial.
type unansweredVerdict struct {
	Key        string
	Rank       int // the verdict's kind, unansweredClear and up
	Fill       string
	Silent     bool
	Unresolved bool
}

// blockingVerdicts are the verdicts of vs that keep the lock, the worst
// first, else in vs's order.
func blockingVerdicts(vs []unansweredVerdict) []unansweredVerdict {
	var out []unansweredVerdict
	for _, v := range vs {
		if v.Fill != "" {
			out = append(out, v)
		}
	}
	slices.SortStableFunc(out, func(a, b unansweredVerdict) int { return b.Rank - a.Rank })
	return out
}

// silentAgain are the pairs of vs that were silent again.
func silentAgain(vs []unansweredVerdict) []string {
	var keys []string
	for _, v := range vs {
		if v.Silent {
			keys = append(keys, v.Key)
		}
	}
	return keys
}

// unresolvedAgain are the pairs of vs whose name did not resolve.
func unresolvedAgain(vs []unansweredVerdict) []string {
	var keys []string
	for _, v := range vs {
		if v.Unresolved {
			keys = append(keys, v.Key)
		}
	}
	return keys
}

// unansweredKeptText is P554 for the worst of blocked (blockingVerdicts,
// not empty), then P721 naming the others, at most maxReasonHosts of them;
// a cut list says how many writable ones it left out.
func unansweredKeptText(blocked []unansweredVerdict) string {
	v := blocked[0]
	host := v.Key
	if h, _, err := net.SplitHostPort(v.Key); err == nil {
		host = h
	}
	text := fmt.Sprintf(textUnansweredKept, v.Key, v.Fill, host)
	if len(blocked) == 1 {
		return text
	}
	var others []string
	hidden := 0
	for i, o := range blocked[1:] {
		others = append(others, o.Key+" ("+o.Fill+")")
		if i >= maxReasonHosts && o.Rank == unansweredWritable {
			hidden++
		}
	}
	cut := ""
	switch {
	case hidden > 0:
		cut = fmt.Sprintf(textUnansweredCutWritable, hidden)
	case len(others) > maxReasonHosts:
		cut = textUnansweredCutList
	}
	return text + fmt.Sprintf(textUnansweredOthers, listHosts(others, maxReasonHosts), cut)
}

// silentStillHolds is P722 when l holds replicas silent at lock time.
func silentStillHolds(l PromoteLock) string {
	if len(l.Unanswered) == 0 {
		return ""
	}
	return textSilentStillHolds
}

// keepUnanswered is keepLock for blocked (blockingVerdicts, not empty),
// read again after lockRecheck with the grace kept. Which replicas and
// which kinds of verdict are part of what makes a report new (not the text
// of an error, which may differ at every read): it is sent at once although
// it names no unreadable host, and the log then names every one.
func (d *Driver) keepUnanswered(now time.Time, key string, blocked []unansweredVerdict) {
	g := &d.guard
	g.nextRead = now.Add(lockRecheck)
	var kinds []string
	for _, v := range blocked {
		kinds = append(kinds, v.Key+"/"+strconv.Itoa(v.Rank))
	}
	slices.Sort(kinds)
	g.claimNow += "/" + strings.Join(kinds, ",")
	if d.keepLock(now, key, unansweredKeptText(blocked)) {
		d.warnUnanswered(blocked)
	}
}

// warnUnanswered logs every replica silent at lock time that keeps the
// lock: all of blocked, never cut.
func (d *Driver) warnUnanswered(blocked []unansweredVerdict) {
	var servers []string
	for _, v := range blocked {
		servers = append(servers, v.Key+": "+v.Fill)
	}
	d.warn("promote lock kept by replicas that did not answer when it was set", "servers", servers)
}

// peerOwnWritesRead is peerOwnWrites of an Unanswered pair; tests replace
// it to fail the comparison.
var peerOwnWritesRead = peerOwnWrites

// unansweredAtLock is the pairs of creds that lockForPromote's reads (dial,
// of and sts as in readReachableAt) neither read nor got an answer from,
// sorted by host:port, with the addresses tried. Left out: the server read
// at candDial or elsewhere under another name, and a port that refused the
// connection on a host that answered on another one (hosts are read at
// every recorded port, so such a pair was never a server).
func unansweredAtLock(creds, dial []proto.PeerCred, of []int, sts []PeerState, candDial string) []UnansweredPeer {
	answered := map[string]bool{} // host names and addresses that answered
	readAt := map[string]bool{}
	if h, _, err := net.SplitHostPort(candDial); err == nil {
		answered[strings.ToLower(h)] = true
		readAt[candDial] = true
	}
	dials := make([][]int, len(creds))
	for j, st := range sts {
		i := of[j]
		dials[i] = append(dials[i], j)
		if st.Reachable || st.Answered {
			answered[strings.ToLower(creds[i].Host)] = true
			answered[strings.ToLower(dial[j].Host)] = true
		}
		if st.Reachable {
			readAt[net.JoinHostPort(dial[j].Host, strconv.Itoa(dial[j].Port))] = true
		}
	}
	var out []UnansweredPeer
	for i, c := range creds {
		heard, same, refused, hostUp := false, len(dials[i]) > 0, len(dials[i]) > 0, true
		u := UnansweredPeer{Key: peerKey(c)}
		for _, j := range dials[i] {
			st := sts[j]
			heard = heard || st.Reachable || st.Answered
			same = same && readAt[net.JoinHostPort(dial[j].Host, strconv.Itoa(dial[j].Port))]
			refused = refused && st.Refused
			hostUp = hostUp && answered[strings.ToLower(dial[j].Host)]
			u.Addrs = append(u.Addrs, dial[j].Host)
		}
		if heard || same || (refused && (hostUp || answered[strings.ToLower(c.Host)])) {
			continue
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b UnansweredPeer) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// readUnanswered reads every pair of list once more with the candidate's
// check login cred, at its recorded addresses (a pair without one is
// resolved again), all at once up to the lock's read limit. verdicts are in
// list's order. With a sign, a pair whose sign reads held is held (the
// first one) and has no verdict. db is this server: a comparison of GTID
// sets that fails is err.
func readUnanswered(ctx context.Context, cred proto.PeerCred, list []UnansweredPeer, db *sql.DB, sign string) (verdicts []unansweredVerdict,
	held *heldReplica, err error) {
	if len(list) == 0 {
		return nil, nil, nil
	}
	peers := make([]proto.PeerCred, len(list))
	bad := make([]bool, len(list))
	var unresolved []proto.PeerCred
	for i, u := range list {
		h, ps, serr := net.SplitHostPort(u.Key)
		port, perr := strconv.Atoi(ps)
		if serr != nil || perr != nil || !validSeenHost(h) || !validSeenPort(port) {
			bad[i] = true
			continue
		}
		peers[i] = cred
		peers[i].Host, peers[i].Port, peers[i].ServerName = h, port, ""
		if len(u.Addrs) == 0 {
			unresolved = append(unresolved, peers[i])
		}
	}
	found := lockAddrs(ctx, unresolved)
	var dial []proto.PeerCred
	var of []int
	for i, u := range list {
		if bad[i] {
			continue
		}
		addrs := u.Addrs
		if len(addrs) == 0 {
			addrs = found[peers[i].Host]
		}
		for _, a := range addrs {
			dial, of = append(dial, dialAt(peers[i], a)), append(of, i)
		}
	}
	sts := readPeersSignLimit(ctx, dial, sign, maxLockReads)
	// Read after the reads: a read the context's end cut short may look like
	// silence.
	cut := ctx.Err() != nil
	dials := make([][]int, len(list))
	for j, i := range of {
		dials[i] = append(dials[i], j)
	}
next:
	for i, u := range list {
		// A name with no address is as silent as a host that does not
		// answer, unless the context ended before it could be dialled.
		unresolved := !bad[i] && !cut && len(dials[i]) == 0
		worst, why, silent := unansweredClear, "", len(dials[i]) > 0 || unresolved
		note := func(rank int, cause string) {
			if rank > worst {
				worst, why = rank, cause
			}
		}
		switch {
		case bad[i]:
			note(unansweredUnknown, cutText(u.Key, maxPeerCause))
		case len(dials[i]) == 0 && cut:
			note(unansweredUnknown, textUnansweredCut)
		}
		for _, j := range dials[i] {
			st := sts[j]
			if sign != "" && st.Reachable && st.SignHeld {
				if held == nil {
					held = &heldReplica{Key: u.Key, ReadAt: peerKey(dial[j]), Holder: st.SignHolder}
				}
				continue next
			}
			silent = silent && !st.Reachable && st.Silent && !cut
			switch {
			case st.Reachable && !NoWrites(st.ReadOnly, st.SuperReadOnly):
				note(unansweredWritable, "")
			case st.Reachable && candidateSetUnknown(st.GTIDExecuted):
				// Read-only and no transaction named: does not block, as
				// for a replica read at the lock (listedVerdict).
			case st.Reachable:
				own, oerr := peerOwnWritesRead(ctx, db, st.GTIDExecuted)
				if oerr != nil {
					return nil, nil, oerr
				}
				if own != "" {
					note(unansweredOwn, "")
				}
			case st.Answered && st.CertRefused:
				note(unansweredCert, "")
			case st.Answered && loginRefused(st.ErrNumber):
				note(unansweredLogin, "")
			case st.Answered:
				note(unansweredUnknown, st.Cause)
			case cut:
				note(unansweredUnknown, textUnansweredCut)
			case !st.Silent:
				note(unansweredUnknown, st.Err)
			}
		}
		v := unansweredVerdict{Key: u.Key, Rank: worst, Silent: silent, Unresolved: unresolved}
		switch worst {
		case unansweredWritable:
			v.Fill = textUnansweredWritable
		case unansweredOwn:
			v.Fill = textUnansweredOwn
		case unansweredLogin:
			v.Fill = textUnansweredLogin
		case unansweredCert:
			v.Fill = textUnansweredCert
		case unansweredUnknown:
			v.Fill = fmt.Sprintf(textUnansweredUnknown, why)
		}
		verdicts = append(verdicts, v)
	}
	return verdicts, held, nil
}

// loginRefused reports whether the MySQL error number n refuses the login:
// access denied, the host not allowed, the password expired or the account
// locked.
func loginRefused(n uint16) bool {
	switch n {
	case 1044, 1045, 1130, 1698, 1820, 1862, 3118:
		return true
	}
	return false
}
