// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	scripts "github.com/ofzhur/ump/install"
)

// The erase of disks in the provider's rescue system that proves itself
// (pkg/install's Erase): install/erase.sh, run with EraseCommand and
// EraseScript on stdin. It answers with lines that ParseErase reads.
const (
	// EraseHead is the first line: a fake of the provider's rescue system
	// (pkg/install/installtest) knows the script by it.
	EraseHead = "# ump-erase 1"
	// EraseCommand runs the script, which comes on stdin.
	EraseCommand = "sh -s"
	// EraseSmall is the size up to which a partition is overwritten and read
	// back as a whole, and MaxErasePlaces the most of such partitions, and of
	// places, that the script takes of a disk.
	EraseSmall     = 256 << 20
	MaxErasePlaces = 32
)

// What the script is asked for (EraseRequest.Op).
const (
	EraseLook   = "look"
	EraseStart  = "start"
	EraseStatus = "status"
	EraseStop   = "stop"
)

// The phases of a disk, as the script has them.
const (
	EraseWaiting    = "waiting"
	EraseUnbootable = "unbootable"
	EraseDiscard    = "discard"
	EraseReadBack   = "read-back"
	EraseZeros      = "zeros"
	EraseDone       = "done"
	EraseFailed     = "failed"
)

// What the first MiB of a disk holds (EraseFound.First).
const (
	FirstZero   = "zero"
	FirstTable  = "table"
	FirstData   = "data"
	FirstUnread = "unread"
)

// EraseDisk is a disk of an erase. Key stands for it; Name is the kernel's
// name, and Size and Mark are what the script knows it by: EraseMark of all
// its identities, "table:" and the GUID of its partition table, or "-" for one
// that begins with nothing.
type EraseDisk struct {
	Key, Name, Mark string
	Size            int64
	// For a start: whether Places can prove a discard; where to begin, which
	// is EraseWaiting, EraseZeros with From, the bytes that are overwritten, or
	// EraseReadBack of a disk that was discarded; the small partitions, as
	// start and length in sectors of 512 bytes; and the blocks of 4 KiB that
	// held something.
	Known  bool
	Phase  string
	From   int64
	Small  [][2]int64
	Places []int64
}

// EraseRequest is what the script is asked. Root is empty but in a test,
// Run the ID of the erase that a start begins, and Record its record, one
// line that the script keeps and never reads. Turn is the one that a status
// told: a start with an older one does not begin, since somebody called a
// stop since, or started an erase that may be over by now.
type EraseRequest struct {
	Op, Root, Run, Record string
	Turn                  int64
	Disks                 []EraseDisk
}

var (
	eraseKey  = regexp.MustCompile(`^[0-9A-Za-z._-]{1,64}$`)
	eraseName = regexp.MustCompile(`^[0-9A-Za-z]{1,32}$`)
	eraseMark = regexp.MustCompile(`^(-|id:[0-9a-z]+(,[0-9a-z]+)*|table:[0-9a-f-]{36})$`)
	erasePart = regexp.MustCompile(`^[0-9]{1,18}:[0-9]{1,18}$`)
)

// IsEraseKey says whether s can stand for a disk, and IsEraseName whether it
// is a name of the kernel's that the script takes.
func IsEraseKey(s string) bool  { return eraseKey.MatchString(s) }
func IsEraseName(s string) bool { return eraseName.MatchString(s) }

// EraseMark is a disk's identities as the script compares them: the letters
// and digits of each alone, in lower case.
func EraseMark(ids []string) string {
	for i, s := range ids {
		ids[i] = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ToLower(s))
	}
	return "id:" + strings.Join(ids, ",")
}

// IsEraseMark says whether the script takes a mark.
func IsEraseMark(s string) bool { return eraseMark.MatchString(s) }

