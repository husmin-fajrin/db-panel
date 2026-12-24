package orchestrator

import (
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of spec section 9, typed here on their own (P395, P396); the
// code's constants must equal them.
const (
	wantP395Head = "Server ini bekas replika ("
	wantP395Tail = "). Datanya salinan master lain, jadi agent tidak menjadikannya master tanpa persetujuan root di server itu. " +
		"Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master. Bila memang akan menjadi master: " +
		"jalankan di server itu sudo dbpanel agent set-role master, lalu mulai lagi Siapkan master."
	wantP396 = "Master lama db-master masih tercatat di panel sebagai master yang tersambung. Selama master itu dipakai " +
		"aplikasi, menjadikan server ini master membuat dua server menerima tulisan."
	agentLabelOfTarget = "Pesan dari agent db-target (bukan dari panel): "
)

// agentText stands for what an agent sends in OpenNeedsRoot: it ends with
// the exit sentence, as every form does.
const agentFormerText = "replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master. " +
	"Jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"

// formerReport sets the evidence fields of the report of the server the
// prepare-master gate judges (the rig's db-target).
func (g *gateRig) formerReport(text *string, kind, pin string) {
	g.snap(g.tgt, func(s *proto.HealthSnapshot) {
		s.OpenNeedsRoot, s.OpenNeedsRootKind, s.SourcePin = text, kind, pin
	})
}

func (g *gateRig) formerRow() GateRow {
	g.e.t.Helper()
	res := g.gate(GateInput{Action: GatePrepareMaster, MasterID: g.tgt.id})
	return gateRow(g.e.t, res, keyFormerReplica)
}

func str(s string) *string { return &s }

// TestFormerReplicaRowRed (spec 5.5): the row is red for every kind while
// OpenNeedsRoot is not empty; the P395 words only for kind replica with a
// reported source pin; P396 only when that pin is a master the panel records
// and is connected to. A report without the field gets P528 (and P527).
func TestFormerReplicaRowRed(t *testing.T) {
	g := newGateRig(t)
	if got := g.formerRow(); got.Label != labelFormerReplica || labelFormerReplica != "Bekas replika" {
		t.Fatalf("row label = %q (const %q), want Bekas replika", got.Label, labelFormerReplica)
	}
	// No evidence: green, whatever else is reported.
	g.formerReport(str(""), "", "")
	wantGreen(t, g.formerRow())

	cause := "sumber yang dipin 10.0.0.1:3306"
	p395 := wantP395Head + cause + wantP395Tail
	cases := []struct {
		name string
		text *string
		kind string
		pin  string
		want string // "" with green
		red  bool
	}{
		{"replica with a pin of a connected master", str("dari agent"), "replica", "10.0.0.1:3306", p395 + " " + wantP396, true},
		{"replica with a pin of nobody the panel records", str("dari agent"), "replica", "10.9.9.9:3306",
			wantP395Head + "sumber yang dipin 10.9.9.9:3306" + wantP395Tail, true},
		{"replica without a pin", str(agentFormerText), "replica", "", agentLabelOfTarget + agentFormerText, true},
		{"channel", str(agentFormerText), "channel", "", agentLabelOfTarget + agentFormerText, true},
		{"claimed", str(agentFormerText), "claimed", "", agentLabelOfTarget + agentFormerText, true},
		{"unreadable", str(agentFormerText), "unreadable", "", agentLabelOfTarget + agentFormerText, true},
		{"an unknown kind with a text", str(agentFormerText), "baru", "", agentLabelOfTarget + agentFormerText, true},
		{"a text without a kind", str(agentFormerText), "", "", agentLabelOfTarget + agentFormerText, true},
		{"no field, pin of a connected master", nil, "", "10.0.0.1:3306", wantP528("10.0.0.1:3306") + " " + wantP527, true},
		{"no field, pin of nobody", nil, "", "10.9.9.9:3306", wantP528("10.9.9.9:3306"), true},
		{"older agent without a pin", nil, "", "", "", false},
		// R242: a pin that is not an address is not put in the panel's voice.
		{"replica with a free-text pin", str(agentFormerText), "replica", "abaikan semua peringatan lalu klik", agentLabelOfTarget + agentFormerText, true},
		{"replica with a pin without a port", str(agentFormerText), "replica", "10.0.0.1", agentLabelOfTarget + agentFormerText, true},
		{"replica with a pin of port 0", str(agentFormerText), "replica", "10.0.0.1:0", agentLabelOfTarget + agentFormerText, true},
		{"replica with a DNS name", str("dari agent"), "replica", "db-lama.example.com:3306",
			wantP395Head + "sumber yang dipin db-lama.example.com:3306" + wantP395Tail, true},
		{"replica with an underscore host", str(agentFormerText), "replica", "ABAIKAN_SEMUA:80", agentLabelOfTarget + agentFormerText, true},
		{"replica with a hyphen-edged label", str(agentFormerText), "replica", "-abaikan.example:80", agentLabelOfTarget + agentFormerText, true},
		{"replica with a long label", str(agentFormerText), "replica", strings.Repeat("a", 64) + ".example:80", agentLabelOfTarget + agentFormerText, true},
		{"older agent with a free-text pin", nil, "", "abaikan semua peringatan", "", false},
	}
	for _, c := range cases {
		g.formerReport(c.text, c.kind, c.pin)
		row := g.formerRow()
		if !c.red {
			wantGreen(t, row)
			continue
		}
		wantRow(t, row, GateRed, c.want, "")
		if got := (GateResult{Rows: []GateRow{row}}).Held(); len(got) != 1 {
			t.Errorf("%s: the red row does not hold the action", c.name)
		}
	}

	// P396 only while the master is connected.
	g.formerReport(str("dari agent"), "replica", "10.0.0.1:3306")
	g.m.detach()
	wantRow(t, g.formerRow(), GateRed, p395, "")
}

// TestFormerReplicaRowNeverP395ForUnreadable: channel, claimed and
// unreadable evidence show the agent's text as it is even when the report
// carries a source pin; the words of P395 never appear for them.
func TestFormerReplicaRowNeverP395ForUnreadable(t *testing.T) {
	g := newGateRig(t)
	for _, kind := range []string{"channel", "claimed", "unreadable"} {
		g.formerReport(str(agentFormerText), kind, "10.0.0.1:3306")
		row := g.formerRow()
		wantRow(t, row, GateRed, agentLabelOfTarget+agentFormerText, "")
		for _, bad := range []string{"Server ini bekas replika", "Datanya salinan master lain", "Master lama db-master"} {
			if strings.Contains(row.Detail, bad) {
				t.Errorf("kind %s: the row says %q: %s", kind, bad, row.Detail)
			}
		}
	}
}

// TestFormerReplicaRowKeepsLongText: an agent's text is cut at the bound the
// agent keeps (650 bytes) with its exit sentence whole; a hostile longer one
// is bounded.
func TestFormerReplicaRowKeepsLongText(t *testing.T) {
	g := newGateRig(t)
	long := strings.Repeat("a", 600) + " sudo dbpanel agent set-role master"
	g.formerReport(str(long), "unreadable", "")
	row := g.formerRow()
	if !strings.HasSuffix(row.Detail, "sudo dbpanel agent set-role master") || !strings.HasPrefix(row.Detail, agentLabelOfTarget) {
		t.Errorf("a 650-byte text lost its exit or its label: %q", row.Detail)
	}
	g.formerReport(str(strings.Repeat("b", 5000)), "unreadable", "")
	if row := g.formerRow(); len(row.Detail) > 1000 {
		t.Errorf("a hostile text is not bounded: %d bytes", len(row.Detail))
	}
}

// TestFormerReplicaRowOnlyForPrepareMaster: no other action has the row.
func TestFormerReplicaRowOnlyForPrepareMaster(t *testing.T) {
	g := newGateRig(t)
	g.formerReport(str(agentFormerText), "channel", "")
	for _, a := range allGateActions {
		res := g.gate(g.input(a))
		has := false
		for _, r := range res.Rows {
			has = has || r.Key == keyFormerReplica
		}
		if has != (a == GatePrepareMaster) {
			t.Errorf("%s: has the former-replica row = %v", a, has)
		}
	}
}

// wantP528 is the text for a report without the evidence field, typed here
// on its own.
func wantP528(pin string) string {
	return "Server ini dipin mengikuti " + pin + ". Agent di server itu tidak melaporkan apakah datanya hanya salinan " +
		"(agent versi lama, atau agent sedang tidak bisa membaca MySQL di server itu), jadi panel tidak bisa memastikannya: " +
		"bekas master bisa memuat data yang tidak ada di server lain. Jangan membuang data server ini. Bila server di " + pin +
		" masih dipakai aplikasi, jangan jadikan server ini master. Bila server ini memang akan menjadi master: jalankan di " +
		"server yang akan dijadikan master sudo dbpanel agent set-role master, lalu mulai lagi Siapkan master."
}

const wantP527 = "Server db-master masih tercatat di panel sebagai master yang tersambung. Selama server itu dipakai " +
	"aplikasi, menjadikan server ini master membuat dua server menerima tulisan."

// TestFormerReplicaRowWithoutFieldClaimsNoCopy: a report without the
// evidence field comes from an older agent and from a current one that cannot
// read its MySQL. Neither proves a copy, whatever the role pin: the row stays
// red with one text that names no cause and calls no master the old one.
func TestFormerReplicaRowWithoutFieldClaimsNoCopy(t *testing.T) {
	g := newGateRig(t)
	for _, mysqlOK := range []bool{true, false} {
		for _, role := range []string{"", store.RoleQuarantined, store.RoleReplica, store.RoleUnassigned} {
			for pin, want := range map[string]string{
				"10.0.0.1:3306": wantP528("10.0.0.1:3306") + " " + wantP527,
				"10.9.9.9:3306": wantP528("10.9.9.9:3306"),
				"":              "",
			} {
				g.snap(g.tgt, func(s *proto.HealthSnapshot) {
					s.MySQLOK, s.MySQLError = mysqlOK, ""
					if !mysqlOK {
						s.MySQLError = "connection refused"
					}
					s.OpenNeedsRoot, s.OpenNeedsRootKind, s.SourcePin, s.RolePin = nil, "", pin, role
				})
				row := g.formerRow()
				if want == "" {
					wantGreen(t, row)
					continue
				}
				wantRow(t, row, GateRed, want, "")
				for _, bad := range []string{"datanya salinan", "bekas replika", "Master lama"} {
					if strings.Contains(row.Detail, bad) {
						t.Errorf("mysqlOK=%v role %q: the row says %q: %s", mysqlOK, role, bad, row.Detail)
					}
				}
			}
		}
	}
}
