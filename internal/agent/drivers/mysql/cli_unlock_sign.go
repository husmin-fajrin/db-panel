package mysql

import (
	"context"
	"errors"
)

// Root's unlock-master under the master's unlock sign (review W5 U1). The CLI
// is another process than the agent, so it cannot take promoteMu; it takes
// the sign and then, for the lock file, the flock, the same order as the
// agent's openUnderSign and openMasterWrites (promoteMu, sign, flock). The
// order holds across the two processes because neither ever waits for a
// sign (GET_LOCK(sign, 0)): the only waits are on the flock, and nothing that
// holds the flock waits for a sign, so no cycle can form. promoteMu is the
// agent's alone and is never waited on by the CLI.

// CLIUnlockSign is signPromoteUnlock held by root's unlock-master on this
// server, on a MySQL session of its own.
type CLIUnlockSign struct {
	s     *signConn
	admin *adminSession // second session, opened with the sign; nil when it could not be
}

// TakeCLIUnlockSign takes signPromoteUnlock on h without waiting. When
// another session holds it, held is true and holder is that session's
// connection id as texts give it ("tidak diketahui" when it could not be
// read); nothing is held then. err is any other failure, with nothing held.
func TakeCLIUnlockSign(ctx context.Context, h Host) (sign *CLIUnlockSign, holder string, held bool, err error) {
	s, err := takeUnlockSign(ctx, h, signPromoteUnlock)
	var he signHeldError
	if errors.As(err, &he) {
		return nil, holderText(he.Holder), true, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	return &CLIUnlockSign{s: s, admin: hostAdminOrNil(ctx, h)}, "", false, nil
}

// OpenWrites is OpenWrites on the session that holds the sign: both flags
// stored OFF while the sign is held.
func (c *CLIUnlockSign) OpenWrites(ctx context.Context) error {
	return OpenWrites(ctx, c.s.Conn(), c.admin, waitOpenWrites)
}

// Close gives the sign up and ends its session; a nil sign is a no-op.
func (c *CLIUnlockSign) Close() {
	if c != nil {
		c.admin.Close()
		c.s.Close()
	}
}
