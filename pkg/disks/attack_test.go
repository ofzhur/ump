// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// escaped writes a value as the script does.
func escaped(s string) string {
	var b strings.Builder
	for i := range len(s) {
		if c := s[i]; c < 0x21 || c == 0x5c || c > 0x7e {
			fmt.Fprintf(&b, "\\%03o", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// fit fails for a survey that could do harm where it is shown: a text with
// control characters or marks that turn others around, or one that is too
// long.
func fit(t *testing.T, s *Survey) {
	t.Helper()
	j, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(j) > MaxSurvey {
		t.Errorf("the survey has %d bytes", len(j))
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		case string:
			if !utf8.ValidString(v) || utf8.RuneCountInString(v) > 512 {
				t.Errorf("a text of %d characters: %.60q", utf8.RuneCountInString(v), v)
			}
			for _, c := range v {
				if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == '\u2028' || c == '\u2029' {
					t.Errorf("%U in %.60q", c, v)
				}
			}
		}
	}
	var v any
	if err := json.Unmarshal(j, &v); err != nil {
		t.Fatal(err)
	}
	walk(v)
	walk(s.Sentence())
	if n := utf8.RuneCountInString(s.Sentence()); n == 0 || n > 256 {
		t.Errorf("the sentence has %d characters", n)
	}
	if len(s.Shape()) != 16 || len(s.Hash()) != 64 {
		t.Errorf("shape %q, hash %q", s.Shape(), s.Hash())
	}
}

// TestNamesOfTheServer: who may name a folder, a file system or a volume
// cannot make the look say something that is not there.
func TestNamesOfTheServer(t *testing.T) {
	bad := []string{
		"line\nbreak\rand\ttab", testMarker + " end ok", "\n" + testMarker + " devices\ndev\tsdz\tsize=1",
		`<script>alert(1)</script><img src=x onerror=alert(1)>`, "a\u202eb\u2066c\u200ed\ufeffe\u2028f", "\x00\x01\x1b[31mred\x1b[0m\x7f\u0085",
		"\xff\xfe not UTF-8 \xc3", `back\slash \012 \x0a`, `quote " and '`, strings.Repeat("long ", 800), "=", "\u00a0 ",
	}
	for i, name := range bad {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			e := escaped(name)
			if i%2 == 0 {
				// blkid writes what is no letter as \xNN
				e = strings.ReplaceAll(e, `\012`, `\134x0a`)
			}
			out := output(FromRunning, `
[devices]
dev sda size=1000215216 vpd=S1 model=`+e+`
dev sda1 dev=8:1 size=900000000 parent=sda part=1 start=2048
dev sdb size=1000215216 vpd=`+e+`
dev dm-0 dev=254:0 size=20000000 slaves=sdb virtual=1 dm=`+e+`
[mounts]
mount 8:1 ext4 / / /dev/sda1 -
mount 254:0 `+e+` / /srv/`+e+` /dev/mapper/`+e+` -
used /dev/sda1 /dev/sda1 2000000
[signatures]
sig sda1 type=ext4 uuid=`+e+` label=`+e+`
sig sdb type=`+e+` label=`+e+` uuid=`+e+`
sig dm-0 type=ext4 label=`+e+` partname=`+e+`
[volumes]
pv `+e+` grp001 `+e+` /dev/sdb
vg grp001 8000000000000 0 1 `+e+`
lv grp001 vol001 8000000000000 linear ~ ~ `+e+` `+e+` `+e+`
ran pvs 0
ran vgs 0
ran lvs 0
[sets]
array md0 name=`+e+` uuid=`+e+`
pool `+e+` `+e+` 1 2 3 `+e+`
[systems]
system - id=`+e+` version_id=`+e+` name=`+e+` host=`+e+`
fstab `+e+` /srv/`+e+` `+e+` `+e+`
crypt `+e+` `+e+` `+e+` `+e+`
key `+e+` `+e+`
link `+e+` `+e+`
[folders]
folder /srv/`+e+` 70000
folder /srv 70000
dir /srv/`+e+` 70000`)
			s, err := Parse(testMarker, out)
			if err != nil {
				t.Fatal(err)
			}
			fit(t, s)
			if len(s.Disks) != 2 {
				t.Errorf("there are %d disks", len(s.Disks))
			}
			if s.Word() != HasData {
				t.Errorf("the word is %s", s.Word())
			}
		})
	}
}

// TestVolumeUUIDs: what the kernel calls a volume is its UUID only when it
// is made of what LVM makes them of.
func TestVolumeUUIDs(t *testing.T) {
	for uuid, want := range map[string]string{
		strings.Repeat("aB3#", 16):                        "ab3#ab-3#ab-3#ab-3#ab-3#ab-3#ab-3#ab3#",
		strings.Repeat("a", 60) + "\x00\x1b[2":            "",
		strings.Repeat("a", 61) + "\u2028":                "",
		strings.Repeat("a", 63) + "\xff":                  "",
		strings.Repeat("a", 63) + "-":                     "",
		strings.Repeat("a", 63) + " ":                     "",
		strings.Repeat("a", 64) + strings.Repeat("a", 64): "",
	} {
		s := look(t, FromRunning, "[devices]\ndev sda size=100000 vpd=S1\ndev dm-0 size=5000 slaves=sda virtual=1 dm=data-pg dmuuid="+escaped("LVM-"+uuid)+"\n[signatures]\nsig dm-0 type=xfs uuid=aaaaaaaa-0000-4000-8000-000000000001")
		fit(t, s)
		i := slices.IndexFunc(s.Things, func(x Thing) bool { return x.Holds == "xfs" })
		if i < 0 {
			t.Fatalf("%q: no volume in %+v", uuid, s.Things)
		}
		if got := id(s.Things[i].Contents, IDVolume); got != want || s.Word() != HasData {
			t.Errorf("%q gives the identity %q, not %q; the word is %s", uuid, got, want, s.Word())
		}
	}
}

// TestLongNumbers: an array and a cache set have an identity of 32 digits;
// one of thousands is none.
func TestLongNumbers(t *testing.T) {
	for n, known := range map[int]bool{32: true, 64: true, 65: false, 4000: false} {
		u := strings.Repeat("3a", n)[:n]
		s := look(t, FromRunning, "[devices]\ndev sda size=100000 vpd=S1\ndev sdb size=100000 vpd=S2\ndev md0 size=90000 slaves=sda virtual=1 md=raid1\ndev bcache0 size=90000 slaves=sdb virtual=1 bcache="+u+
			"\n[signatures]\nsig sda type=linux_raid_member uuid="+u[:32]+"\nsig md0 type=ext4\nsig bcache0 type=ext4\n[sets]\narray md0 uuid="+u)
		fit(t, s)
		for _, x := range s.Things {
			if x.Name == "md0" && !strings.HasPrefix(u, id(x.Contents, IDArray)) {
				t.Errorf("%d digits: %+v", n, x)
			}
		}
		if got := slices.ContainsFunc(s.Groups, func(g Group) bool { return g.Kind == GroupBcache && g.UUID == u }); got != known {
			t.Errorf("%d digits: the groups are %+v", n, s.Groups)
		}
	}
}

// TestNotTheScriptsOutput: anything that the script would not write is an
// error that names the place and repeats nothing.
func TestNotTheScriptsOutput(t *testing.T) {
	whole := string(output(FromRunning, debianOn))
	const secret = "PLANTED-WORD"
	insert := func(after, line string) string { return strings.Replace(whole, after, after+line+"\n", 1) }
	for name, c := range map[string]struct{ out, want string }{
		"nothing":                 {"", "before its end"},
		"only a greeting":         {"Welcome to " + secret + "\n", "before its end"},
		"cut off":                 {whole[:len(whole)/2], "before its end"},
		"without its last line":   {strings.Replace(whole, testMarker+" end ok\n", "", 1), "before its end"},
		"another marker":          {strings.ReplaceAll(whole, testMarker, NewMarker()), "before its end"},
		"an unknown section":      {insert("[none]", "") + "", ""},
		"a section that is new":   {strings.Replace(whole, testMarker+" mounts", testMarker+" "+secret, 1), "an unknown section after devices"},
		"a section twice":         {strings.Replace(whole, testMarker+" systems", testMarker+" devices", 1), "a second time"},
		"an unknown record":       {strings.Replace(whole, "swap\t", secret+"\t", 1), "section mounts, line"},
		"a record of elsewhere":   {strings.Replace(whole, "swap\t", "dev\t", 1), "section mounts, line"},
		"too few fields":          {strings.Replace(whole, "\text4\t/\t/\t", "\t"+secret+"\t", 1), "a record with 4 fields"},
		"an end that is too soon": {testMarker + " about\nuid\t0\n" + testMarker + " end ok\n", "without its first sections"},
		"refused for no reason":   {testMarker + " about\nrefused " + secret + "\n" + testMarker + " end ok\n", "unknown reason"},
		"too long":                {whole + strings.Repeat("x", MaxOutput), "over 1048576 bytes"},
	} {
		s, err := Parse(testMarker, []byte(c.out))
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || s != nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, c := range []struct {
		why  string
		want error
	}{{"not-in-memory", ErrNotInMemory}, {"not-linux", ErrNotLinux}, {"installer-running", ErrInstallerRunning}} {
		if _, err := Parse(testMarker, []byte(testMarker+" about\nuid\t0\nrefused "+c.why+"\n"+testMarker+" end ok\n")); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.why, err)
		}
	}
	if _, err := Parse("short", []byte(whole)); err == nil {
		t.Error("a marker that is none is taken")
	}
	// what a login script prints first does no harm
	if _, err := Parse(testMarker, []byte("Welcome\n"+secret+"\n\n"+whole+"logout\n")); err != nil {
		t.Error(err)
	}
}

