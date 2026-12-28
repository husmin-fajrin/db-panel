package orchestrator

// approveShown approves the job as the form of its page as it is now does.
func approveShown(r *Runner, id string, ack JobAck) error {
	if j, steps, err := r.d.Store.GetJob(id); err == nil {
		ack.Shown = ApprovalFingerprint(j, steps)
	}
	return r.Approve(id, ack)
}
