package node

// ExecRequest is a command to run in a running container (Exec).
type ExecRequest struct {
	// ContainerID is the full ID of a running app container, whose labels
	// must match Labels (Labels.Matches): the release core expects there.
	ContainerID string
	Labels      Labels
	// Cmd is the command and its arguments, run as they are (no shell),
	// as the container's own user, in its working directory.
	Cmd []string
	// Session is a random token set as ExecSessionVar in the command's
	// environment, so the processes it starts can be found and stopped
	// when the session ends.
	Session string
	// Stream connects it to its caller; Stream.Stdout is required.
	Stream *JobStream
}

// HostShellRequest is a root shell on the server (HostShell).
type HostShellRequest struct {
	// Image has busybox's nsenter: the platform's pinned tool image.
	Image  string
	Labels Labels
	// Session names the container, so one stranded by a crash is found.
	Session string
	// Stream connects it to its caller; Stream.Stdout is required.
	Stream *JobStream
}

// ExecSessionVar is the variable that marks an Exec session's processes.
const ExecSessionVar = "DOCK_EXEC_SESSION"
