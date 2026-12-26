package store

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

var accountAt = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

// accountRig is a topology with a master (server 1) and one replica.
type accountRig struct {
	s               *Store
	topo            Topology
	master, replica Server
}

func newAccountRig(t *testing.T) accountRig {
	t.Helper()
	s := openTemp(t)
	master, err := s.CreateServer("master")
	if err != nil {
		t.Fatal(err)
	}
	replica, err := s.CreateServer("replica")
	if err != nil {
		t.Fatal(err)
	}
	topo, err := s.CreateTopology(master.ID, "dbpanel_cek", nil, "10.0.0.1", 3306)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReplica(topo.ID, replica.ID, nil); err != nil {
		t.Fatal(err)
	}
	return accountRig{s: s, topo: topo, master: master, replica: replica}
}

// add writes a creating row for the rig's replica.
func (r accountRig) add(t *testing.T, name string) ReplicaAccount {
	t.Helper()
	a, err := r.s.AddReplicaAccount(ReplicaAccount{TopologyID: r.topo.ID, ServerID: r.replica.ID,
		ServerName: r.replica.Name, Name: name, Host: "10.0.0.5", PasswordEnc: []byte("sealed-" + name),
		AgentIP: "10.0.0.5", CreatedAt: accountAt})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (r accountRig) get(t *testing.T, id int64) ReplicaAccount {
	t.Helper()
	list, err := r.s.ReplicaAccounts(r.topo.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("account %d not listed", id)
	return ReplicaAccount{}
}

func (r accountRig) passwordIsNull(t *testing.T, id int64) bool {
	t.Helper()
	var null bool
	if err := r.s.db.QueryRow(`SELECT password_enc IS NULL FROM replica_accounts WHERE id = ?`, id).Scan(&null); err != nil {
		t.Fatal(err)
	}
	return null
}

func ids(list []ReplicaAccount) []int64 {
	var out []int64
	for _, a := range list {
		out = append(out, a.ID)
	}
	return out
}

func TestReplicaAccountLifecycle(t *testing.T) {
	r := newAccountRig(t)
	// The caller's state and bookkeeping are not taken over.
	a, err := r.s.AddReplicaAccount(ReplicaAccount{TopologyID: r.topo.ID, ServerID: r.replica.ID, ServerName: "replica",
		Name: "dbpanel_r2_a", Host: "10.0.0.5", PasswordEnc: []byte("x"), AgentIP: "10.0.0.6", CreatedAt: accountAt,
		State: AccountActive, EnsuredOn: 9, DroppedOn: 9, LastError: "x"})
	if err != nil {
		t.Fatal(err)
	}
	want := ReplicaAccount{ID: a.ID, TopologyID: r.topo.ID, ServerID: r.replica.ID, ServerName: "replica",
		Name: "dbpanel_r2_a", Host: "10.0.0.5", PasswordEnc: []byte("x"), State: AccountCreating,
		AgentIP: "10.0.0.6", CreatedAt: accountAt, ChangedAt: accountAt}
	if got := r.get(t, a.ID); !reflect.DeepEqual(a, want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("added = %+v\nlisted = %+v\nwant %+v", a, got, want)
	}
	if _, err := r.s.ActiveReplicaAccount(r.replica.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("active while creating: %v, want ErrNotFound", err)
	}
	later := accountAt.Add(time.Minute)
	if err := r.s.ActivateReplicaAccount(a.ID, later); err != nil {
		t.Fatal(err)
	}
	if err := r.s.ActivateReplicaAccount(a.ID, later.Add(time.Hour)); err != nil {
		t.Fatalf("activate an active account: %v", err)
	}
	if got := r.get(t, a.ID); got.State != AccountActive || !got.ChangedAt.Equal(later) {
		t.Fatalf("activated = %+v", got)
	}
	b := r.add(t, "dbpanel_r2_b")
	if err := r.s.ActivateReplicaAccount(b.ID, later); err != nil {
		t.Fatal(err)
	}
	if got, err := r.s.ActiveReplicaAccount(r.replica.ID); err != nil || got.ID != b.ID {
		t.Fatalf("newest active = %+v, %v; want %d", got, err, b.ID)
	}
	n, err := r.s.MarkOtherAccountsDrop(r.replica.ID, b.ID, later)
	if err != nil || n != 1 {
		t.Fatalf("MarkOtherAccountsDrop = %d, %v; want 1", n, err)
	}
	if got := r.get(t, a.ID); got.State != AccountDrop || got.PasswordEnc != nil || !r.passwordIsNull(t, a.ID) {
		t.Fatalf("other account = %+v", got)
	}
	if got := r.get(t, b.ID); got.State != AccountActive || got.PasswordEnc == nil {
		t.Fatalf("kept account = %+v", got)
	}
	// A dropped account never comes back.
	if err := r.s.ActivateReplicaAccount(a.ID, later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("activate a dropped account: %v, want ErrNotFound", err)
	}
	if got := r.get(t, a.ID); got.State != AccountDrop {
		t.Fatalf("dropped account = %+v", got)
	}
	for name, err := range map[string]error{
		"activate": r.s.ActivateReplicaAccount(999, later),
		"drop":     r.s.MarkAccountDrop(999, later),
		"ensured":  r.s.SetAccountEnsured(999, 1, later),
		"dropped":  r.s.SetAccountDropped(999, 1, later),
		"error":    r.s.SetAccountError(999, "x"),
		"debt":     r.s.SetReleaseDebt(999, "x"),
		"agent":    r.s.SetAgentIP(999, "x"),
		"address":  r.s.SetServerAddress(999, "x"),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a missing row: %v, want ErrNotFound", name, err)
		}
	}
}

func TestServerAccountFields(t *testing.T) {
	r := newAccountRig(t)
	id := r.replica.ID
	for _, err := range []error{r.s.SetAgentIP(id, "10.0.0.5"), r.s.SetReleaseDebt(id, "10.0.0.1:3306"), r.s.SetServerAddress(id, "db2.lan")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	srv, err := r.s.GetServer(id)
	if err != nil || srv.AgentIP != "10.0.0.5" || srv.ReleaseDebt != "10.0.0.1:3306" || srv.Address != "db2.lan" {
		t.Fatalf("server = %+v, %v", srv, err)
	}
	if err := r.s.SetReleaseDebt(id, ""); err != nil {
		t.Fatal(err)
	}
	if srv, err = r.s.GetServer(id); err != nil || srv.ReleaseDebt != "" {
		t.Fatalf("cleared debt = %q, %v", srv.ReleaseDebt, err)
	}
}

func TestAccountDebtsFollowCurrentMaster(t *testing.T) {
	r := newAccountRig(t)
	active, dropped := r.add(t, "dbpanel_r2_a"), r.add(t, "dbpanel_r2_b")
	for _, err := range []error{
		r.s.ActivateReplicaAccount(active.ID, accountAt),
		r.s.SetAccountError(active.ID, "belum bisa"),
		r.s.SetAccountEnsured(active.ID, r.master.ID, accountAt),
		r.s.MarkAccountDrop(dropped.ID, accountAt),
		r.s.SetAccountError(dropped.ID, "belum bisa"),
		r.s.SetAccountDropped(dropped.ID, r.master.ID, accountAt),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// A success forgets the error of the attempts before it.
	if a, d := r.get(t, active.ID), r.get(t, dropped.ID); a.EnsuredOn != r.master.ID || d.DroppedOn != r.master.ID || a.LastError != "" || d.LastError != "" {
		t.Fatalf("rows = %+v, %+v", a, d)
	}
	ensure, drop, err := r.s.AccountDebts(r.topo.ID)
	if err != nil || len(ensure) != 0 || len(drop) != 0 {
		t.Fatalf("debts on the master that has them = %v, %v, %v", ids(ensure), ids(drop), err)
	}
	if err := r.s.SwapMaster(r.topo.ID, r.master.ID, r.replica.ID, "10.0.0.5", 3306, "", accountAt); err != nil {
		t.Fatal(err)
	}
	ensure, drop, err = r.s.AccountDebts(r.topo.ID)
	if err != nil || !reflect.DeepEqual(ids(ensure), []int64{active.ID}) || !reflect.DeepEqual(ids(drop), []int64{dropped.ID}) {
		t.Fatalf("debts after SwapMaster = %v, %v, %v", ids(ensure), ids(drop), err)
	}
	if string(ensure[0].PasswordEnc) != "sealed-dbpanel_r2_a" || drop[0].PasswordEnc != nil {
		t.Fatalf("debt passwords = %q, %q", ensure[0].PasswordEnc, drop[0].PasswordEnc)
	}
}

func TestCreatingRowIsNeverADebt(t *testing.T) {
	r := newAccountRig(t)
	r.add(t, "dbpanel_r2_a")
	for range 2 {
		ensure, drop, err := r.s.AccountDebts(r.topo.ID)
		if err != nil || len(ensure) != 0 || len(drop) != 0 {
			t.Fatalf("debts = %v, %v, %v", ids(ensure), ids(drop), err)
		}
		if err := r.s.SwapMaster(r.topo.ID, r.master.ID, r.replica.ID, "10.0.0.5", 3306, "", accountAt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMarkDropForgetsPassword(t *testing.T) {
	r := newAccountRig(t)
	creating, active := r.add(t, "dbpanel_r2_a"), r.add(t, "dbpanel_r2_b")
	if err := r.s.ActivateReplicaAccount(active.ID, accountAt); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{creating.ID, active.ID} {
		later := accountAt.Add(time.Minute)
		for _, at := range []time.Time{later, later.Add(time.Hour)} { // a second mark changes nothing
			if err := r.s.MarkAccountDrop(id, at); err != nil {
				t.Fatal(err)
			}
		}
		got := r.get(t, id)
		if got.State != AccountDrop || got.PasswordEnc != nil || !got.ChangedAt.Equal(later) || !r.passwordIsNull(t, id) {
			t.Fatalf("after MarkAccountDrop = %+v", got)
		}
	}
}

func TestDropCreatingAccountNeverTouchesActive(t *testing.T) {
	r := newAccountRig(t)
	active, creating := r.add(t, "dbpanel_r2_a"), r.add(t, "dbpanel_r2_b")
	if err := r.s.ActivateReplicaAccount(active.ID, accountAt); err != nil {
		t.Fatal(err)
	}
	ok, err := r.s.DropCreatingAccount(active.ID, accountAt.Add(time.Minute))
	if err != nil || ok {
		t.Fatalf("DropCreatingAccount(active) = %v, %v; want false", ok, err)
	}
	if got := r.get(t, active.ID); got.State != AccountActive || string(got.PasswordEnc) != "sealed-dbpanel_r2_a" || !got.ChangedAt.Equal(accountAt) {
		t.Fatalf("active row = %+v", got)
	}
	ok, err = r.s.DropCreatingAccount(creating.ID, accountAt.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("DropCreatingAccount(creating) = %v, %v; want true", ok, err)
	}
	if got := r.get(t, creating.ID); got.State != AccountDrop || got.PasswordEnc != nil || !r.passwordIsNull(t, creating.ID) {
		t.Fatalf("creating row = %+v", got)
	}
}

func TestDetachReplicaRowAtomic(t *testing.T) {
	for _, quarantined := range []bool{false, true} {
		r := newAccountRig(t)
		creating, active := r.add(t, "dbpanel_r2_a"), r.add(t, "dbpanel_r2_b")
		if err := r.s.ActivateReplicaAccount(active.ID, accountAt); err != nil {
			t.Fatal(err)
		}
		wantRole := RoleUnassigned
		if quarantined {
			wantRole = RoleQuarantined
			if err := r.s.SetServerRole(r.replica.ID, RoleQuarantined); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.s.DetachReplicaRow(r.replica.ID, "10.0.0.1:3306", accountAt); err != nil {
			t.Fatal(err)
		}
		if _, err := r.s.GetReplicaByServer(r.replica.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("replica row: %v, want ErrNotFound", err)
		}
		for _, id := range []int64{creating.ID, active.ID} {
			if got := r.get(t, id); got.State != AccountDrop || got.PasswordEnc != nil || !r.passwordIsNull(t, id) {
				t.Fatalf("account after detach = %+v", got)
			}
		}
		srv, err := r.s.GetServer(r.replica.ID)
		if err != nil || srv.Role != wantRole || srv.ReleaseDebt != "10.0.0.1:3306" {
			t.Fatalf("server after detach = %+v, %v; want role %s", srv, err, wantRole)
		}
	}

	// Without a replica row nothing changes.
	r := newAccountRig(t)
	active := r.add(t, "dbpanel_r2_a")
	if err := r.s.ActivateReplicaAccount(active.ID, accountAt); err != nil {
		t.Fatal(err)
	}
	if err := r.s.RemoveReplica(r.replica.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetServerRole(r.replica.ID, RoleReplica); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DetachReplicaRow(r.replica.ID, "10.0.0.1:3306", accountAt); !errors.Is(err, ErrNotFound) {
		t.Fatalf("detach without a row: %v, want ErrNotFound", err)
	}
	if got := r.get(t, active.ID); got.State != AccountActive || got.PasswordEnc == nil {
		t.Fatalf("account = %+v", got)
	}
	srv, err := r.s.GetServer(r.replica.ID)
	if err != nil || srv.Role != RoleReplica || srv.ReleaseDebt != "" {
		t.Fatalf("server = %+v, %v", srv, err)
	}
}

// A detach that owes nothing does not forget an earlier debt.
func TestDetachReplicaRowKeepsDebt(t *testing.T) {
	r := newAccountRig(t)
	if err := r.s.SetReleaseDebt(r.replica.ID, "10.0.0.9:3306"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DetachReplicaRow(r.replica.ID, "", accountAt); err != nil {
		t.Fatal(err)
	}
	srv, err := r.s.GetServer(r.replica.ID)
	if err != nil || srv.ReleaseDebt != "10.0.0.9:3306" {
		t.Fatalf("debt = %q, %v", srv.ReleaseDebt, err)
	}
}

// A failure in a later statement of the detach undoes the earlier ones.
func TestDetachReplicaRowRollsBack(t *testing.T) {
	r := newAccountRig(t)
	a := r.add(t, "dbpanel_r2_a")
	if _, err := r.s.db.Exec(`CREATE TRIGGER no_debt BEFORE UPDATE OF release_debt ON servers
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DetachReplicaRow(r.replica.ID, "10.0.0.1:3306", accountAt); err == nil {
		t.Fatal("detach succeeded")
	}
	if _, err := r.s.GetReplicaByServer(r.replica.ID); err != nil {
		t.Fatalf("replica row: %v", err)
	}
	if got := r.get(t, a.ID); got.State != AccountCreating || got.PasswordEnc == nil {
		t.Fatalf("account = %+v", got)
	}
	srv, err := r.s.GetServer(r.replica.ID)
	if err != nil || srv.Role != RoleReplica {
		t.Fatalf("server = %+v, %v", srv, err)
	}
}

func TestAccountRowSurvivesServerDelete(t *testing.T) {
	r := newAccountRig(t)
	a := r.add(t, "dbpanel_r2_a")
	if err := r.s.DetachReplicaRow(r.replica.ID, "", accountAt); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DeleteServer(r.replica.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, a.ID); got.ServerID != r.replica.ID || got.ServerName != "replica" || got.State != AccountDrop {
		t.Fatalf("row after server delete = %+v", got)
	}
	// The topology's rows go with the topology.
	if err := r.s.DeleteServer(r.master.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := r.s.db.QueryRow(`SELECT COUNT(*) FROM replica_accounts`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows after the topology is gone = %d, %v", n, err)
	}
}

func TestAccountNameUnique(t *testing.T) {
	r := newAccountRig(t)
	a := r.add(t, "dbpanel_r2_a")
	if err := r.s.MarkAccountDrop(a.ID, accountAt); err != nil {
		t.Fatal(err)
	}
	// A dropped name is not reused either.
	if _, err := r.s.AddReplicaAccount(ReplicaAccount{TopologyID: r.topo.ID, ServerID: r.replica.ID, ServerName: "replica",
		Name: "dbpanel_r2_a", Host: "10.0.0.5", PasswordEnc: []byte("x")}); err == nil {
		t.Fatal("second account with the same name accepted")
	}
	list, err := r.s.ReplicaAccounts(r.topo.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("accounts = %v, %v", ids(list), err)
	}
}

// An ensure that lands after the drop was paid brings the debt back.
func TestLateEnsureRevivesDropDebt(t *testing.T) {
	r := newAccountRig(t)
	a := r.add(t, "dbpanel_r2_a")
	m := r.master.ID
	for _, err := range []error{
		r.s.MarkAccountDrop(a.ID, accountAt),
		r.s.SetAccountDropped(a.ID, m, accountAt),
		r.s.SetAccountError(a.ID, "belum bisa"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// An ensure on another server says nothing about this master's drop.
	if err := r.s.SetAccountEnsured(a.ID, m+100, accountAt); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, a.ID); got.DroppedOn != m {
		t.Fatalf("after an ensure elsewhere = %+v", got)
	}
	if err := r.s.SetAccountError(a.ID, "belum bisa"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetAccountEnsured(a.ID, m, accountAt); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, a.ID); got.State != AccountDrop || got.EnsuredOn != m || got.DroppedOn != 0 || got.LastError != "belum bisa" {
		t.Fatalf("after the late ensure = %+v", got)
	}
	_, drop, err := r.s.AccountDebts(r.topo.ID)
	if err != nil || !reflect.DeepEqual(ids(drop), []int64{a.ID}) {
		t.Fatalf("drop debts = %v, %v", ids(drop), err)
	}
}

// A drop recorded before a row was marked for dropping hides no debt.
func TestMarkDropForgetsEarlierDrop(t *testing.T) {
	for name, mark := range map[string]func(accountRig, int64) error{
		"mark": func(r accountRig, id int64) error { return r.s.MarkAccountDrop(id, accountAt) },
		"creating": func(r accountRig, id int64) error {
			_, err := r.s.DropCreatingAccount(id, accountAt)
			return err
		},
		"others": func(r accountRig, _ int64) error {
			_, err := r.s.MarkOtherAccountsDrop(r.replica.ID, 0, accountAt)
			return err
		},
		"detach": func(r accountRig, _ int64) error { return r.s.DetachReplicaRow(r.replica.ID, "", accountAt) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newAccountRig(t)
			a := r.add(t, "dbpanel_r2_a")
			if err := r.s.SetAccountDropped(a.ID, r.master.ID, accountAt); err != nil {
				t.Fatal(err)
			}
			if err := mark(r, a.ID); err != nil {
				t.Fatal(err)
			}
			_, drop, err := r.s.AccountDebts(r.topo.ID)
			if err != nil || !reflect.DeepEqual(ids(drop), []int64{a.ID}) || drop[0].DroppedOn != 0 {
				t.Fatalf("drop debts = %+v, %v", drop, err)
			}
			// Marking a row already marked keeps the drop paid since.
			if err := r.s.SetAccountDropped(a.ID, r.master.ID, accountAt); err != nil {
				t.Fatal(err)
			}
			if err := r.s.MarkAccountDrop(a.ID, accountAt); err != nil {
				t.Fatal(err)
			}
			if got := r.get(t, a.ID); got.DroppedOn != r.master.ID {
				t.Fatalf("second mark = %+v", got)
			}
		})
	}
}

// Account operations stay on their own server and topology.
func TestAccountOperationsStayInScope(t *testing.T) {
	// scope is a rig with an active account for its replica, then one for
	// a second replica of the same topology and one in a second topology,
	// both newer.
	scope := func(t *testing.T) (r accountRig, own ReplicaAccount, others []ReplicaAccount, otherTopo int64) {
		t.Helper()
		r = newAccountRig(t)
		server := func(name string) Server {
			srv, err := r.s.CreateServer(name)
			if err != nil {
				t.Fatal(err)
			}
			return srv
		}
		replica2, master2, replica3 := server("replica2"), server("master2"), server("replica3")
		topo2, err := r.s.CreateTopology(master2.ID, "dbpanel_cek", nil, "10.0.1.1", 3306)
		if err != nil {
			t.Fatal(err)
		}
		active := func(topologyID int64, srv Server, name string) ReplicaAccount {
			a, err := r.s.AddReplicaAccount(ReplicaAccount{TopologyID: topologyID, ServerID: srv.ID, ServerName: srv.Name,
				Name: name, Host: "10.0.0.5", PasswordEnc: []byte("sealed-" + name), CreatedAt: accountAt})
			if err != nil {
				t.Fatal(err)
			}
			if err := r.s.ActivateReplicaAccount(a.ID, accountAt); err != nil {
				t.Fatal(err)
			}
			return a
		}
		for _, c := range []struct {
			topo int64
			srv  Server
		}{{r.topo.ID, replica2}, {topo2.ID, replica3}} {
			if _, err := r.s.AddReplica(c.topo, c.srv.ID, nil); err != nil {
				t.Fatal(err)
			}
		}
		own = active(r.topo.ID, r.replica, "own")
		others = []ReplicaAccount{active(r.topo.ID, replica2, "other-server"), active(topo2.ID, replica3, "other-topology")}
		return r, own, others, topo2.ID
	}
	untouched := func(t *testing.T, r accountRig, others []ReplicaAccount) {
		t.Helper()
		for _, a := range others {
			got, err := r.s.ActiveReplicaAccount(a.ServerID)
			if err != nil || got.ID != a.ID || string(got.PasswordEnc) != "sealed-"+a.Name {
				t.Errorf("account %s = %+v, %v; want active with its password", a.Name, got, err)
			}
		}
	}

	t.Run("detach", func(t *testing.T) {
		r, _, others, _ := scope(t)
		if err := r.s.DetachReplicaRow(r.replica.ID, "", accountAt); err != nil {
			t.Fatal(err)
		}
		untouched(t, r, others)
	})
	t.Run("mark others", func(t *testing.T) {
		r, own, others, _ := scope(t)
		n, err := r.s.MarkOtherAccountsDrop(r.replica.ID, own.ID, accountAt)
		if err != nil || n != 0 {
			t.Errorf("MarkOtherAccountsDrop = %d, %v; want 0", n, err)
		}
		untouched(t, r, others)
	})
	t.Run("active", func(t *testing.T) {
		r, own, _, _ := scope(t)
		if got, err := r.s.ActiveReplicaAccount(r.replica.ID); err != nil || got.ID != own.ID {
			t.Errorf("active = %+v, %v; want %d", got, err, own.ID)
		}
	})
	t.Run("debts", func(t *testing.T) {
		r, own, others, _ := scope(t)
		ensure, drop, err := r.s.AccountDebts(r.topo.ID)
		if err != nil || !reflect.DeepEqual(ids(ensure), []int64{own.ID, others[0].ID}) || len(drop) != 0 {
			t.Errorf("debts = %v, %v, %v", ids(ensure), ids(drop), err)
		}
	})
	t.Run("list", func(t *testing.T) {
		r, own, others, topo2 := scope(t)
		for topo, want := range map[int64][]int64{r.topo.ID: {own.ID, others[0].ID}, topo2: {others[1].ID}} {
			list, err := r.s.ReplicaAccounts(topo)
			if err != nil || !reflect.DeepEqual(ids(list), want) {
				t.Errorf("topology %d = %v, %v; want %v", topo, ids(list), err, want)
			}
		}
	})
}

func TestAccountUnsettledUntil(t *testing.T) {
	s := openTemp(t)
	srv, err := s.CreateServer("m")
	if err != nil {
		t.Fatal(err)
	}
	topo, err := s.CreateTopology(srv.ID, "dbpanel_repl", []byte("x"), "10.0.0.1", 3306)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.AddReplicaAccount(ReplicaAccount{TopologyID: topo.ID, ServerID: 9, ServerName: "r", Name: "n", Host: "10.0.0.2"})
	if err != nil || !a.UnsettledUntil.IsZero() {
		t.Fatalf("new row = %+v, %v", a, err)
	}
	until := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	read := func() ReplicaAccount {
		t.Helper()
		rows, err := s.ReplicaAccounts(topo.ID)
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return rows[0]
	}
	if err := s.SetAccountUnsettled(a.ID, until); err != nil {
		t.Fatal(err)
	}
	// Marking the account for dropping keeps it.
	if err := s.MarkAccountDrop(a.ID, until); err != nil {
		t.Fatal(err)
	}
	if got := read().UnsettledUntil; !got.Equal(until) {
		t.Errorf("unsettled_until = %v", got)
	}
	if err := s.SetAccountUnsettled(a.ID, time.Time{}); err != nil || !read().UnsettledUntil.IsZero() {
		t.Errorf("cleared = %v, %v", read().UnsettledUntil, err)
	}
}

// The unproven candidate of a sent promote keeps the master it may have
// replaced, and a debt keeps its last payment error; clearing the debt
// clears both.
func TestReleaseDebtCandidateAndError(t *testing.T) {
	r := newAccountRig(t)
	id := r.replica.ID
	debtOf := func() (string, int64, string) {
		t.Helper()
		srv, err := r.s.GetServer(id)
		if err != nil {
			t.Fatal(err)
		}
		return srv.ReleaseDebt, srv.ReleaseDebtMaster, srv.ReleaseDebtError
	}
	if err := r.s.DetachUnprovenCandidateRow(id, "10.0.0.1:3306", 7, accountAt); err != nil {
		t.Fatal(err)
	}
	if d, m, e := debtOf(); d != "10.0.0.1:3306" || m != 7 || e != "" {
		t.Fatalf("debt = %q, %d, %q", d, m, e)
	}
	if _, err := r.s.GetReplicaByServer(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replica row: %v", err)
	}
	if err := r.s.SetReleaseDebtError(id, "ditolak"); err != nil {
		t.Fatal(err)
	}
	if _, _, e := debtOf(); e != "ditolak" {
		t.Fatalf("error = %q", e)
	}
	if err := r.s.SetReleaseDebt(id, ""); err != nil {
		t.Fatal(err)
	}
	if d, m, e := debtOf(); d != "" || m != 0 || e != "" {
		t.Fatalf("cleared debt = %q, %d, %q", d, m, e)
	}
}

// A debt closed because the released candidate became master keeps the old
// master it names; a later role given by the panel forgets it, one that is
// still owed does not.
func TestReleaseDebtBecameMaster(t *testing.T) {
	r := newAccountRig(t)
	id := r.replica.ID
	get := func() Server {
		t.Helper()
		srv, err := r.s.GetServer(id)
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	if err := r.s.DetachUnprovenCandidateRow(id, "10.0.0.1:3306", 7, accountAt); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.AddReplica(r.topo.ID, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.ReleaseDebtMaster != 7 {
		t.Fatalf("a row added while the debt is owed: %+v", got)
	}
	if err := r.s.RemoveReplica(id); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetReleaseDebtError(id, "x"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.CloseReleaseDebtKeepMaster(id); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.ReleaseDebt != "" || got.ReleaseDebtError != "" || got.ReleaseDebtMaster != 7 {
		t.Fatalf("closed = %+v", got)
	}
	if _, err := r.s.AddReplica(r.topo.ID, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.ReleaseDebtMaster != 0 {
		t.Fatalf("after a new role: %+v", got)
	}
}
