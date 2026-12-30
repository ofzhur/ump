package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	inst "github.com/ofzhur/ump/internal/install"
)

// sshRunner runs the local ssh client with argv (argv[0] is "ssh") and
// returns its exit status. With interactive set, ssh gets the terminal.
type sshRunner func(argv []string, interactive bool) (int, error)

// runSSH is the real sshRunner.
func runSSH(argv []string, interactive bool) (int, error) {
	path, err := exec.LookPath("ssh")
	if err != nil {
		return 0, errors.New("no ssh client found in PATH")
	}
	// a child process, never an exec: what ump does after the session
	// (releasing a lock, the push of the home) must still run
	cmd := exec.Command(path, argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

// sshExecer runs the local ssh client without a terminal, with the given
// streams (a nil stdin means no input), and returns its exit status; the
// context ends it. This is how ump talks to machines by itself: probes,
// the entry script, version checks.
type sshExecer func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)

// sshEndWait is how long an ssh run whose context has a deadline may
// hold ump up once that passed, or once ssh itself ended.
const sshEndWait = 2 * time.Second

// execSSH is the real sshExecer.
func execSSH(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	path, err := exec.LookPath("ssh")
	if err != nil {
		return 0, errors.New("no ssh client found in PATH")
	}
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	// ssh is asked to end, not killed (but where there is no asking, on
	// Windows): then it ends the second ssh that goes to a jump host
	// (ProxyJump) too, which a killed one leaves behind
	cmd.Cancel = func() error {
		err := cmd.Process.Signal(syscall.SIGTERM)
		if err == nil || errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return cmd.Process.Kill()
	}
	// that second ssh has ump's stderr open, and Run waits until nobody
	// has. A run with a deadline waits for it no longer than sshEndWait;
	// one without gets to its end however slowly its output is taken (a
	// terminal that stands still), since the last lines of the entry
	// script and the installer say what became of the machine
	if _, ok := ctx.Deadline(); ok {
		cmd.WaitDelay = sshEndWait
	}
	err = cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		// ssh itself ended well
		return cmd.ProcessState.ExitCode(), nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

// withSSHOptions adds -o options right after the program name.
func withSSHOptions(argv []string, opts ...string) []string {
	out := make([]string, 0, len(argv)+2*len(opts))
	out = append(out, argv[0])
	for _, o := range opts {
		out = append(out, "-o", o)
	}
	return append(out, argv[1:]...)
}

// sshArgs builds the ssh command line to addr by its route (sshRoute:
// through its jump host). identities are key files offered in order;
// with identitiesOnly the agent's other keys are not, so that they
// cannot exhaust the server's authentication attempts first. Rescue and
// staging systems have a fresh host key every boot, so insecureHostKey
// skips host key checks for them, unless the route pins the keys of the
// system, or says that ssh checks them as in a login of the user's own
// (checked), or takes them, for its first login: then nothing but the
// route's file says which keys those are, and no connection an ssh
// configuration shares (ControlPath) stands in for a check. A first
// login forwards nothing: with the agent of whoever runs ump, a system
// that stands in for the rescue system could log in to the real one and
// read there what proves it.
func sshArgs(r sshRoute, user, addr string, identities []string, identitiesOnly, insecureHostKey bool, command []string) []string {
	// Keepalives: a command that kexecs or reboots the machine ends the
	// connection without a close, and the client must notice in seconds
	// rather than wait for the TCP timeout.
	argv := []string{"ssh", "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=3"}
	if r.jump != "" {
		argv = append(argv, "-o", "ProxyJump="+r.jump)
	}
	for _, id := range identities {
		argv = append(argv, "-i", id)
	}
	if identitiesOnly && len(identities) > 0 {
		argv = append(argv, "-o", "IdentitiesOnly=yes")
	}
	switch {
	case insecureHostKey && r.knownHosts != "":
		argv = append(argv, "-o", "UserKnownHostsFile="+knownHostsValue(r.knownHosts), "-o", "GlobalKnownHostsFile=/dev/null", "-o", "ControlPath=none")
		if r.first {
			argv = append(argv, "-o", "StrictHostKeyChecking=accept-new", "-o", "UpdateHostKeys=no", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes")
		} else {
			argv = append(argv, "-o", "StrictHostKeyChecking=yes")
		}
		if len(r.algorithms) > 0 {
			argv = append(argv, "-o", "HostKeyAlgorithms="+strings.Join(r.algorithms, ","))
		}
		argv = append(argv, "-o", "LogLevel=ERROR")
	case insecureHostKey && r.checked:
		argv = append(argv, "-o", "StrictHostKeyChecking=yes", "-o", "ControlPath=none", "-o", "LogLevel=ERROR")
	case insecureHostKey:
		argv = append(argv, "-o", "UserKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=no", "-o", "LogLevel=ERROR")
	}
	if user == "" {
		user = "root"
	}
	argv = append(argv, user+"@"+addr)
	if len(command) > 0 {
		argv = append(argv, "--")
		argv = append(argv, command...)
	}
	return argv
}

// shellJoin renders argv for copy and paste, quoting what needs it.
func shellJoin(argv []string) string { return inst.ShellJoin(argv) }

// exitCode ends the program with a status and no message, for example the
// exit status of a command run over SSH.
type exitCode int

func (e exitCode) Error() string { return "exit status " + strconv.Itoa(int(e)) }

// splitDash separates positional arguments from a command given after
// "--".
func splitDash(cmdArgsLenAtDash int, args []string) (positional, command []string) {
	if cmdArgsLenAtDash < 0 {
		return args, nil
	}
	return args[:cmdArgsLenAtDash], args[cmdArgsLenAtDash:]
}
