package orchestrator

// The longest each operation waits on agents inside the web request that
// calls it, summed from the bounds of its calls in the order it makes
// them. The web layer keeps such a request's write deadline past its wait,
// so the answer, a refusal included, still reaches the operator when an
// agent does not answer. Waits on startMu are not counted: nothing holds
// it across an agent call.
const (
	// WaitCall: one command bounded by callTimeout (StopReplica,
	// StartReplica, Relock, UnlockMaster, Connect, RefreshInventory,
	// SalvageDelete).
	WaitCall = callTimeout
	// WaitDetachStop: DetachReplica first reads the hold of an unfinished
	// promote whose candidate the server is (readPromoteHold: the agent
	// job's job.status and the candidate's mysql.status, each within
	// sentStatusRead; Task 23 N2), reads mysql.status again when the report
	// says MySQL is down, on a partial replica makes the check login
	// (mysql.status, mysql.ensureCheckAccount and, when that failed,
	// mysql.status again), sends mysql.stopReplica, mysql.resetReplica and
	// mysql.releaseRole (after whose refusal it reads a fresh report), and
	// drops the account on the master (mysql.dropReplicaAccount), one after
	// the other.
	WaitDetachStop = 2*sentStatusRead + 9*callTimeout
	// WaitUnlockPromote: UnlockPromoteLock stores the CA on the master
	// (peerCred → trustCAOn), sends mysql.unlockPromote (unlockTimeout,
	// callTimeout outside tests) and, on a refusal, reads the candidate.
	WaitUnlockPromote = 2*callTimeout + unlockCandidateRead
	// WaitRepoint: RepointNow may wait for the target lock, held by the
	// reconnect's own repoint of the same replica, then does the same
	// itself and records the replicas on the master. One repoint is: the
	// two login tests and the account's ensure, the three certificate
	// commands of a changed address, peerCred, mysql.repoint and the wait
	// for the verified link.
	waitOneRepoint = 3*callTimeout + 3*callTimeout + callTimeout + repointTimeout + defaultVerifyIOWait
	WaitRepoint    = 2*waitOneRepoint + recordReplicasTimeout
	// WaitPromoteView: PromoteView's fresh reports (in parallel), the
	// master's binary log tail, then the source probes (in parallel).
	WaitPromoteView = viewCheckTimeout + binlogTailTime + probeTimeout
	// WaitStartCreateReplica: a rebuild's old-master connections, its
	// approval (a second read for the code when it is missing) and the
	// cancel of a copy left from the last rebuild.
	WaitStartCreateReplica = directReadTimeout + 2*directReadTimeout + cancelTimeout
	// WaitApprove: Approve reads a rebuild's connections and approval as
	// StartCreateReplica does, without the cancel.
	WaitApprove = directReadTimeout + 2*directReadTimeout
	// WaitRetry: Retry of a rebuild waits as Approve does; Retry of a
	// promote reads the view of a planned one, the sent verdict (two
	// reads) and, when it proves the promote over, lifts the planned
	// lock (cancelTimeout + unlockTimeout); with the old master's read
	// (D16b) before a send beside a writable candidate.
	WaitRetry = max(WaitApprove, WaitPromoteView+3*sentStatusRead+cancelTimeout+callTimeout)
)

// WaitOpenMaster: OpenMaster reads both servers (2 × unlockCandidateRead),
// stores the CA on the master (peerCred), sends mysql.holdCandidate
// (callTimeout) and mysql.unlockPromote (unlockTimeout, callTimeout outside
// tests).
const WaitOpenMaster = 2*unlockCandidateRead + 2*callTimeout + callTimeout

// WaitContinueUnsent: ContinueUnsent reads both servers (2 ×
// unlockCandidateRead) and the consideration data (WaitPromoteView); what
// it starts afterwards runs on the job's own goroutine. It stays under the
// write deadline's default, so the route needs no entry of its own in the
// web layer's table (AgentWaitRoutes).
const WaitContinueUnsent = 2*unlockCandidateRead + WaitPromoteView