// TestTooMany: over 512 things or 64 disks nothing is listed one by one,
// and it is said.
func TestTooMany(t *testing.T) {
	devices := "dev sda size=7814037168 vpd=S1\n"
	signatures := "sig sda type=LVM2_member uuid=pv0001\n"
	volumes := "pv pv0001 vg0001 a-- /dev/sda\nvg vg0001 4000000000000 0 0 data\n"
	for i := range 730 {
		id := fmt.Sprintf("%06d", i)
		volumes += "lv vg0001 " + id + " 1000000 linear ~ ~ vm" + id + " ~ /dev/sda(1)\n"
	}
	s := look(t, FromRunning, "[devices]\n"+devices+"[signatures]\n"+signatures+"[volumes]\n"+volumes+"ran pvs 0\nran vgs 0\nran lvs 0")
	fit(t, s)
	if s.Sentence() != "730 volumes: too many to list" || s.Word() != HasData || s.TooMany != 731 || len(s.Things) != 0 || len(s.Disks) != 1 || s.Disks[0].Word != HasData {
		t.Errorf("730 volumes: %s\n%s", s.Sentence(), show(s))
	}

	// the script counts for itself when there are more than it reads
	s = look(t, FromRunning, "[devices]\nmany 5000\n"+devices)
	if s.Sentence() != "5000 volumes, arrays and partitions: too many to list" || s.Word() != HasData || s.TooMany != 5000 {
		t.Errorf("5000 devices: %s: %s", s.Word(), s.Sentence())
	}

	devices = ""
	for i := range 100 {
		devices += fmt.Sprintf("dev sd%d size=7814037168 vpd=SN%03d\n", i, i)
	}
	s = look(t, FromRunning, "[devices]\n"+devices)
	fit(t, s)
	if s.Sentence() != "100 disks: too many to list" || s.Word() != CannotTell || len(s.Disks) != 0 || s.TooMany != 100 {
		t.Errorf("100 disks: %s: %s\n%s", s.Word(), s.Sentence(), show(s))
	}

	// many things with long names are too many before there are 512
	devices, signatures = "dev sda size=7814037168 vpd=S1\n", ""
	for i := range 500 {
		devices += fmt.Sprintf("dev sda%d size=2048 parent=sda part=%d start=%d\n", i+1, i+1, 2048*(i+1))
		signatures += fmt.Sprintf("sig sda%d type=ext4 uuid=%d-%s label=%s\n", i+1, i, strings.Repeat("5", 50), escaped(strings.Repeat("ä", 128)))
	}
	s = look(t, FromRunning, "[devices]\n"+devices+"[signatures]\n"+signatures)
	fit(t, s)
	if s.TooMany != 500 || s.Word() != HasData {
		t.Errorf("500 long names: %s", s.Sentence())
	}
}

