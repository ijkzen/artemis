package agent

// ForgetSessionTrackers drops the memory-only read-before-write file records
// for the given deleted sessions. After this call those files no longer count
// as read, so a write or edit must read them again. A nil runtime, a nil tool
// runtime, or a nil tracker is a no-op.
func (r *Runtime) ForgetSessionTrackers(sessionIDs []string) {
	if r == nil || r.opts.Tools == nil {
		return
	}
	tracker := r.opts.Tools.Tracker()
	if tracker == nil {
		return
	}
	tracker.DeleteSessions(sessionIDs)
}