// EraseScript is what goes to EraseCommand. The script itself is one value
// between quotes: of an input that was cut off on its way nothing runs.
func EraseScript(r EraseRequest) (string, error) {
	var job []string
	for _, d := range r.Disks {
		if !eraseKey.MatchString(d.Key) || !eraseName.MatchString(d.Name) || !eraseMark.MatchString(d.Mark) || d.Size <= 0 {
			return "", errors.New("a disk of the erase has no key, no name, no mark or no size")
		}
		line := fmt.Sprintf("%s %s %d %s", d.Key, d.Name, d.Size, d.Mark)
		if r.Op == EraseStart {
			known, parts, places := 0, []string{}, []string{}
			if d.Known {
				known = 1
			}
			for _, p := range d.Small {
				parts = append(parts, fmt.Sprintf("%d:%d", p[0], p[1]))
			}
			for _, p := range d.Places {
				places = append(places, strconv.FormatInt(p, 10))
			}
			line += fmt.Sprintf(" %d %s %d %s %s", known, d.Phase, d.From, dash(parts), dash(places))
		}
		job = append(job, line)
	}
	if strings.ContainsAny(r.Record, "'\n") || strings.ContainsAny(r.Root, "'\n") || r.Run != "" && !RunID(r.Run) {
		return "", errors.New("the record of the erase, or its ID, is not of the form that the script takes")
	}
	return fmt.Sprintf("%s\nop='%s'\nroot='%s'\nrun='%s'\nturn='%d'\nrecord='%s'\njob='%s'\ntext='%s'\neval \"$text\"\n",
		EraseHead, r.Op, r.Root, r.Run, r.Turn, r.Record, strings.Join(job, "\n"), strings.ReplaceAll(scripts.Erase, "'", `'\''`)), nil
}

func dash(list []string) string {
	if len(list) == 0 {
		return "-"
	}
	return strings.Join(list, ",")
}

// ReadEraseRequest reads the request out of what EraseScript made, for a
// fake of the rescue system; ok is false for any other input.
func ReadEraseRequest(script string) (r EraseRequest, ok bool) {
	rest, ok := strings.CutPrefix(script, EraseHead+"\n")
	value := func(name string) string {
		var v string
		if ok {
			if rest, ok = strings.CutPrefix(rest, name+"='"); ok {
				v, rest, ok = strings.Cut(rest, "'\n")
			}
		}
		return v
	}
	r.Op, r.Root, r.Run = value("op"), value("root"), value("run")
	r.Turn, _ = strconv.ParseInt(value("turn"), 10, 64)
	r.Record = value("record")
	job := value("job")
	if !ok || !strings.HasSuffix(rest, "'\neval \"$text\"\n") {
		return EraseRequest{}, false
	}
	for _, line := range strings.Split(job, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 4 && len(f) != 9 {
			return EraseRequest{}, false
		}
		d := EraseDisk{Key: f[0], Name: f[1], Mark: f[3]}
		d.Size, _ = strconv.ParseInt(f[2], 10, 64)
		if len(f) == 9 {
			d.Known, d.Phase = f[4] == "1", f[5]
			d.From, _ = strconv.ParseInt(f[6], 10, 64)
			d.Small, d.Places, ok = eraseLists(f[7], f[8])
		}
		if !ok {
			return EraseRequest{}, false
		}
		r.Disks = append(r.Disks, d)
	}
	return r, true
}

// eraseLists reads the small partitions and the places of a disk.
func eraseLists(parts, places string) (small [][2]int64, at []int64, ok bool) {
	if parts != "-" {
		for _, p := range strings.Split(parts, ",") {
			if !erasePart.MatchString(p) {
				return nil, nil, false
			}
			from, length, _ := strings.Cut(p, ":")
			a, _ := strconv.ParseInt(from, 10, 64)
			b, _ := strconv.ParseInt(length, 10, 64)
			small = append(small, [2]int64{a, b})
		}
	}
	if places != "-" {
		for _, p := range strings.Split(places, ",") {
			n, err := strconv.ParseInt(p, 10, 64)
			if err != nil || n < 0 {
				return nil, nil, false
			}
			at = append(at, n)
		}
	}
	return small, at, len(small) <= MaxErasePlaces && len(at) <= MaxErasePlaces
}