// TestBlank: a disk is blank only when that is proved.
func TestBlank(t *testing.T) {
	text := func(sig, sample string) string {
		return "[devices]\ndev sda size=1000215216 vpd=S1\ndev sdb size=1000215216 vpd=S2\n" +
			"[signatures]\nsig sda " + sig + "\nsig sdb status=2\n[samples]\nsample sdb 75497472 75497472 0 " + zeros + "\n" + sample + "\n"
	}
	for name, c := range map[string]struct{ sig, sample, word, code string }{
		"zeros everywhere":                 {"status=2", "sample sda 75497472 75497472 0 " + zeros, Blank, ""},
		"one byte in the first 4 MiB":      {"status=2", "sample sda 75497472 75497472 1 abcd", CannotTell, NoteBytes},
		"a sample that was not read":       {"status=2", "sample sda 75497472 74448896 0 abcd", CannotTell, NoteUnread},
		"nothing was read":                 {"status=2", "sample sda 75497472 0 0 abcd", CannotTell, NoteUnread},
		"samples that say nothing":         {"status=2", "sample sda 0 0 0 ~", CannotTell, NoteUnread},
		"samples with broken numbers":      {"status=2", "sample sda 75497472 75497472 x ~", CannotTell, NoteBytes},
		"no samples at all":                {"status=2", "", CannotTell, NoteUnread},
		"signatures that contradict":       {"status=8 several=ext4:swap", "", CannotTell, NoteBytes},
		"checksums of nothing":             {"status=2", "sample sda 75497472 75497472 0 " + noSum, CannotTell, NoteUnread},
		"the same for a small disk":        {"status=2", "sample sda 51200 51200 0 " + noSum, CannotTell, NoteUnread},
		"a checksum that says otherwise":   {"status=2", "sample sda 75497472 75497472 0 b71b2e9e", CannotTell, NoteUnread},
		"zeros without a checksum":         {"status=2", "sample sda 75497472 75497472 0 ~", Blank, ""},
		"an empty table":                   {"status=0 table=dos", "beside sda 75497472 75497472 0", CannotTell, NoteTable},
		"a table, and bytes beside it":     {"status=0 table=gpt", "beside sda 75497472 75497472 1", CannotTell, NoteBytes},
		"a table, and nothing else read":   {"status=0 table=gpt", "", CannotTell, NoteUnread},
		"a table, and not all read":        {"status=0 table=gpt", "beside sda 75497472 1048576 0", CannotTell, NoteUnread},
		"a type that nothing here knows":   {"type=newfs", "", HasData, ""},
		"samples of zeros, and a table":    {"status=0 table=gpt", "sample sda 75497472 75497472 0 " + zeros, CannotTell, NoteUnread},
		"samples of zeros, and a file sys": {"type=ext4", "sample sda 75497472 75497472 0 " + zeros, HasData, ""},
	} {
		s := look(t, FromRunning, text(c.sig, c.sample))
		if s.Word() != c.word || (c.word == Blank) != (diskNamed(t, s, "sda").Word == Blank) || c.code != "" && noted(s, c.code) == "" {
			t.Errorf("%s: %s\n%s", name, s.Word(), show(s))
		}
		if w := diskNamed(t, s, "sdb").Word; w != Blank {
			t.Errorf("%s: the other disk is %s", name, w)
		}
		if sum := diskNamed(t, s, "sda").Samples; c.word != Blank && c.code != NoteBytes && sum != "" {
			t.Errorf("%s: the disk has the checksum %s", name, sum)
		}
		// beside a system such a disk is not passed over
		s = look(t, FromRunning, strings.NewReplacer("[mounts]", "dev sda size=1000215216 vpd=S1\n[mounts]",
			"[systems]", "sig sda "+c.sig+"\n[samples]\n"+c.sample+"\n[systems]").Replace(debianOn))
		if want := map[string]string{NoteBytes: CannotTell, NoteUnread: CannotTell}[c.code]; want != "" && s.Word() != want {
			t.Errorf("%s: with a system beside it the server is %s: %s", name, s.Word(), s.Sentence())
		}
	}
	// nobody without root can say it, nor can a look that did not end
	s := look(t, FromRunning, strings.Replace(text("status=2", "sample sda 75497472 75497472 0 "+zeros), "[devices]", "[about]\nmode running\nuid 1000\n[devices]", 1))
	if s.Word() != NotLooked || s.Disks[0].Word != NotLooked {
		t.Errorf("without root it is %s, the disk %s", s.Word(), s.Disks[0].Word)
	}
	s = look(t, FromRunning, text("status=2", "sample sda 75497472 75497472 0 "+zeros)+"[limit]")
	if s.Word() != CannotTell {
		t.Errorf("a look that did not end says %s", s.Word())
	}
	for _, s := range []*Survey{nil, {}, {Format: 2, Root: true}} {
		if s.Word() != NotLooked || s.Sentence() != "not looked at" || len(s.Shape()) != 16 {
			t.Errorf("%+v is %s: %s", s, s.Word(), s.Sentence())
		}
	}
}

