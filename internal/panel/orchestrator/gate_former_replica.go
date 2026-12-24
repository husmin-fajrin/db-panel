package orchestrator

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// The "Bekas replika" row of Siapkan master (spec 5.5, one rule): a server
// whose agent reports evidence that it was a replica (OpenNeedsRoot) is not
// made a master by the panel; root decides at the server. The agent
// enforces it (P392, P393); the row only says so before the job starts.
const (
	keyFormerReplica   = "former_replica"
	labelFormerReplica = "Bekas replika"
)

// Operator texts of plan 5b-3d (spec section 9), word for word. The %s of
// P395 is the agent's cause for a source pin (P392a, "sumber yang dipin
// <host:port>"); the %s of P396 is the old master's name.
const (
	textP395 = "Server ini bekas replika (%s). Datanya salinan master lain, jadi agent tidak menjadikannya master tanpa " +
		"persetujuan root di server itu. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master. " +
		"Bila memang akan menjadi master: jalankan di server itu sudo dbpanel agent set-role master, lalu mulai lagi " +
		"Siapkan master."
	textP396 = "Master lama %s masih tercatat di panel sebagai master yang tersambung. Selama master itu dipakai aplikasi, " +
		"menjadikan server ini master membuat dua server menerima tulisan."
	// textP528 is the text for a report without the evidence field: an older
	// agent, or a current one that cannot read its MySQL. The panel has no
	// proof of a copy from it, so the text names no cause. Both %s are the
	// source pin.
	textP528 = "Server ini dipin mengikuti %s. Agent di server itu tidak melaporkan apakah datanya hanya salinan " +
		"(agent versi lama, atau agent sedang tidak bisa membaca MySQL di server itu), jadi panel tidak bisa memastikannya: " +
		"bekas master bisa memuat data yang tidak ada di server lain. Jangan membuang data server ini. Bila server di %s " +
		"masih dipakai aplikasi, jangan jadikan server ini master. Bila server ini memang akan menjadi master: jalankan di " +
		"server yang akan dijadikan master sudo dbpanel agent set-role master, lalu mulai lagi Siapkan master."
	// textP527 is P396 after P528: the pinned server may be the one that
	// replaced this one, so it is not called the old master.
	textP527 = "Server %s masih tercatat di panel sebagai master yang tersambung. Selama server itu dipakai aplikasi, " +
		"menjadikan server ini master membuat dua server menerima tulisan."
)

// formerCauseSourcePin is P392a's cause, as the agent words it.
const formerCauseSourcePin = "sumber yang dipin %s"

// maxOpenNeedsRootShown bounds the agent's own text in the row: the agent
// keeps it at 650 bytes with its exit sentence whole (R222, R226), so the
// panel cuts only what a hostile agent adds beyond that.
const maxOpenNeedsRootShown = 700

// formerReplicaRow judges the server of Siapkan master from its last report
// (spec 5.5): red for every kind of evidence while OpenNeedsRoot is not
// empty.
//   - kind replica with a reported source pin: P395 with the pin as cause,
//     and P396 when the pin is a master the panel records and is connected
//     to;
//   - any other kind (replica without a pin, channel, claimed, unreadable,
//     and one the panel does not know): the agent's text as it is, with the
//     agent label; never the words of P395, which the panel does not build
//     from a text it cannot read the cause of;
//   - a report without the field (OpenNeedsRoot nil) that reports a pin:
//     P528 (and P527), whatever the role pin: nothing reported proves that
//     the data is a copy;
//   - a report without the field and without a pin: no evidence the panel can
//     see, green (R-D3; the agent still refuses at the server).
//
// A server without any report is not judged either: the agent refuses.
func (c *gateCtx) formerReplicaRow() (GateRow, error) {
	row := GateRow{Key: keyFormerReplica, Label: labelFormerReplica}
	m := c.master
	snap := m.view.Snap
	if snap == nil {
		return row, nil
	}
	// The pin is the agent's data and goes into the panel's own sentence only
	// when it is an address (R242); free text takes the agent-text branch.
	pinOK := validSourcePin(snap.SourcePin)
	switch {
	case snap.OpenNeedsRoot == nil && !pinOK:
		return row, nil
	case snap.OpenNeedsRoot != nil && *snap.OpenNeedsRoot == "":
		return row, nil
	case snap.OpenNeedsRoot == nil || snap.OpenNeedsRootKind == "replica" && pinOK:
		pin := agentPart(snap.SourcePin, maxShownValue)
		row.Status = GateRed
		row.Detail = fmt.Sprintf(textP395, fmt.Sprintf(formerCauseSourcePin, pin))
		also := textP396
		if snap.OpenNeedsRoot == nil {
			row.Detail = fmt.Sprintf(textP528, pin, pin)
			also = textP527
		}
		old, err := c.connectedMasterAt(snap.SourcePin)
		if err != nil {
			return GateRow{}, err
		}
		if old != "" {
			row.Detail += " " + fmt.Sprintf(also, old)
		}
	default:
		row.Status = GateRed
		row.Detail = AgentQuoteN(m.srv.Name, *snap.OpenNeedsRoot, maxOpenNeedsRootShown)
	}
	return row, nil
}

// validSourcePin: pin is host:port with a host that is an IP address or a
// syntactically valid DNS name (labels of a-z, 0-9 and hyphen, none starting
// or ending with a hyphen, each up to 63 characters, 253 in all; ValidHost's
// rule too) and a port of 1 to 65535.
func validSourcePin(pin string) bool {
	host, port, err := net.SplitHostPort(pin)
	if err != nil || host == "" || !ValidHost(host) {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// connectedMasterAt is the name of the master of the topology whose source
// address is pin (host:port), when its agent is connected now; "" when the
// panel records no such master or it is not connected.
func (c *gateCtx) connectedMasterAt(pin string) (string, error) {
	topos, err := c.r.d.Store.ListTopologies()
	if err != nil {
		return "", fmt.Errorf("prasyarat: daftar topologi: %w", err)
	}
	for _, t := range topos {
		if net.JoinHostPort(t.SourceHost, strconv.Itoa(t.SourcePort)) != pin {
			continue
		}
		if c.r.d.Hub == nil || !c.r.d.Hub.IsOnline(t.MasterServerID) {
			continue
		}
		srv, err := c.r.d.Store.GetServer(t.MasterServerID)
		if err != nil {
			return "", fmt.Errorf("prasyarat: server #%d: %w", t.MasterServerID, err)
		}
		return srv.Name, nil
	}
	return "", nil
}
