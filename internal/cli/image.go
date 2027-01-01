package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/internal/config"
	inst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/profile"
	"github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/internal/sshkey"
	"github.com/ofzhur/ump/internal/state"
)

// imageWaitTimeout is how long the UMP rescue system has to answer after
// the kexec, unless the configuration's wait says otherwise. A kexec
// skips the firmware, so a minute is usual; the limit is generous for
// slow providers, slow network cards and large machines.
var imageWaitTimeout = 15 * time.Minute

// probeCommand asks a machine who it is: the uid we got, the UMP rescue
// version when it runs one of UMP's rescue systems, the name of the
// operating system, whether sudo asks no password, the architecture and
// the kernel.
const probeCommand = `id -u; cat /etc/ump-rescue-version 2>/dev/null || echo -; { sed -n 's/^PRETTY_NAME=//p' /etc/os-release 2>/dev/null | tr -d '"'; echo; } | head -n 1; sudo -n true 2>/dev/null && echo sudo || echo -; uname -m; uname -s`

// hostProbe is a machine's answer to probeCommand.
type hostProbe struct {
	root    bool
	sudo    bool
	version string
	os      string
	// arch is the CPU architecture as Go names it (amd64, arm64), from
	// uname -m; empty when unknown.
	arch string
	// kernel is what uname -s says (Linux, FreeBSD); empty when unknown.
	kernel string
	// refused is what ssh wrote, where it did not get in.
	refused string
}

// admin reports whether the login can do what root can: it is root, or
// sudo asks it no password.
func (p hostProbe) admin() bool { return p.root || p.sudo }

// freebsd reports whether the machine runs FreeBSD: an installed one,
// or the UMP FreeBSD rescue system (with version). Nothing there loads
// the UMP rescue system, which is Linux: no kexec leads out of FreeBSD.
func (p hostProbe) freebsd() bool { return p.kernel == "FreeBSD" }

// rescue reports whether the machine runs the UMP rescue system, the
// Linux one that every installation starts from. The UMP FreeBSD rescue
// system has the version file too, and is not it.
func (p hostProbe) rescue() bool { return p.version != "" && !p.freebsd() }

// defaultAdmin is the administrator of the default profile, and the
// user ump tries after root on a system it does not know.
const defaultAdmin = "ump"

// loginUsers are the users ump tries, in order, to reach the running
// system of m: root, the administrator of the profile set for the server
// (a sudo user, where root cannot log in), and the default one.
func (a *app) loginUsers(cfg *config.Config, m provider.Machine, doc *state.Document) []string {
	users := []string{"root"}
	pinned := ""
	if doc != nil {
		pinned = doc.Servers[m.Ref()].Profile
	}
	if u := a.profileAdmin(cfg, pinned); u != "" && u != "root" {
		users = append(users, u)
	}
	if users[len(users)-1] != defaultAdmin {
		users = append(users, defaultAdmin)
	}
	return users
}

// profileAdmin is the administrator of the named profile when it is in
// the profiles directory (no storage is asked), else of the default one.
func (a *app) profileAdmin(cfg *config.Config, name string) string {
	if name == "" {
		name = cfg.DefaultProfileName()
	}
	if strings.ContainsAny(name, "/\\") {
		name = expandHome(name)
	} else {
		name = filepath.Join(config.ProfilesDir(), name+".yaml")
	}
	p, err := profile.Load(name)
	if err != nil {
		return defaultAdmin
	}
	if u := p.Admin(localUsers()); u != "" {
		return u
	}
	return defaultAdmin
}

// batchOptions make a non-interactive ssh run fail instead of asking, and
// leave no connection behind that an ssh configuration shares (ControlMaster):
// most of these runs check no host key, and a login of the user's own over
// such a connection would not check one either, nor ask about a new one.
func batchOptions(connectTimeout time.Duration) []string {
	return []string{"ControlMaster=no", "BatchMode=yes", fmt.Sprintf("ConnectTimeout=%d", int(connectTimeout.Seconds()))}
}