// FuzzParse: whatever a server sends, the answer is an error or a survey
// that does no harm.
func FuzzParse(f *testing.F) {
	files, err := filepath.Glob("testdata/*.txt")
	if err != nil || len(files) == 0 {
		f.Fatal("no recorded looks", err)
	}
	for _, name := range files {
		out, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(out)
	}
	for _, c := range cases {
		f.Add(output(c.mode, c.text))
	}
	f.Fuzz(func(t *testing.T, out []byte) {
		s, err := Parse(testMarker, out)
		if err != nil {
			if s != nil || strings.Contains(err.Error(), testMarker) {
				t.Fatalf("an error with a survey: %v", err)
			}
			return
		}
		fit(t, s)
		switch s.Word() {
		case NotLooked, HasData, CannotTell, OldSystem:
		case Blank:
			for _, x := range s.Things {
				if x.Role != RoleEmpty && !diskUnderIsHidden(s, &x) {
					t.Errorf("a blank server has %+v", x)
				}
			}
		default:
			t.Errorf("the word is %q", s.Word())
		}
		for _, d := range s.Disks {
			s.SameDisk(d, s)
		}
	})
}

func diskUnderIsHidden(s *Survey, t *Thing) bool { return !s.lookup().counts(t.Key) }

// hostile are answers of at most MaxOutput bytes that are as laborious as
// a server can make them: many of everything, and all of it related.
func hostile() map[string]string {
	r := rand.New(rand.NewPCG(1, 2))
	repeat := func(n int, f func(i int) string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(f(i))
		}
		return b.String()
	}
	names := func(n int, f string) string {
		return strings.TrimSuffix(repeat(n, func(i int) string { return fmt.Sprintf(f, i) + "," }), ",")
	}
	// 500 partitions with one label, UUID and group
	same := func(typ string) (devices, signatures string) {
		return "dev sda size=7814037168 vpd=S1\n" + repeat(500, func(i int) string {
				return fmt.Sprintf("dev sda%d dev=8:1 size=2048 parent=sda part=%d start=%d\n", i+1, i+1, 2048*(i+1))
			}), repeat(500, func(i int) string {
				return fmt.Sprintf("sig sda%d type=%s uuid=u label=l part=p partname=n journal=u loguuid=u\n", i+1, typ)
			})
	}
	lvmDevices, lvmSignatures := same("LVM2_member")
	btrfsDevices, btrfsSignatures := same("btrfs")
	zfsDevices, zfsSignatures := same("zfs_member")
	luksDevices, luksSignatures := same("crypto_LUKS")
	raidDevices, raidSignatures := same("linux_raid_member")
	systems := func(n int, line string) string {
		return repeat(n, func(i int) string {
			return fmt.Sprintf("system sda%d id=debian\n", i%500+1) + strings.Repeat(line, 250)
		})
	}
	return map[string]string{
		"devices on each other": "[devices]\n" + repeat(maxDevices, func(i int) string {
			return fmt.Sprintf("dev dm-%d size=%d slaves=dm-%d,dm-%d virtual=1 dm=x%d%s\n", i, r.IntN(1<<40), r.IntN(i+1), r.IntN(i+1), i, strings.Repeat("x", 150))
		}),
		"things on all layers between": "[devices]\n" + repeat(60, func(i int) string { return fmt.Sprintf("dev sd%d size=2048\n", i) }) +
			repeat(1500, func(i int) string {
				return fmt.Sprintf("dev l%d size=1 virtual=1 slaves=%s\n", i, names(min(i, 20), "l"+strconv.Itoa(max(0, i-20)/100)+"%02d")+",sd"+strconv.Itoa(i%60))
			}) +
			repeat(400, func(i int) string {
				return fmt.Sprintf("dev dm-%d size=1 virtual=1 dmuuid=CRYPT-LUKS2-%032x-x slaves=l%d,l%d,l%d\n", i, 7, 1499-i, 1400-i, 1300-i)
			}),
		"multipath over everything": "[devices]\n" + repeat(60, func(i int) string { return fmt.Sprintf("dev sd%d size=2048\n", i) }) +
			repeat(800, func(i int) string {
				return fmt.Sprintf("dev dm-%d size=1 virtual=1 dm=m dmuuid=mpath-%d slaves=%s,%s\n", i, i, names(60, "sd%d"), names(min(i, 20), "dm-%d"))
			}),
		"one cache for everything": "[devices]\n" + btrfsDevices + repeat(499, func(i int) string {
			return fmt.Sprintf("dev bcache%d size=1 virtual=1 bcache=c slaves=sda%d\n", i, i+1)
		}) + repeat(3000, func(i int) string { return fmt.Sprintf("dev part%d size=1 bcache=c virtual=1 md=raid1\n", i) }),
		"volumes on every member": "[devices]\n" + lvmDevices + "[signatures]\n" + lvmSignatures + "[volumes]\n" +
			repeat(maxRows, func(i int) string { return "pv u g a-- d\n" }) +
			repeat(maxRows, func(i int) string { return fmt.Sprintf("lv g v%d 1 linear ~ ~ v%d ~ d\n", i%10, i%10) }),
		"members without a UUID": strings.ReplaceAll("[devices]\n"+lvmDevices+"[signatures]\n"+lvmSignatures, "uuid=u ", "") + "[volumes]\n" +
			repeat(maxRows, func(i int) string { return "pv ~ ~ ~ ~\n" }) +
			repeat(maxRows, func(i int) string { return fmt.Sprintf("lv ~ v%d 1 linear ~ ~ ~ ~ ~\n", i%10) }),
		"volumes on volumes": "[devices]\ndev sda size=1\n[volumes]\n" + repeat(500, func(i int) string {
			return fmt.Sprintf("lv g i%d 1 linear ~ ~ v%d ~ %s\n", i, i, names(400, "v%d"))
		}),
		"devices and volumes": "[devices]\n" + repeat(maxDevices, func(i int) string {
			return fmt.Sprintf("dev dm-%d size=1 virtual=1 dm=d dmuuid=LVM-%d\n", i, i)
		}) + "[volumes]\n" + repeat(maxRows, func(i int) string { return fmt.Sprintf("lv ~ %d 1 linear ~ ~ v ~ ~\n", i) }) +
			repeat(maxRows, func(i int) string { return fmt.Sprintf("vg %d 1 1 1 n\n", i) }),
		"tables that name everything": "[devices]\n" + btrfsDevices + "[signatures]\n" + btrfsSignatures + "[systems]\n" + systems(150, "fstab UUID=u /a b c\n"),
		"tables of keys": "[devices]\n" + luksDevices + "[signatures]\n" + luksSignatures + "[systems]\n" + repeat(180, func(i int) string {
			return "system sda1 id=x\n" + strings.Repeat("fstab LABEL=l /a b c\n", 100) + strings.Repeat("crypt c UUID=u /a/b:LABEL=l /a/b\n", 64)
		}),
		"tables of keys with long paths": "[devices]\n" + luksDevices[:strings.Index(luksDevices, "dev sda21 ")] +
			"[signatures]\n" + luksSignatures[:strings.Index(luksSignatures, "sig sda21 ")] + "[systems]\n" + repeat(130, func(i int) string {
			return "system sda1 id=x\n" + strings.Repeat("fstab /dev/-/- /a b c\n", 256) + strings.Repeat("crypt c UUID=u /a/b /a/b\n", 64)
		}),
		"mounts of everything": "[devices]\n" + btrfsDevices + "[signatures]\n" + btrfsSignatures + "[mounts]\n" +
			repeat(4*maxDevices, func(i int) string { return fmt.Sprintf("mount 8:1 btrfs / /%d /dev/sda1 /dev/sda2\n", i) }),
		"data sets of one pool": "[devices]\n" + zfsDevices + "[signatures]\n" + zfsSignatures + "[mounts]\n" +
			repeat(4*maxDevices, func(i int) string { return fmt.Sprintf("mount 0:1 zfs / /%d l/%d -\n", i, i) }) +
			"[sets]\n" + repeat(1024, func(i int) string { return "pool l u 1 1 1 ONLINE\n" }) + repeat(maxDevices, func(i int) string { return "btrfs u 600 1 1\n" }),
		// the same nothing is known of each disk, and all volumes are on all
		"disks that cannot be told apart": "[devices]\n" + repeat(maxDisks, func(i int) string { return fmt.Sprintf("dev sd%d size=2048\n", i) }) +
			repeat(250, func(i int) string {
				return fmt.Sprintf("dev dm-%d size=1 virtual=1 dm=g-v%d dmuuid=LVM-g%d slaves=%s\n", i, i, i, names(maxDisks, "sd%d"))
			}) + "[signatures]\n" + repeat(maxDisks, func(i int) string { return fmt.Sprintf("sig sd%d type=LVM2_member uuid=p%d\n", i, i) }) +
			repeat(250, func(i int) string { return fmt.Sprintf("sig dm-%d type=ext4 uuid=u%d\n", i, i) }),
		"arrays of everything": "[devices]\n" + raidDevices + repeat(10, func(i int) string {
			return fmt.Sprintf("dev md%d size=1 virtual=1 md=raid1 slaves=%s\n", i, names(500, "sda%d"))
		}) + "[signatures]\n" + raidSignatures + "[sets]\n" + repeat(maxDevices, func(i int) string { return fmt.Sprintf("member sda1 uuid=%x name=n\n", i) }),
	}
}

