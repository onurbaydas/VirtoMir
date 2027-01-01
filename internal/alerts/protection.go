package alerts

// Protection raises the backup alert when a machine's continuous protection fails (once, until
// resolved); nil resolves it. It is an alert of its own, which a good backup does not resolve.
func (e *Engine) Protection(machineUUID, machine string, err error) {
	e.backupResult(machineUUID+"/journal", machine, "Continuous protection of "+machine, err)
}

// ProtectionCopy is the same for the copy of a journal on another host.
func (e *Engine) ProtectionCopy(machineUUID, machine string, err error) {
	e.backupResult(machineUUID+"/journal-copy", machine, "The copy of "+machine+"'s journal on another host", err)
}