// probeHost logs in as user and asks who answers. ok is false when SSH did
// not let us in: no route, no SSH, or no key the machine accepts.
func (a *app) probeHost(ctx context.Context, user, addr string, identities []string, identitiesOnly bool) (p hostProbe, ok bool) {
	argv := withSSHOptions(a.sshTo(user, addr, identities, identitiesOnly, true, []string{probeCommand}), batchOptions(10*time.Second)...)
	var out, errb bytes.Buffer
	code, err := a.sshExec(ctx, argv, nil, &out, &errb)
	if err != nil || code != 0 {
		if a.verbose {
			fmt.Fprintf(a.stderr, "\nssh %s@%s: %s", user, addr, strings.TrimSpace(errb.String()))
		}
		return hostProbe{refused: errb.String()}, false
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	if len(lines) > 0 {
		p.root = lines[0] == "0"
	}
	if len(lines) > 1 && lines[1] != "-" {
		p.version = inst.Version(lines[1])
	}
	if len(lines) > 2 {
		p.os = oneLine(lines[2])
	}
	if len(lines) > 3 {
		p.sudo = lines[3] == "sudo"
	}
	if len(lines) > 4 {
		p.arch = map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[lines[4]]
	}
	if len(lines) > 5 {
		p.kernel = lines[5]
	}
	return p, true
}

// probeAdmin tries the users in turn and returns the first that gets in,
// with its answer; ok is false when none did. notAdmin is the last user
// that got in without being root or sudo, for the message; the answer then
// has why ssh did not let the last one in.
func (a *app) probeAdmin(ctx context.Context, users []string, addr string, identities []string, identitiesOnly bool) (user string, p hostProbe, ok bool, notAdmin string) {
	refused := ""
	for _, u := range users {
		p, ok := a.probeHost(ctx, u, addr, identities, identitiesOnly)
		if !ok {
			refused = p.refused
			continue
		}
		if p.admin() || p.version != "" {
			return u, p, true, notAdmin
		}
		notAdmin = u
	}
	return "", hostProbe{refused: refused}, false, notAdmin
}

// setupUMPKey makes UMP's own key open the account ump got into with
// one of the user's keys: when UMP's key alone does not let it in, the
// key is appended to the account's authorized_keys over the connection
// that works. From then on UMP's key reaches the machine by itself, which
// is what a team sharing the state and CI rely on. It says what it did;
// a failure is only reported, the caller goes on.
func (a *app) setupUMPKey(ctx context.Context, m provider.Machine, user, addr string, identities []string, keyPath string, umpKey provider.PublicKey) {
	if umpKey.Data == "" {
		return
	}
	if _, ok := a.probeHost(ctx, user, addr, []string{keyPath}, true); ok {
		return
	}
	line := strings.TrimSpace(umpKey.Data)
	script := "umask 077; mkdir -p ~/.ssh && touch ~/.ssh/authorized_keys && " +
		"{ grep -qxF " + shellJoin([]string{line}) + " ~/.ssh/authorized_keys || printf '%s\n' " + shellJoin([]string{line}) + " >> ~/.ssh/authorized_keys; }"
	argv := withSSHOptions(a.sshTo(user, addr, identities, false, true, []string{script}), batchOptions(15*time.Second)...)
	var out, errb bytes.Buffer
	if code, err := a.sshExec(ctx, argv, nil, &out, &errb); err != nil || code != 0 {
		fmt.Fprintf(a.stderr, "UMP's key does not open %s@%s, and adding it failed (%s); going on with your key.\n", user, m.Name, nonEmpty(strings.TrimSpace(errb.String()), fmt.Sprintf("exit %d", code)))
		return
	}
	fmt.Fprintf(a.stderr, "UMP's key did not open %s@%s, one of yours did; added UMP's key to that account's authorized_keys, so that UMP gets in by itself from now on.\n", user, m.Name)
}

// entryCommand is what runs on the machine to load the image: the entry
// script, fetched from the base URL, with the base URL, the hostname and
// the keys to carry over (the library's, internal/install). word goes on
// the kernel command line of the rescue system, which shows it at the
// first login (waitForImage).
func entryCommand(url, hostname string, keys []provider.PublicKey, word string, sudo bool) string {
	return inst.EntryCommand(url, hostname, keys, inst.WordCmdline(word), sudo)
}

// jumpNoise is what ssh says when the kexec cuts its session; the jump
// is expected to end that way, so these lines are not shown.
var jumpNoise = []string{"Read from remote host ", "client_loop: send disconnect", "Connection to ", "packet_write_wait: "}

// dropLines passes what is written to w line by line, without the lines
// that start with one of prefixes.
type dropLines struct {
	w        io.Writer
	prefixes []string
	partial  []byte
}

func (d *dropLines) Write(p []byte) (int, error) {
	d.partial = append(d.partial, p...)
	for {
		i := bytes.IndexByte(d.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		d.emit(d.partial[:i+1])
		d.partial = d.partial[i+1:]
	}
}

// Flush passes on a last line without a newline.
func (d *dropLines) Flush() {
	if len(d.partial) > 0 {
		d.emit(d.partial)
		d.partial = nil
	}
}

func (d *dropLines) emit(line []byte) {
	for _, p := range d.prefixes {
		if bytes.HasPrefix(bytes.TrimLeft(line, "\r"), []byte(p)) {
			return
		}
	}
	_, _ = d.w.Write(line)
}

// enterImage loads the image on the machine as user (through sudo when
// it is not root): the entry script downloads it from url, carries the
// network configuration, the hostname and the keys over and kexecs. It
// returns once the script reported the jump; the connection then drops
// with the old kernel. The script's output goes to stderr as it comes.
// own says that the machine's own system runs there, which a script that
// stops before the jump leaves as it was. Each run of the script gets a
// new word, which comes back for waitForImage and is shown nowhere.
func (a *app) enterImage(ctx context.Context, user, addr string, identities []string, identitiesOnly bool, url, hostname string, keys []provider.PublicKey, own bool) (word string, err error) {
	word = inst.NewWord()
	argv := withSSHOptions(a.sshTo(user, addr, identities, identitiesOnly, true, []string{entryCommand(url, hostname, keys, word, user != "root")}), batchOptions(10*time.Second)...)
	var buf bytes.Buffer
	shown := &dropLines{w: a.stderr, prefixes: jumpNoise}
	w := inst.NewWordFilter(io.MultiWriter(shown, &buf), word)
	code, err := a.sshExec(ctx, argv, nil, w, w)
	w.Flush()
	shown.Flush()
	if err != nil {
		return "", err
	}
	switch inst.Entry(buf.String(), code) {
	case inst.EntryJumped:
		return word, nil
	case inst.EntryLost:
		if err := a.otherSystem(addr, buf.String()); err != nil {
			return "", err
		}
		return "", withExit(exitUnreachable, fmt.Errorf("the connection to %s ended before the rescue image was loaded", addr))
	case inst.EntryNoScript:
		return "", fmt.Errorf("%s could not fetch the entry script from %s/kexec-into-rescue.sh (exit status %d); the server must reach the image's base URL", addr, url, code)
	case inst.EntryNoMemory:
		// kexec-into-rescue.sh stops before the jump when the machine has
		// too little memory for the image; it said why above
		unchanged := ""
		if own {
			unchanged = "; nothing was changed there"
		}
		return "", fmt.Errorf("the rescue image does not fit the memory of %s (see above)%s", addr, unchanged)
	case inst.EntryFailed:
		return "", fmt.Errorf("loading the rescue image on %s failed (exit status %d)", addr, code)
	}
	return "", fmt.Errorf("the entry script on %s ended without booting the rescue image", addr)
}

// rescueHostname is the hostname the rescue system gets: the server's
// name when it is a valid one, otherwise nothing, which leaves the name
// of the system the jump started from.
func rescueHostname(name string) string {
	return inst.RescueHostname(name)
}

// nonEmpty returns s, or def when s is empty.
func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// stockThenImage is the way in for a reinstall of a machine whose rescue
// system takes no key: the provider puts its stock Linux on the machine
// with UMP's key for root (erasing it, which the reinstall does anyway),
// then the direct way kexecs from there into the UMP rescue system.
func (a *app) stockThenImage(ctx context.Context, m provider.Machine, si provider.StockInstaller, keys []provider.PublicKey, keyPath, imageURL, hostname, why string, strict bool) (*imageEntry, error) {
	fmt.Fprintf(a.stderr, "%s; the provider reinstalls %s with a stock Linux first (this takes a few minutes) ...\n", why, m.Name)
	stock, err := si.InstallStock(ctx, m, keys)
	if err != nil {
		return nil, fmt.Errorf("account %s: %w", m.Account, err)
	}
	addr := stock.Address
	if addr == "" {
		addr = m.IPv4
	}
	// (it has a new host key, which the user's own known hosts lack)
	a.unpin(addr)
	wait := imageWaitTimeout
	if stock.Wait > wait {
		wait = stock.Wait
	}
	wait = a.waitLimit(wait)
	keysNote := "UMP's key for root"
	if stock.Keys != "" {
		keysNote = stock.Keys
	}
	fmt.Fprintf(a.stderr, "%s runs the provider's %s now, with %s; waiting for root access over SSH (up to %s) ...", m.Name, stock.Image, keysNote, fmtWait(wait))
	start := time.Now()
	deadline := start.Add(wait)
	tick := a.waitTicker(start)
	// UMP's key, and yours: a provider that re-adds the keys the machine
	// was created with lets in whoever's those are
	identities := append([]string{keyPath}, sshkey.DefaultIdentityFiles()...)
	for {
		// a FreeBSD that still answers is the old system, not the stock Linux
		if p, ok := a.probeHost(ctx, "root", addr, identities, false); ok && p.root && !p.freebsd() {
			fmt.Fprintf(a.stderr, " yes after %s (%s).\n", time.Since(start).Round(time.Second), nonEmpty(p.os, "unknown system"))
			if len(keys) > 0 {
				a.setupUMPKey(ctx, m, "root", addr, identities, keyPath, keys[0])
			}
			break
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(a.stderr)
			hint := "look at the server's console, or allow a longer wait (wait: in config.yaml, or UMP_WAIT)"
			if stock.Keys != "" {
				hint = "root takes " + stock.Keys + ", and none of them is UMP's or one of yours here (" + strings.Join(identities, ", ") + ", the ssh-agent); log in with such a key and add UMP's (ump config key show), or " + hint
			}
			return nil, withExit(exitUnreachable, fmt.Errorf("%s did not let UMP in as root within %s after the provider's reinstall; %s", m.Name, fmtWait(wait), hint))
		}
		if err := sleepCtx(ctx, waitPoll); err != nil {
			fmt.Fprintln(a.stderr)
			return nil, err
		}
		tick()
	}
	fmt.Fprintf(a.stderr, "Loading the UMP rescue image from %s on %s.\n", imageURL, m.Name)
	word, err := a.enterImage(ctx, "root", addr, identities, false, imageURL, hostname, keys, false)
	if err != nil {
		return nil, err
	}
	version, proved, err := a.waitForImage(ctx, m, addr, keyPath, word, strict)
	if err != nil {
		return nil, err
	}
	return &imageEntry{addr: addr, user: "root", version: version, via: "stock", proved: proved}, nil
}

// fetchAndRun is a shell command that fetches a script from the storage
// (with curl, or wget where there is no curl) to path on the machine and
// runs it with args (inst.FetchAndRun). Nothing is bundled with ump: the
// storage is the one source, see images/rescue/README.md for what it
// serves.
func fetchAndRun(url, path string, args []string) string {
	return inst.FetchAndRun(url, path, args)
}

// entryOptions say how a server is brought into the UMP rescue system.
type entryOptions struct {
	// via is auto (the default), direct or provider.
	via string
	// yes skips the questions (--yes); confirmed says the caller asked
	// its own question already, so none is asked here either.
	yes, confirmed bool
	// quiet sends the provider's rescue details to stderr, because an
	// encoded result follows on stdout.
	quiet bool
	// stock allows a provider's stock installation (which erases the
	// machine) as the way in when its rescue system takes no key; only a
	// reinstall, which erases the machine anyway, sets it.
	stock bool
	// unguarded allows the jump into the UMP rescue system on a machine
	// whose provider has no rescue system to fall back on: rescue sets it
	// with --force, reinstall always (the user accepted the wipe).
	unguarded bool
	// users are tried in turn for the direct way: root, and the sudo
	// users where root cannot log in (loginUsers); root and ump when
	// empty.
	users []string
	// keepData says that the way in is for a keep-data installation: a
	// provider's stock installation, which erases the machine, is not
	// one, and where it would be the only one the refusal says so; and
	// the running system, which has the volumes that are kept mounted,
	// is shut down over SSH before a provider resets the server, where
	// it lets UMP in (shutDownFirst); on the direct way, which is a jump
	// and no shutdown, a line says what becomes of it.
	keepData bool
	// proved says that the rescue system gets the keys of a cluster (Talos),
	// so that only one is taken that proves that it is the server's: ssh
	// checks the host key of the running system it is loaded from, one that
	// this run did not load is left again, and one that shows no word is an
	// error. oneDisk says besides that the installation erases one disk
	// alone, or the two of a mirror: the provider's stock installation is
	// not a way in then, and where it would be the only one the refusal
	// says so.
	proved, oneDisk bool
	// look says, with keepData, that the way in is for a look at the
	// disks (ump server disks --rescue): UMP's key is not added to the
	// running system, because a look writes nothing, and the refusals
	// speak of a look.
	look bool
	// leaving runs before the jump, while the running system is there still:
	// it let ump in as user at addr.
	leaving func(user, addr string)
	// reached runs in the provider's rescue system, where the way in may end
	// (no image in the storage, say): it takes UMP's key as user at addr.
	reached func(user, addr string)
}

// imageEntry is how a server was brought into the UMP rescue system and
// how to reach it there.
type imageEntry struct {
	addr    string
	user    string
	version string
	// via is running (it was there already), direct (a kexec from the
	// running system) or provider (through its rescue system).
	via string
	// info is the provider's rescue system, when it was the way in.
	info *provider.RescueInfo
	// proved says that the rescue system showed that it is the one of this
	// server: the word that this run loaded it with, or a host key that came
	// another way. Nothing else gets the keys of a cluster (runTalos).
	proved bool
	// system is where the installed system answers when that is not
	// addr: the machine's own address, where the rescue system of a
	// network boot answers at one it was given at boot.
	system string
}

// leftSystem is an error of the way into the UMP rescue system that came
// when the server had left its own system, or may have: after the reset by
// its provider, or after the jump. Whether the provider's rescue system is
// still the boot option does not say it, as some providers clear that at
// the boot. entry is the provider's rescue system where the provider reset
// the server into it, else nil: after a jump, and where the system that
// answers is not the one ump expects by its host key, which may be the
// server's own again.
type leftSystem struct {
	error
	entry *imageEntry
}

func (e *leftSystem) Unwrap() error { return e.error }

// enableProviderRescue arms the provider's rescue system with the keys,
// resets the server into it unless noReboot, and prints what the provider
// gave (password, host keys, notes) to out.
func (a *app) enableProviderRescue(ctx context.Context, m provider.Machine, rs provider.Rescue, pw provider.Power, keys []provider.PublicKey, keyPath string, keyPaths []string, out io.Writer, noReboot bool) (info *provider.RescueInfo, user string, rebooted, wasUp bool, err error) {
	wasUp = !noReboot && a.answers(ctx, m.IPv4)
	info, err = rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: keys, Identity: keyPath, NoReboot: noReboot})
	if err != nil {
		return nil, "", false, false, fmt.Errorf("account %s: %w", m.Account, err)
	}
	if info.Ready {
		// it rebooted and answers already; there is no going down to see
		wasUp = false
	}
	rebooted = info.Reboots
	if !noReboot && !info.Reboots {
		if err := pw.Reboot(ctx, m, provider.RebootHard); err != nil {
			return nil, "", false, false, fmt.Errorf("account %s: rescue system enabled, but the reboot failed: %w", m.Account, err)
		}
		rebooted = true
	}
	user = info.User
	if user == "" {
		user = "root"
	}
	if rebooted {
		fmt.Fprintf(out, "Rescue system enabled for %s; rebooting into it.\n", describeRef(m))
	} else {
		fmt.Fprintf(out, "Rescue system enabled for %s; it boots at the next reboot.\n", describeRef(m))
	}
	fmt.Fprintf(out, "SSH keys: %s\n", strings.Join(keyPaths, ", "))
	if info.Password != "" {
		fmt.Fprintf(out, "Password: %s\n", info.Password)
	}
	if len(info.HostKeys) > 0 {
		fmt.Fprintf(out, "Host key fingerprints: %s\n", strings.Join(info.HostKeys, ", "))
	}
	if info.Note != "" {
		fmt.Fprintf(out, "Note: %s\n", info.Note)
	}
	return info, user, rebooted, wasUp, nil
}