// maxAllocs is how many allocations there may be for a byte of the output.
// They grow with the work, and do not depend on how fast it is done here.
// Each of the answers takes less than one.
const maxAllocs = 5

// TestBigOutput: whatever a server sends, it is read in a moment. What is
// laborious here would take a program that compares everything with
// everything from minutes to years.
func TestBigOutput(t *testing.T) {
	for name, text := range hostile() {
		t.Run(name, func(t *testing.T) {
			out := output(FromRescue, text)
			if len(out) > MaxOutput {
				t.Fatalf("it has %d bytes", len(out))
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			s, err := Parse(testMarker, out)
			d := time.Since(start)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatal(err)
			}
			if n := after.Mallocs - before.Mallocs; n > uint64(maxAllocs*len(out)) {
				t.Errorf("%d bytes took %d allocations", len(out), n)
			} else {
				t.Logf("%d bytes took %.2f allocations for each", len(out), float64(n)/float64(len(out)))
			}
			fit(t, s)
			t.Logf("%d bytes took %v, and %v with its texts: %s", len(out), d, time.Since(start), s.Sentence())
			if s.Word() == Blank || s.Word() == OldSystem {
				t.Errorf("it is %s", s.Word())
			}
			if d := time.Since(start); d > time.Minute {
				t.Errorf("it took %v", d)
			}

			// nor do decisions about such a server
			start = time.Now()
			wishes := []Wish{{Way: WayErase}, {Way: WayDisks}, {Way: WayDisks}}
			for i, k := range s.Disks {
				wishes[1].Disks = append(wishes[1].Disks, DiskWish{k.Key, UseErase})
				wishes[2].Disks = append(wishes[2].Disks, DiskWish{k.Key, []string{UseErase, UseLeave}[i%2]})
			}
			made := 0
			for _, w := range wishes {
				if len(w.Disks) > 0 {
					w.Disks[0].Use = UseSystem
				}
				d, _ := s.Decide(w)
				if d == nil {
					continue
				}
				made++
				half := &Written{Disks: d.Write, Tables: []string{"t"}}
				d.Check(s, nil)
				d.Check(s, half)
				d.Targets(s, half)
				d.After(s)
			}
			t.Logf("%d decisions took %v", made, time.Since(start))
			if d := time.Since(start); d > time.Minute {
				t.Errorf("decisions took %v", d)
			}
		})
	}
}

