package agent

import "fmt"

// Profile is a named agent command. One wist daemon runs one agent
// process per profile its clients use.
type Profile struct {
	Name    string
	Command []string // executable and arguments, run without a shell
	// TowaSocket makes the agent a towa daemon on this unix socket:
	// wist connects to it, starting "<command> serve" there when absent.
	TowaSocket string
	// Options are config option values (by option id, such as model or
	// mode) set on each new session of the profile.
	SessionOptions map[string]string
	// AutoApprove answers every permission request with the agent's
	// allow option instead of asking.
	AutoApprove bool
}

// Validate reports a profile that cannot start.
func (p Profile) Validate() error {
	if len(p.Command) == 0 || p.Command[0] == "" {
		return fmt.Errorf("profile %q: command must be a nonempty list starting with the executable", p.Name)
	}
	return nil
}

// Options are the process options of the profile. An empty log means
// DefaultLog(p.Name).
func (p Profile) Options(cwd, log string) Options {
	if log == "" {
		log = DefaultLog(p.Name)
	}
	return Options{Bin: p.Command[0], Args: append([]string{}, p.Command[1:]...), Socket: p.TowaSocket, Cwd: cwd, Log: log}
}
