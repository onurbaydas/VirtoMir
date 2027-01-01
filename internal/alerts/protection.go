package alerts

// Protection raises the backup alert when a machine's continuous protection fails (once, until
// resolved); nil resolves it. It is an alert of its own, which a good backup does not resolve.
func (e *Engine) Protection(machineUUID, machine string, err error) {
	e.backupResult(machineUUID+"/journal", machine, "Continuous protection of "+machine, err)
}