// EraseFound is what a look says of a disk: whether its places can prove a
// discard, what its first MiB holds, the GUID of its GPT, its small
// partitions and the places that hold something. The GUID is that of the GPT at
// the end where the disk begins with nothing: First is no FirstTable then.
// Unread says that not all places could be read, so that Places is empty.
type EraseFound struct {
	Known  bool
	First  string
	Table  string
	Small  [][2]int64
	Places []int64
	Unread bool
}

// Blank says that the look found nothing on the disk, and read all that it
// wanted to.
func (f EraseFound) Blank() bool {
	return f.First == FirstZero && len(f.Places) == 0 && !f.Unread
}

// EraseAt is how far the erase of a disk is: Cut says that its partition
// tables and its small partitions are overwritten and read back empty.
type EraseAt struct {
	Key, Name, Phase string
	Bytes            int64
	Cut              bool
	Reason           string
}

// The words of EraseAnswer.State beside those of an erase that ended.
const (
	// EraseNone: no erase was started since this system runs.
	EraseNone = "none"
	// EraseStarting: another caller starts one at this moment.
	EraseStarting = "starting"
	// EraseRunning: it runs. EraseEnded: every disk of it is erased;
	// EraseEndedFailed: one at least is not; EraseCutOff: it was stopped, or
	// ended without a word.
	EraseRunning     = "running"
	EraseEnded       = "done"
	EraseEndedFailed = "failed"
	EraseCutOff      = "cut-off"
)

// EraseAnswer is what the script said.
type EraseAnswer struct {
	// Refused is why nothing was done; empty when it was.
	Refused string
	// Found is the answer to a look, by the key of the disk.
	Found map[string]EraseFound
	// State is how the last erase stands, Run its ID, Record the record it
	// was started with, and Disks its disks: the answer to a start and to
	// a status.
	State, Run, Record string
	Disks              []EraseAt
	// Turn goes into the next start (EraseRequest.Turn).
	Turn int64
	// Since is for how many seconds a start goes on (EraseStarting), and Waits
	// what it waits for; Waits is also in the answer to a stop that did not
	// come to the end of a start.
	Since int64
	Waits string
	// Free says that nothing writes any more, the answer to a stop.
	Free bool
}

const eraseTag = "ump-erase\t"

