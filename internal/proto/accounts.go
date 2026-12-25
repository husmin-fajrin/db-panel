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
)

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
