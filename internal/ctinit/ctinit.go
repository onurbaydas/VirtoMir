// Package ctinit is the first process (PID 1) of an application container (#65). The
// command-line client, a static binary, is copied into the container and runs it: it starts
// the image's program with its user, environment and folder, keeps its output, collects
// orphaned processes, passes signals on and restarts the program when asked to.
package ctinit

// Where the container finds VirtoMir's files.
const (
	Dir     = "/.virtomir"
	Path    = Dir + "/init"
	Spec    = Dir + "/run.json"
	Log     = Dir + "/log"
	LogKeep = 10 << 20 // bytes of output kept in Log; as much again in Log.1
)

// Restart says when the program is started again.
const (
	RestartNo        = "no"
	RestartOnFailure = "on-failure"
	RestartAlways    = "always"
)

// Run is what to run (run.json).
type Run struct {
	Args    []string `json:"args"`
	Env     []string `json:"env"`
	Dir     string   `json:"dir"`
	UID     int      `json:"uid"`
	GID     int      `json:"gid"`
	Groups  []int    `json:"groups,omitempty"`
	Stop    int      `json:"stop,omitempty"` // the signal that ends it (0 = SIGTERM)
	Restart string   `json:"restart,omitempty"`
}
