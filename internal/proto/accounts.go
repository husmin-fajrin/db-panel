package proto

import "net/netip"

// Per-replica replication accounts on a master: mysql.ensureReplicaAccount,
// mysql.dropReplicaAccount and mysql.replicaAccounts.

// EnsureReplicaAccountParams are the parameters of
// mysql.ensureReplicaAccount. Host is the one IP address the replica
// connects from (UsableAccountIP).
type EnsureReplicaAccountParams struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Password string `json:"password"`
}

// EnsureReplicaAccountResult is its answer: Created is false when the
// account was there already, in the same shape.
type EnsureReplicaAccountResult struct {
	Created bool `json:"created"`
}

// DropReplicaAccountParams are the parameters of mysql.dropReplicaAccount.
type DropReplicaAccountParams struct {
	Name string `json:"name"`
}

// DropReplicaAccountResult is its answer.
type DropReplicaAccountResult struct {
	Killed    int `json:"killed"`
	Remaining int `json:"remaining"` // sessions still there when the wait ended
}

// ReplicaAccount is one row of mysql.user of a per-replica account.
// ShapeOK: it is exactly what mysql.ensureReplicaAccount makes.
type ReplicaAccount struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	Sessions int    `json:"sessions"`
	ShapeOK  bool   `json:"shape_ok"`
}

// ReplicaAccountsResult is the answer of mysql.replicaAccounts.
type ReplicaAccountsResult struct {
	Accounts []ReplicaAccount `json:"accounts"`
}

// Fixed words of agent refusals the panel recognises.
const (
	PhraseAccountDiffers = "sudah ada di master dengan alamat, hak, atau aturan TLS yang berbeda" // P537
	PhraseAccountBlocked = "MySQL menahan perubahan akun"                                         // P565
	PhraseNoChannel      = "tidak ada pengaturan replikasi di server ini"                         // P558
	PhraseOtherSource    = "bukan sumber yang dipin"                                              // P566
)

// SetReplicationAccountParams are the parameters of
// mysql.setReplicationAccount, run on a replica: the channel's new account and
// the CA file (a path on this server) its source's certificate is verified
// against. The source and the filter stay. The answer is a ReplicaStatus; OK
// does not prove the login: a wrong password shows in the receiver's status
// (Connecting, its errno), not as an error of the command.
type SetReplicationAccountParams struct {
	User     string `json:"user"`
	Password string `json:"password"`
	SSLCA    string `json:"ssl_ca"`
}

// UsableAccountIP is the one address rule of a replica account, for the
// panel and the agent: host is one literal IP address, returned unmapped and
// canonical (the only form MySQL matches a client against). A name, a
// pattern, a netmask, a zone, a loopback, unspecified or multicast address
// is not usable.
func UsableAccountIP(host string) (ip string, ok bool) {
	a, err := netip.ParseAddr(host)
	if err != nil || a.Zone() != "" {
		return "", false
	}
	a = a.Unmap()
	if a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() {
		return "", false
	}
	return a.String(), true
}

// TestSourceLoginParams are the parameters of mysql.testSourceLogin: from
// this server, log in to the replication source over TLS verified against
// CAPEM (the CA itself, not a path on this server).
type TestSourceLoginParams struct {
	Source       PeerCred `json:"source"` // host, port, check login; SSLCA (a path) and Verify are not read
	CAPEM        string   `json:"ca_pem"`
	TestUser     string   `json:"test_user,omitempty"`
	TestPassword string   `json:"test_password,omitempty"`
}

// TestSourceLoginResult is its answer.
type TestSourceLoginResult struct {
	LocalAddr string `json:"local_addr"` // this end of the connection, one IP
	// SeenHost is the host part of USER() exactly as the source says it. It
	// is not always an IP: a source that looks names up and finds one for
	// this server says the name.
	SeenHost   string `json:"seen_host"`
	ServerUUID string `json:"server_uuid"`
	TestOK     bool   `json:"test_ok"`
	TestErrno  int    `json:"test_errno,omitempty"`
	TestError  string `json:"test_error,omitempty"` // cut, never the password
}