// ParseErase reads the script's answer. What a system writes of its own
// before it is left out; an answer without its last line is an error, which
// repeats nothing of it.
func ParseErase(out string) (EraseAnswer, error) {
	a := EraseAnswer{Found: map[string]EraseFound{}}
	bad := func(what string) (EraseAnswer, error) {
		return EraseAnswer{}, fmt.Errorf("the answer of the erase does not read: %s", what)
	}
	for _, line := range strings.Split(out, "\n") {
		line, ours := strings.CutPrefix(strings.TrimRight(line, "\r"), eraseTag)
		if !ours {
			continue
		}
		word, rest, _ := strings.Cut(line, " ")
		f := strings.Fields(rest)
		switch word {
		case "refused":
			a.Refused = clipLine(rest)
			if a.Refused == "" {
				return bad("a refusal without a reason")
			}
			return a, nil
		case "look":
			if len(f) != 6 || !eraseKey.MatchString(f[0]) {
				return bad("a disk that was looked at")
			}
			unread := f[5] == "?"
			if unread {
				f[5] = "-"
			}
			small, places, ok := eraseLists(f[4], f[5])
			if !ok || f[2] != FirstZero && f[2] != FirstTable && f[2] != FirstData && f[2] != FirstUnread {
				return bad("the places of a disk")
			}
			a.Found[f[0]] = EraseFound{Known: f[1] == "1", First: f[2], Table: strings.TrimPrefix(f[3], "-"), Small: small, Places: places, Unread: unread}
		case "turn":
			if len(f) == 1 {
				a.Turn, _ = strconv.ParseInt(f[0], 10, 64)
			}
		case "run":
			switch {
			case len(f) == 1 && f[0] == EraseNone:
				a.State = f[0]
			case len(f) > 0 && f[0] == EraseStarting:
				a.State = f[0]
				if len(f) > 1 {
					a.Since, _ = strconv.ParseInt(f[1], 10, 64)
					a.Waits = clipLine(strings.Join(f[2:], " "))
				}
			case len(f) == 2 && RunID(f[0]) && f[1] == EraseRunning:
				a.Run, a.State = f[0], EraseRunning
			case len(f) == 3 && RunID(f[0]) && f[1] == "ended":
				if a.Run, a.State = f[0], f[2]; a.State != EraseEnded && a.State != EraseEndedFailed {
					a.State = EraseCutOff
				}
			default:
				return bad("how it stands")
			}
		case "record":
			a.Record = rest
		case "disk":
			if len(f) < 5 || !eraseKey.MatchString(f[0]) || !eraseName.MatchString(f[1]) {
				return bad("a disk")
			}
			d := EraseAt{Key: f[0], Name: f[1], Phase: f[2], Cut: f[4] == "1", Reason: clipLine(strings.Join(f[5:], " "))}
			n, err := strconv.ParseInt(f[3], 10, 64)
			if err != nil || n < 0 {
				return bad("the bytes of a disk")
			}
			d.Bytes = n
			switch d.Phase {
			case EraseWaiting, EraseUnbootable, EraseDiscard, EraseReadBack, EraseZeros, EraseDone, EraseFailed:
			default:
				return bad("the phase of a disk")
			}
			a.Disks = append(a.Disks, d)
		case "free":
			a.Free = true
		case "busy":
			a.Waits = clipLine(rest)
		case "end":
			return a, nil
		}
	}
	return bad("it has no end")
}

// String is the answer as the script writes it, for a fake of the rescue
// system.
func (a EraseAnswer) String() string {
	var b strings.Builder
	say := func(format string, args ...any) { fmt.Fprintf(&b, eraseTag+format+"\n", args...) }
	if a.Refused != "" {
		say("refused %s", a.Refused)
		return b.String()
	}
	bit := map[bool]int{true: 1}
	for key, f := range a.Found {
		var small, places []string
		for _, p := range f.Small {
			small = append(small, fmt.Sprintf("%d:%d", p[0], p[1]))
		}
		for _, p := range f.Places {
			places = append(places, strconv.FormatInt(p, 10))
		}
		table := f.Table
		if table == "" {
			table = "-"
		}
		at := dash(places)
		if f.Unread {
			at = "?"
		}
		say("look %s %d %s %s %s %s", key, bit[f.Known], f.First, table, dash(small), at)
	}
	switch a.State {
	case "":
	case EraseNone:
		say("run %s", a.State)
	case EraseStarting:
		say("run %s %d %s", a.State, a.Since, a.Waits)
	case EraseRunning:
		say("run %s running", a.Run)
	default:
		say("run %s ended %s", a.Run, a.State)
	}
	if a.Turn != 0 {
		say("turn %d", a.Turn)
	}
	if a.Run != "" {
		say("record %s", a.Record)
	}
	for _, d := range a.Disks {
		say("%s", strings.TrimSpace(fmt.Sprintf("disk %s %s %s %d %d %s", d.Key, d.Name, d.Phase, d.Bytes, bit[d.Cut], d.Reason)))
	}
	if a.Free {
		say("free")
	}
	if a.State == "" && a.Waits != "" {
		say("busy %s", a.Waits)
	}
	say("end")
	return b.String()
}
