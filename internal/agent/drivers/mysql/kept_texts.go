package mysql

// KeptLockReasons are the guard's reasons for keeping a promote lock, built
// by the builders it uses, with their values filled with examples: the
// panel's tests check that its notice leaves the button names in them.
func KeptLockReasons() []string {
	const key, readAt = "10.0.0.2:3306", "10.0.0.2:3306"
	hosts := []string{"10.0.0.3:3306", "10.0.0.4:3306"}
	l := PromoteLock{Candidate: key, CandidateUUID: "3e11fa47-71ca-11e1-9e33-c80aa9429562", ClaimRule: 1}
	claimed, old := l, l
	claimed.Claimed, old.ClaimRule = true, 0
	out := []string{
		textCandidateOpening("kandidat", key, readAt, 12),
		candidateSetUnknownText(key, readAt, "dipertahankan"),
		keptOwnText(key, readAt, "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"),
		candidateUnreachableReason(PeerState{Err: "dial tcp 10.0.0.2:3306: connect: connection refused"}),
		unansweredKeptText([]unansweredVerdict{{Key: key, Fill: textUnansweredWritable}}),
	}
	for _, lock := range []PromoteLock{l, claimed, old} {
		out = append(out,
			candidateAppsLockedText(key, readAt)+guardTail(lock, keptAppsLockedTail(lock)),
			listedWritableNoOwnText(hosts, maxReasonHosts, "dipertahankan")+guardTail(lock, textListedWritableGuardTail),
			listedAppsLockedText(hosts, maxReasonHosts)+guardTail(lock, textListedAppsGuardTail))
	}
	return out
}