// bringToImage brings the server into the UMP rescue system and reports
// how to reach it: a server that runs it already is left as it is, a
// running system that lets UMP in as root kexecs into it, otherwise the
// provider's rescue system is the first hop. It says what it does on
// stderr. An error that came after the server left its own system is a
// leftSystem.
func (a *app) bringToImage(cmd *cobra.Command, m provider.Machine, prov provider.Provider, keys []provider.PublicKey, keyPath string, keyPaths []string, imageURL string, o entryOptions) (*imageEntry, error) {
	ctx := cmd.Context()
	if err := a.needTempDir(m); err != nil {
		return nil, err
	}
	addr := m.IPv4
	if addr == "" {
		addr = m.IPv6
	}
	rs, hasRescue := prov.(provider.Rescue)
	ask := func(question string) error {
		if o.confirmed {
			return nil
		}
		return a.confirm(cmd, o.yes, question)
	}
	hostname := rescueHostname(m.Name)
	// noJump says, of a running system that lets UMP in, why it cannot
	// load the UMP rescue system: it is FreeBSD, and no kexec leads from
	// there into a Linux. The provider is the only way then.
	noJump := ""

	if o.via != "provider" && addr != "" {
		fmt.Fprintf(a.stderr, "Checking root access to %s over SSH ...", addr)
		identities := append([]string{keyPath}, sshkey.DefaultIdentityFiles()...)
		users := o.users
		if len(users) == 0 {
			users = []string{"root", defaultAdmin}
		}
		if o.proved {
			r := a.route(addr)
			r.checked = true
			a.setRoute(addr, r)
		}
		user, p, ok, notAdmin := a.probeAdmin(ctx, users, addr, identities, false)
		if ok && p.version == "" && len(keys) > 0 && !o.look {
			a.setupUMPKey(ctx, m, user, addr, identities, keyPath, keys[0])
		}
		how := ""
		if ok && !p.root {
			how = fmt.Sprintf(", as %s with sudo", user)
		}
		switch {
		case ok && p.rescue():
			fmt.Fprintf(a.stderr, " %s already runs the UMP rescue system %s.\n", m.Name, p.version)
			if o.proved {
				return nil, ranBefore(m)
			}
			if err := a.pinRunning(ctx, m, user, addr, identities); err != nil {
				return nil, err
			}
			return &imageEntry{addr: addr, user: user, version: p.version, via: "running"}, nil
		case ok && p.freebsd() && p.version != "":
			// left there by an installation of FreeBSD that stopped, or by
			// its --no-reboot
			noJump = fmt.Sprintf("%s runs the UMP FreeBSD rescue system %s", m.Name, p.version)
			fmt.Fprintf(a.stderr, " %s, which cannot jump into the UMP rescue system.\n", noJump)
		case ok && p.freebsd():
			noJump = fmt.Sprintf("the running system of %s is FreeBSD", m.Name)
			fmt.Fprintf(a.stderr, " yes (%s%s); the running system is FreeBSD, which cannot jump into the UMP rescue system.\n", nonEmpty(p.os, "FreeBSD"), how)
		case ok:
			fmt.Fprintf(a.stderr, " yes (%s%s).\n", nonEmpty(p.os, "unknown system"), how)
			if !hasRescue && !o.unguarded {
				return nil, withExit(exitAborted, fmt.Errorf("%s has no provider rescue system to fall back on: if the jump into the UMP rescue system fails, only the provider's console brings the server back. ump server rescue --force takes that risk; ump server reinstall, which erases the server anyway, asks once and needs no --force", describeRef(m)))
			}
			if err := ask(fmt.Sprintf("Load the UMP rescue image on %s over SSH and kexec into it? The running system ends without a shutdown.", describeRef(m))); err != nil {
				return nil, err
			}
			if o.leaving != nil {
				o.leaving(user, addr)
			}
			fmt.Fprintf(a.stderr, "Loading the UMP rescue image from %s on %s, without the provider's rescue system.\n", imageURL, m.Name)
			if o.keepData {
				// the jump is no shutdown, and the volumes that are kept are
				// mounted there
				fmt.Fprintf(a.stderr, "The running system of %s ends with the jump: its file systems are synced and remounted read-only before it, its services are not stopped.\n", m.Name)
			}
			word, err := a.enterImage(ctx, user, addr, identities, false, imageURL, hostname, keys, true)
			if err != nil {
				return nil, err
			}
			version, proved, err := a.waitForImage(ctx, m, addr, keyPath, word, o.proved)
			if err != nil {
				return nil, &leftSystem{error: err}
			}
			return &imageEntry{addr: addr, user: "root", version: version, via: "direct", proved: proved}, nil
		case notAdmin != "":
			fmt.Fprintf(a.stderr, " no (%s gets in, but is not root and has no sudo).\n", notAdmin)
		default:
			fmt.Fprintf(a.stderr, " no (tried %s).\n", strings.Join(users, ", "))
		}
		if o.proved && !ok {
			if err := a.unknownKey(ctx, p, m, addr, identities); err != nil {
				return nil, err
			}
		}
		if o.via == "direct" && noJump != "" {
			return nil, withExit(exitUnreachable, fmt.Errorf("%s, and no kexec leads from FreeBSD into the UMP rescue system: --via direct has no way in. --via provider, or no --via, goes through the provider's rescue system. Nothing was changed", noJump))
		}
		if o.via == "direct" {
			return nil, withExit(exitUnreachable, fmt.Errorf("no root access to %s over SSH (as root, or a sudo user with UMP's key); --via provider goes through the provider's rescue system", addr))
		}
		if !hasRescue && noJump != "" {
			if si, ok := prov.(provider.StockInstaller); ok && o.stock {
				return a.stockThenImage(ctx, m, si, keys, keyPath, imageURL, hostname, fmt.Sprintf("Provider type %s has no rescue system and FreeBSD cannot jump into the UMP rescue system", m.Provider), o.proved)
			} else if ok && o.oneDisk {
				return nil, withExit(exitUnreachable, oneDiskNoWay(noJump+", from where no kexec leads into the UMP rescue system", fmt.Sprintf("provider type %s has no rescue system", m.Provider)))
			}
			return nil, withExit(exitUnreachable, fmt.Errorf("%s, and no kexec leads from FreeBSD into the UMP rescue system; provider type %s has no rescue system, so ump has no way in. Leaving FreeBSD on this server is the provider's: its console, its own rescue system, or its reinstall with a Linux, which ump reaches again. Nothing was changed", noJump, m.Provider))
		}
		if !hasRescue {
			if si, ok := prov.(provider.StockInstaller); ok && o.stock {
				return a.stockThenImage(ctx, m, si, keys, keyPath, imageURL, hostname, fmt.Sprintf("Provider type %s has no rescue system and the running system does not let UMP in", m.Provider), o.proved)
			} else if ok && o.keepData {
				return nil, withExit(exitUnreachable, keepNoWay("no root access to "+addr+" over SSH", fmt.Sprintf("provider type %s has no rescue system", m.Provider), o.look))
			} else if ok && o.oneDisk {
				return nil, withExit(exitUnreachable, oneDiskNoWay("no root access to "+addr+" over SSH", fmt.Sprintf("provider type %s has no rescue system", m.Provider)))
			}
			return nil, withExit(exitUnreachable, fmt.Errorf("no root access to %s over SSH, and provider type %s has no rescue system: ump installs such a server only through its running system, so it must let UMP in (as root or a sudo user, with one of your keys, ~/.ssh or the ssh-agent, or UMP's own, ump config key show); put one there, at the provider when the server is created, and run this again. Nothing was changed", addr, m.Provider))
		}
		fmt.Fprintln(a.stderr, "Going through the provider's rescue system.")
	}

	if !hasRescue {
		return nil, fmt.Errorf("account %s: provider type %s has no rescue system", m.Account, m.Provider)
	}
	out := a.stdout
	if o.quiet {
		out = a.stderr
	}
	if rw, ok := prov.(provider.RescueWaiter); ok {
		if err := ask(fmt.Sprintf("Boot %s into the UMP rescue system over the network, at its next boot?", describeRef(m))); err != nil {
			return nil, err
		}
		users := o.users
		if len(users) == 0 {
			users = []string{"root", defaultAdmin}
		}
		// the running system is rebooted over SSH where it lets UMP in:
		// one that was not asked, or one that cannot jump
		return a.waitedRescue(ctx, m, rs, rw, keys, keyPath, keyPaths, out, users, o.via == "provider" || noJump != "")
	}
	pw, canReboot := prov.(provider.Power)
	if !canReboot {
		return nil, fmt.Errorf("account %s: provider type %s cannot reboot; use ump server rescue --no-reboot and reboot the server yourself", m.Account, m.Provider)
	}
	if kr, ok := prov.(provider.KeylessRescue); ok && kr.RescueTakesNoKey(m) {
		if si, ok := prov.(provider.StockInstaller); ok && o.stock && addr != "" {
			return a.stockThenImage(ctx, m, si, keys, keyPath, imageURL, hostname, fmt.Sprintf("The provider's rescue system of %s takes no SSH key", m.Name), o.proved)
		} else if ok && (o.keepData || o.oneDisk) && addr != "" {
			// with --via provider the running system was not asked
			first := "no root access to " + addr + " over SSH"
			switch {
			case noJump != "":
				first = noJump + ", from where no kexec leads into the UMP rescue system"
			case o.via == "provider":
				first = "--via provider leaves the running system of " + addr + " aside"
			}
			why := fmt.Sprintf("the provider's rescue system of %s takes no SSH key", m.Name)
			if o.oneDisk {
				return nil, withExit(exitUnreachable, oneDiskNoWay(first, why))
			}
			return nil, withExit(exitUnreachable, keepNoWay(first, why, o.look))
		}
		if noJump != "" {
			return nil, withExit(exitUnreachable, fmt.Errorf("the provider's rescue system of %s takes no SSH key (the password goes by mail), so UMP could not get in by itself, and %s, from where no kexec leads into the UMP rescue system; use ump server rescue --no-image with the mailed password", m.Name, noJump))
		}
		return nil, withExit(exitUnreachable, fmt.Errorf("the provider's rescue system of %s takes no SSH key (the password goes by mail), so UMP could not get in by itself; give UMP root access to the running system (UMP's key in root's authorized_keys, see ump config key) for the direct way, or use ump server rescue --no-image with the mailed password", m.Name))
	}
	if !o.confirmed {
		// else the caller's plan said it before its own question
		a.noteBelieved(m, prov, o.via)
	}
	if err := ask(fmt.Sprintf("Boot %s into the UMP rescue system through the provider's rescue system?", describeRef(m))); err != nil {
		return nil, err
	}
	// the provider's way in is a reset; a system whose volumes are kept
	// is shut down before it, where it lets UMP in
	down := false
	if o.keepData {
		users := o.users
		if len(users) == 0 {
			users = []string{"root", defaultAdmin}
		}
		down = a.shutDownFirst(ctx, m, addr, users, keyPath, o.via != "provider" && noJump == "")
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	info, user, _, wasUp, err := a.enableProviderRescue(ctx, m, rs, pw, keys, keyPath, keyPaths, out, false)
	if err != nil {
		if down {
			return nil, fmt.Errorf("%w; the running system of %s was shut down for it: ump server reboot %s --hard starts it again", err, m.Name, m.Name)
		}
		return nil, err
	}
	left := func(err error) error {
		if errors.Is(err, errOtherSystem) {
			return &leftSystem{error: err}
		}
		return &leftSystem{err, &imageEntry{addr: nonEmpty(info.Address, addr), user: user, via: "provider", info: info}}
	}
	if info.Address == "" {
		return nil, left(errors.New("the provider named no address for its rescue system"))
	}
	if err := a.waitForSSH(ctx, info.Address, wasUp); err != nil {
		return nil, left(err)
	}
	if o.proved && len(info.HostKeyFingerprints) == 0 && reportsHostKeys(m, prov) {
		// the plan did not say that the first host key is believed
		// (believedNote), and nobody agreed to that
		return nil, left(fmt.Errorf("%w. Run this again; %s", unproved(m, info.Address, providerName(m)+" reported no host key for its rescue system this time"), a.oldSystemBack(ctx, &installPlan{m: m, prov: prov, ref: m.Name})))
	}
	// the provider's rescue system is only the first hop; nothing goes
	// to it before its host key was checked, where that can be, and before
	// it is known for one that does not run from the server's disks
	var l *firstLogin
	var p hostProbe
	ok, said, until := false, false, time.Now().Add(waitDownTime)
	for {
		if l, err = a.pinProviderRescue(ctx, m, prov, info, user, keyPath, true); err != nil {
			if errors.As(err, new(staysDown)) {
				return nil, left(err)
			}
			return nil, &leftSystem{error: err}
		}
		// one that took no key is not tried again: it was not asked what it
		// runs from
		if ok = l != nil && !l.denied; !ok {
			break
		}
		p, ok = a.probeHost(ctx, user, info.Address, []string{keyPath}, true)
		late := !o.proved || time.Now().After(until)
		if !ok && late {
			if err := a.otherSystem(info.Address, p.refused); err != nil {
				return nil, left(err)
			}
		}
		if ok && p.version == "" || late && (!ok || !o.proved) {
			break
		}
		// an earlier run loaded this one (a dry run, say), and the reset has
		// yet to end it, or ended it since the login
		if late {
			return nil, left(withExit(exitUnreachable, fmt.Errorf("after the reset a UMP rescue system that this run did not load still answers at %s, and nothing proves that it is %s: restart %s into its own system and run this again%s", info.Address, m.Name, m.Name, stillArmed(m, prov))))
		}
		if !said {
			said = true
			fmt.Fprintf(a.stderr, "A UMP rescue system that this run did not load answers on %s still: waiting until the reset ended it (up to %s).\n", info.Address, fmtWait(waitDownTime))
		}
		a.unpin(info.Address)
		if err := sleepCtx(ctx, waitPoll); err != nil {
			return nil, left(err)
		}
		if !a.answers(ctx, info.Address) {
			down := time.Now()
			if err := a.waitForSSH(ctx, info.Address, false); err != nil {
				return nil, left(err)
			}
			until = until.Add(time.Since(down))
		}
	}
	if !ok {
		manual := fmt.Sprintf("connect by hand (%s) and run: curl -fsSL %s/kexec-into-rescue.sh -o /tmp/kexec-into-rescue.sh && bash /tmp/kexec-into-rescue.sh -u %s", shellJoin(a.sshShown(user, info.Address, []string{keyPath}, true, true, nil)), imageURL, imageURL)
		// where no key was reported, nothing tells it from the server's own
		const unasked = "the system that answers on %s %s, so it was not asked what it runs from: it may be the one on the disks of %s, not the provider's rescue system. %s, and only when that shows the rescue system %s"
		switch {
		case l == nil:
			err = fmt.Errorf(unasked, info.Address, "ended the first login before it showed a host key", m.Name, "Look at the server's console", manual)
		case l.denied && len(info.HostKeyFingerprints) == 0:
			err = fmt.Errorf(unasked, info.Address, "did not accept UMP's key", m.Name, "Compare its host key "+ssh.FingerprintSHA256(l.key)+" with the one on the server's console", manual)
		default:
			err = fmt.Errorf("the rescue system of %s did not accept UMP's key; %s", m.Name, manual)
		}
		return nil, left(withExit(exitUnreachable, err))
	}
	if p.version != "" {
		fmt.Fprintf(a.stderr, "%s already runs the UMP rescue system %s.\n", m.Name, p.version)
		return &imageEntry{addr: info.Address, user: user, version: p.version, via: "running", info: info}, nil
	}
	fmt.Fprintf(a.stderr, "Provider rescue system reached (%s); loading the UMP rescue image from %s.\n", nonEmpty(p.os, "unknown system"), imageURL)
	if o.reached != nil {
		o.reached(user, info.Address)
	}
	word, err := a.enterImage(ctx, user, info.Address, []string{keyPath}, true, imageURL, hostname, keys, false)
	if err != nil {
		return nil, left(err)
	}
	version, proved, err := a.waitForImage(ctx, m, info.Address, keyPath, word, o.proved)
	if err != nil {
		return nil, left(err)
	}
	return &imageEntry{addr: info.Address, user: "root", version: version, via: "provider", info: info, proved: proved}, nil
}

// keepDownWait is how long a running system that ump shut down over SSH
// may take to be down before its provider resets the server as it is,
// and keepDownGrace how long ump waits once it answers nothing any
// more: a system that takes its network down on the way unmounts its
// file systems after that.
var (
	keepDownWait  = 5 * time.Minute
	keepDownGrace = 10 * time.Second
)

// shutDownFirst shuts the running system of m down over SSH before its
// provider resets the server into the rescue system, for an
// installation that keeps the volumes that system has mounted
// (keep-data): its services end as they would at any shutdown and its
// file systems are unmounted, where a reset would cut them off. The
// system is halted, not switched off, so that the provider's reset
// finds a machine with its power on. ump waits until it is down: until
// its SSH port neither answers nor refuses (a kernel that still runs
// refuses once the SSH server ended), keepDownWait at most. A system
// that does not let UMP in (tried says that the caller found that out
// already), one whose shutdown fails and one that is not down in time
// are left to the provider's reset as they run, and a line says so. It
// reports whether the system is down.
func (a *app) shutDownFirst(ctx context.Context, m provider.Machine, addr string, users []string, keyPath string, tried bool) bool {
	hard := func(why string) bool {
		fmt.Fprintf(a.stderr, "%s: the provider resets %s hard, as it runs.\n", why, m.Name)
		return false
	}
	if tried || addr == "" {
		return hard("The running system does not let UMP in to shut it down first")
	}
	fmt.Fprintf(a.stderr, "Checking root access to %s over SSH, to shut the running system down first ...", addr)
	identities := append([]string{keyPath}, sshkey.DefaultIdentityFiles()...)
	user, p, ok, _ := a.probeAdmin(ctx, users, addr, identities, false)
	switch {
	case !ok:
		fmt.Fprintf(a.stderr, " no (tried %s).\n", strings.Join(users, ", "))
		return hard("The running system does not let UMP in to shut it down first")
	case p.version != "":
		fmt.Fprintf(a.stderr, " %s runs the UMP rescue system %s: no system to shut down.\n", m.Name, p.version)
		return false
	}
	argv := withSSHOptions(a.sshTo(user, addr, identities, false, true, []string{inst.HaltCommand(p.freebsd(), !p.root)}), batchOptions(10*time.Second)...)
	code, err := a.sshExec(ctx, argv, nil, io.Discard, io.Discard)
	if err != nil || code != 0 && code != 255 {
		fmt.Fprintf(a.stderr, " yes, as %s, but the shutdown failed (exit status %d).\n", user, code)
		return hard("The running system was not shut down")
	}
	fmt.Fprintf(a.stderr, " yes; shutting it down as %s (up to %s) ...", user, fmtWait(keepDownWait))
	start := time.Now()
	for a.answers(ctx, addr) || a.refused(ctx, addr) {
		if time.Since(start) > keepDownWait {
			fmt.Fprintln(a.stderr, " not down yet.")
			return hard(fmt.Sprintf("The running system is not down after %s", fmtWait(keepDownWait)))
		}
		if err := sleepCtx(ctx, waitPoll); err != nil {
			fmt.Fprintln(a.stderr)
			return false
		}
	}
	if err := sleepCtx(ctx, keepDownGrace); err != nil {
		fmt.Fprintln(a.stderr)
		return false
	}
	fmt.Fprintf(a.stderr, " down after %s.\n", time.Since(start).Round(time.Second))
	return true
}

// waitedRescue is the provider's way for a provider whose rescue system
// says when it is up (provider.RescueWaiter: a network boot of UMP's
// rescue system). The boot is armed with the keys; the machine is
// rebooted over SSH when its running system lets UMP in (sshReboot, as
// the first of users that can), else the operator is told to; then ump
// waits for the rescue system to report in. ump reaches it at the
// address it reported, for this run, with the host keys it reported
// pinned and through the machine's jump host; the installed system
// answers at the machine's own address.
func (a *app) waitedRescue(ctx context.Context, m provider.Machine, rs provider.Rescue, rw provider.RescueWaiter, keys []provider.PublicKey, keyPath string, keyPaths []string, out io.Writer, users []string, sshReboot bool) (*imageEntry, error) {
	limit := a.waitLimit(imageWaitTimeout)
	fmt.Fprintf(a.stderr, "Arming a network boot of UMP's rescue system for %s ...\n", describeRef(m))
	// the arm lasts as long as the wait, and the reboot before it
	info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: keys, Identity: keyPath, Wait: limit + time.Minute})
	if err != nil {
		return nil, fmt.Errorf("account %s: %w", m.Account, err)
	}
	fmt.Fprintf(out, "Rescue system armed for %s; it boots at the next boot.\n", describeRef(m))
	fmt.Fprintf(out, "SSH keys: %s\n", strings.Join(keyPaths, ", "))
	if info.Note != "" {
		fmt.Fprintf(out, "Note: %s\n", info.Note)
	}
	// it boots the rescue system when somebody restarts it, and ump does not
	// see when that is
	left := func(err error) error { return &leftSystem{error: err} }
	if !sshReboot || !a.rebootOverSSH(ctx, m, users, keyPath) {
		fmt.Fprintf(a.stderr, "Power-cycle %s now (or reset it): it boots UMP's rescue system at its next boot.\n", m.Name)
	}
	fmt.Fprintf(a.stderr, "Waiting for the rescue system of %s to report in (up to %s) ...\n", m.Name, fmtWait(limit))
	start := time.Now()
	wctx, cancel := context.WithTimeout(ctx, limit)
	addr, hostKeys, err := rw.WaitRescue(wctx, m, info, a.stderr)
	cancel()
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, left(ctx.Err())
	case errors.Is(err, context.DeadlineExceeded):
		return nil, left(withExit(exitUnreachable, fmt.Errorf("account %s: %w; a slow machine may need a longer wait (wait: 30m in config.yaml, or UMP_WAIT=30m)", m.Account, err)))
	default:
		return nil, left(fmt.Errorf("account %s: %w", m.Account, err))
	}
	r := sshRoute{jump: m.Jump}
	if len(hostKeys) > 0 {
		if r.knownHosts, err = a.pinHostKeys(addr, hostKeys); err != nil {
			return nil, left(err)
		}
	}
	a.setRoute(addr, r)
	p, ok := a.probeHost(ctx, "root", addr, []string{keyPath}, true)
	if !ok || p.version == "" {
		through := ""
		if m.Jump != "" {
			through = " (through " + m.Jump + ")"
		}
		return nil, left(withExit(exitUnreachable, fmt.Errorf("the rescue system of %s reported in at %s, but does not let UMP in there as root with UMP's key%s", m.Name, addr, through)))
	}
	fmt.Fprintf(a.stderr, "The rescue system of %s is up at %s after %s (ump-rescue %s); its host keys are pinned for this run.\n", m.Name, addr, time.Since(start).Round(time.Second), p.version)
	return &imageEntry{addr: addr, user: "root", version: p.version, via: "provider", info: info, system: primaryAddress(m), proved: r.knownHosts != ""}, nil
}

