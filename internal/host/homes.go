package host

import (
	"cmp"

	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

func startAuthors(st hostapi.Start) []hostapi.Author {
	as := []hostapi.Author{st.Task.From}
	if st.FollowUp != nil {
		as = append(as, st.FollowUp.From)
		for _, rm := range st.FollowUp.Remarks {
			as = append(as, rm.From)
		}
	}
	if st.Returned != nil {
		if st.Returned.From.Role != "" {
			as = append(as, st.Returned.From)
		}
		for _, rm := range st.Returned.Remarks {
			as = append(as, rm.From)
		}
	}
	return as
}

func ownerOnly(as []hostapi.Author) bool {
	for _, a := range as {
		if a.Role != roleOwner {
			return false
		}
	}
	return true
}

func homeClass(as []hostapi.Author) string {
	if ownerOnly(as) {
		return hoststate.HomeOwner
	}
	return hoststate.HomeShared
}

func (r *runner) homeKey() (hoststate.HomeKey, error) {
	key := hoststate.HomeKey{Runtime: r.rt.Spec.ID, Agent: cmp.Or(r.rec.Agent, "none"), Task: r.start.Task.ID}
	if r.ask == nil {
		key.Class = homeClass(startAuthors(r.start))
		return key, nil
	}

	asker := r.start.Task.From
	found, ok, err := r.opts.Dir.FindHomeSession(key.Runtime, key.Agent, key.Task, r.start.Resume.Session)
	switch {
	case err != nil:
		return hoststate.HomeKey{}, err
	case ok && found.Class == hoststate.HomeOwner && asker.Role != roleOwner:
		return hoststate.HomeKey{}, failf(textNoReopen)
	case ok:
		return found, nil
	}
	key.Class = homeClass([]hostapi.Author{asker})
	return key, nil
}

func (r *runner) sameWay(session string) bool {
	r.mu.Lock()
	key := r.taskHome
	r.mu.Unlock()
	if !r.protected || key.Task == "" {
		return true
	}

	way, known, err := r.opts.Dir.HomeSessionWay(key, session)
	if err != nil {
		r.log.Warn("could not read the session's payment", "err", err)
		return true
	}
	if !known {
		return true
	}
	// a session recorded before the ChatGPT way existed paid with the key
	return runtimes.Payment(cmp.Or(way, string(runtimes.PaymentKey))) == cmp.Or(r.way, runtimes.PaymentKey)
}

func (r *runner) recordHomeSession() {
	r.mu.Lock()
	key := r.taskHome
	r.mu.Unlock()
	if !r.protected || key.Task == "" {
		return
	}
	if err := r.opts.Dir.AddHomeSession(key, r.sessionID, string(r.way)); err != nil {
		r.log.Warn("could not record the session in the program home", "err", err)
	}
}