// TestTooMuch: more of one kind than the script can write is an error
// before anything is made of it.
func TestTooMuch(t *testing.T) {
	for typ, fields := range map[string]string{
		"dev": "devices sda", "mount": "mounts a b c d e f", "lv": "volumes a b c d e f g h i", "fstab": "systems a b c d", "folder": "folders /srv 1", "uid": "about 0",
	} {
		section, values, _ := strings.Cut(fields, " ")
		n := max(1, most[typ])
		text := func(n int) string {
			return "[" + section + "]\n" + map[bool]string{true: "system - id=x\n"}[section == "systems"] + strings.Repeat(typ+" "+values+"\n", n)
		}
		for _, more := range []int{0, 1} {
			body := text(n + more)
			switch section {
			case "about":
				body += "mode running\n[devices]\n"
			case "devices":
			default:
				body = "[devices]\n" + body
			}
			_, err := Parse(testMarker, output(FromRunning, body))
			if (err != nil) != (more > 0) || err != nil && !strings.Contains(err.Error(), "section "+section+", line") {
				t.Errorf("%d records %s: %v", n+more, typ, err)
			}
		}
	}
	// of a system's own there can be as many for the next one
	if _, err := Parse(testMarker, output(FromRunning, "[devices]\n[systems]\n"+strings.Repeat("system - id=x\n"+strings.Repeat("fstab a b c d\n", most["fstab"]), 3))); err != nil {
		t.Error(err)
	}
	if _, err := Parse(testMarker, output(FromRunning, "[devices]\n"+strings.Repeat("dev dm-1 slaves="+strings.Repeat("a,", 999)+"a\n", 70))); err == nil || !strings.Contains(err.Error(), "section devices, line 78") {
		t.Errorf("70000 devices under others: %v", err)
	}
}