// rebootOverSSH reboots the running system of m over SSH as the first of
// users that is root or has sudo there, and says whether it did.
func (a *app) rebootOverSSH(ctx context.Context, m provider.Machine, users []string, keyPath string) bool {
	addr := primaryAddress(m)
	if addr == "" {
		return false
	}
	fmt.Fprintf(a.stderr, "Checking root access to %s over SSH, for the reboot ...", addr)
	identities := append([]string{keyPath}, sshkey.DefaultIdentityFiles()...)
	user, p, ok, _ := a.probeAdmin(ctx, users, addr, identities, false)
	if !ok {
		fmt.Fprintf(a.stderr, " no (tried %s).\n", strings.Join(users, ", "))
		return false
	}
	command := "systemctl reboot"
	if p.freebsd() {
		command = "shutdown -r now"
	}
	if !p.root {
		command = "sudo -n " + command
	}
	argv := withSSHOptions(a.sshTo(user, addr, identities, false, true, []string{command}), batchOptions(10*time.Second)...)
	code, err := a.sshExec(ctx, argv, nil, io.Discard, io.Discard)
	if err != nil || code != 0 && code != 255 {
		fmt.Fprintf(a.stderr, " yes, as %s, but the reboot failed (exit status %d).\n", user, code)
		return false
	}
	fmt.Fprintf(a.stderr, " yes; rebooting it as %s.\n", user)
	return true
}
