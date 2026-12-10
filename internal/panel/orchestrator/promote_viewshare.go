package orchestrator

import (
	"context"
	"errors"
	"slices"
	"time"
)

// viewCall is one PromoteView of a master run for the page views before
// the password (PromoteViewShared); its fields are read after done is
// closed.
type viewCall struct {
	done chan struct{}
	at   time.Time // when it ended
	view PromoteView
	err  error
}

// promoteViewBound bounds one shared PromoteView as a whole: its fresh
// reports, the master's binary log read and the replicas' probes and
// reads each carry their own bound; this one only ends a view whose store
// reads hang.
const promoteViewBound = viewCheckTimeout + binlogTailTime + probeTimeout + otherReplicaReadTimeout

// PromoteViewShared is PromoteView for the consideration screen's views
// that come before the password (the page itself, and a POST refused
// before its token): their live reads (mysql.probeSource and mysql.status
// at each replica, mysql.binlogTail at the master) are shared per master,
// so a logged-in session without the password cannot fill the
// candidates' agent slots with them (audit N7). One view per master is in
// flight at a time, detached from the request (its own bounds apply, and
// a client that goes away does not end it); a view that meets it waits for
// it, as long as its own context lasts; a view ended less than viewReuse
// ago is shown again without a call; a view that failed is not kept.
// StartPromote and the other actions behind the password never come here:
// they read fresh with PromoteView.
func (r *Runner) PromoteViewShared(ctx context.Context, masterServerID int64) (PromoteView, error) {
	r.viewMu.Lock()
	c := r.viewCalls[masterServerID]
	running := false
	if c != nil {
		select {
		case <-c.done:
		default:
			running = true
		}
	}
	if c == nil || (!running && r.now().Sub(c.at) >= r.viewReuse) {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			r.viewMu.Unlock()
			return PromoteView{}, errors.New("panel sedang berhenti")
		}
		r.wg.Add(1)
		r.mu.Unlock()
		c = &viewCall{done: make(chan struct{})}
		if r.viewCalls == nil {
			r.viewCalls = make(map[int64]*viewCall)
		}
		r.viewCalls[masterServerID] = c
		go func() {
			defer r.wg.Done()
			vctx, cancel := context.WithTimeout(r.base, promoteViewBound)
			defer cancel()
			v, err := r.PromoteView(vctx, masterServerID)
			r.viewMu.Lock()
			c.view, c.err, c.at = v, err, r.now()
			if err != nil && r.viewCalls[masterServerID] == c {
				delete(r.viewCalls, masterServerID) // the next view reads again
			}
			r.viewMu.Unlock()
			close(c.done)
		}()
	}
	r.viewMu.Unlock()
	select {
	case <-c.done:
		return c.view.clone(), c.err
	case <-ctx.Done():
		return PromoteView{}, ctx.Err()
	}
}

// clone is v with its own slices, so that views shown from one shared read
// never share what a page might change.
func (v PromoteView) clone() PromoteView {
	v.Candidates = slices.Clone(v.Candidates)
	for i := range v.Candidates {
		v.Candidates[i].MissingDatabases = slices.Clone(v.Candidates[i].MissingDatabases)
		v.Candidates[i].Others = slices.Clone(v.Candidates[i].Others)
	}
	v.Unread = slices.Clone(v.Unread)
	v.Outside = slices.Clone(v.Outside)
	return v
}