// TestNamesOfDevices: the kernel's names are short and plain. Others would
// make a survey large by standing in it many times.
func TestNamesOfDevices(t *testing.T) {
	for name, good := range map[string]bool{
		"sda": true, "nvme0n1p1": true, "cciss!c0d0p1": true, "mmcblk0boot0": true, "md_d0": true, "md_my-array.1": true, strings.Repeat("a", 32): true,
		strings.Repeat("a", 33): false, "~": false, "a/b": false, "<script>": false, `a\040b`: false, "\u00e4": false,
	} {
		_, err := Parse(testMarker, output(FromRunning, "[devices]\ndev sda size=1\ndev "+name+" size=1"))
		if (err == nil) != good || err != nil && !strings.HasSuffix(err.Error(), "section devices, line 14: no name of a device") {
			t.Errorf("%q: %v", name, err)
		}
	}
	// 64 disks that are one have 63 further names each
	var b strings.Builder
	for i := range maxDisks {
		fmt.Fprintf(&b, "dev %s%02d size=100 wwid=naa.5000cca0000000c3\n", strings.Repeat("d", 30), i)
	}
	s := look(t, FromRunning, "[devices]\n"+b.String())
	fit(t, s)
	if n := len(s.Disks[0].SeenAs); n != 16 || s.Disks[0].Unusable != UnusableMultipath {
		t.Errorf("the disk has %d further names: %+v", n, s.Disks[0])
	}
}
