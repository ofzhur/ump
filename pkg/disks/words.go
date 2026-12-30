// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The words for a server, the first that is true (Survey.Word). All but
// Blank ask for a decision before anything is written.
const (
	// NotLooked: no look, or one without root.
	NotLooked = "not-looked"
	// HasData: a file system, an array or a group that is not the
	// system's, a folder with data on its root, or more on it than a
	// system needs.
	HasData = "has-data"
	// CannotTell: something could not be read or recognised. It counts as
	// data.
	CannotTell = "cannot-tell"
	// OldSystem: only a system, its boot partitions and swap.
	OldSystem = "old-system"
	// Blank: no signature, no table, and all samples read and zero.
	Blank = "blank"
)

// systemUsed is how much a system alone holds at most.
const systemUsed = 10 << 30

// knownFolders are the folders where the data of a server is when it lies
// on the root. install/survey.sh measures the same ones.
var knownFolders = func() []string {
	out := strings.Fields("/srv /data /var/www /var/mail /var/vmail /var/opt /home /root /opt")
	for _, n := range strings.Fields(`cassandra ceph clickhouse consul containerd containers couchdb docker dovecot elasticsearch etcd
		forgejo gitea gitlab glusterd grafana incus influxdb jellyfin jenkins k0s kafka kubelet ldap libvirt loki
		lxc lxd machines mariadb meilisearch minio mongo mongodb mysql nats neo4j nextcloud nomad opensearch
		pgsql plexmediaserver postgresql prometheus rabbitmq rancher redis samba solr valkey vault
		victoria-metrics vz zookeeper`) {
		out = append(out, "/var/lib/"+n)
	}
	return out
}()

// KnownFolders returns the folders that a look measures on the root of a
// system: where the data of a server usually is.
func KnownFolders() []string { return slices.Clone(knownFolders) }

// over says whether a folder holds more than one that nobody put anything
// into. A folder whose measurement did not end does.
func (f Folder) over() bool {
	switch f.Path {
	case "/home", "/root", "/opt":
		return f.Size < 0 || f.Size > 64<<20
	}
	return f.Size < 0 || f.Size > 1<<20
}

// systemPlace are the places where systems mount parts of their own root
// file system (subvolumes, data sets).
var systemPlace = regexp.MustCompile(`^/((boot|usr|nix|\.snapshots)(/.*)?|tmp|var(/(cache|crash|lib|log|spool|tmp))?)?$`)

// data says whether one of the folders of the whole root holds data
// (Options.Folders): one of the known ones, or a place where more of the
// same file system is mounted, when it is over its limit.
func (t *Thing) data(f Folder) bool {
	return f.over() && (slices.Contains(knownFolders, f.Path) || slices.Contains(t.At, f.Path) && !systemPlace.MatchString(f.Path))
}

// Word says what the server holds in one word: not-looked, has-data,
// cannot-tell, old-system or blank, the first that is true. What is on
// volumes of the provider, USB disks and read-only disks does not count.
func (s *Survey) Word() string {
	if s == nil || s.Format != Format || !s.Root {
		return NotLooked
	}
	if s.TooMany > 0 {
		if len(s.Disks) == 0 {
			return CannotTell
		}
		return HasData
	}
	x := s.lookup()
	return s.withAstray(x, s.wordOf(x, func(d *Disk) bool { return !d.hidden() }))
}

// withAstray is the word where what lies on no disk that is known counts as
// well.
func (s *Survey) withAstray(x *lookup, word string) string {
	for i := range s.Things {
		t := &s.Things[i]
		switch {
		case word == HasData || t.Role == RoleEmpty || !x.astray(t):
		case t.Role == RoleData:
			word = HasData
		case t.Role == RoleClosed || word == Blank:
			word = CannotTell
		}
	}
	return word
}

// wordOf is the word for the disks that count.
func (s *Survey) wordOf(x *lookup, counts func(d *Disk) bool) string {
	if !s.Root {
		return NotLooked
	}
	on := func(key string) bool {
		return slices.ContainsFunc(x.disks(key), func(k string) bool { return counts(x.disk[k]) })
	}
	has, unknown, system := false, false, false
	var used int64
	seen := map[string]bool{}
	for i := range s.Things {
		t := &s.Things[i]
		if !on(t.Key) {
			continue
		}
		switch t.Role {
		case RoleData:
			has = true
		case RoleSystem, RoleBoot:
			system = true
			unknown = unknown || t.unsure()
			if k := t.fsKey(); !seen[k] {
				seen[k] = true
				used += max(0, t.Used)
			}
			has = has || slices.ContainsFunc(t.Folders, func(f Folder) bool { return f.Data })
		case RoleSwap, RoleCarrier:
			system = true
		case RoleEmpty:
		default:
			unknown = true
		}
	}
	for i := range s.Groups {
		if g := &s.Groups[i]; slices.ContainsFunc(g.Disks, on) && !x.ofSystem(g) {
			has = true
		}
	}
	for _, n := range s.Notes {
		unknown = unknown || n.Code == NoteLimit || n.Code == NoteUnlisted
	}
	blank, disks := true, 0
	for i := range s.Disks {
		if d := &s.Disks[i]; counts(d) {
			disks++
			blank = blank && d.Word == Blank
		}
	}
	switch {
	case has || used > systemUsed:
		return HasData
	case unknown:
		return CannotTell
	case system && len(s.Systems) > 0:
		return OldSystem
	case blank && disks > 0:
		return Blank
	}
	return CannotTell
}

// unsure says whether how much a system's root holds is not known, or what
// a boot partition holds that is larger than a whole system: it may be
// anything.
func (t *Thing) unsure() bool {
	return t.Used < 0 && (t.Role == RoleSystem || t.Role == RoleBoot && t.Holds != "" && t.Size > systemUsed)
}

// fsKey is the same for things that hold parts of one file system.
func (t *Thing) fsKey() string {
	if v := id(t.Contents, IDFS); v != "" && (t.Holds == "btrfs" || t.Holds == "zfs_member") {
		return t.Holds + v
	}
	return t.Key
}

// ofSystem says whether a group carries a part of a system.
func (x *lookup) ofSystem(g *Group) bool {
	return slices.ContainsFunc(g.Members, func(k string) bool { return x.system[k] })
}

// --- the sentence --------------------------------------------------------

// maxSentence is the most characters of a sentence, maxQuoted those of a
// name in it.
const (
	maxSentence = 256
	maxQuoted   = 40
)

// quote puts a name of the server in double quotes, cut where it is long.
func quote(s string) string {
	if r := []rune(s); len(r) > maxQuoted {
		s = string(r[:maxQuoted-1]) + "…"
	}
	return `"` + strings.ReplaceAll(s, `"`, "'") + `"`
}

// count is a number with its noun: 1 disk, 2 disks.
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// list joins texts as a sentence does: a, b and c.
func list(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// bytesText is a size as disks are sold: 3.1 GB, 740 GB.
func bytesText(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(max(0, n), 10) + " B"
	}
	v, unit := float64(n), -1
	for v >= 999.5 && unit < 5 {
		v /= 1000
		unit++
	}
	prec := 0
	if v < 9.95 {
		prec = 1
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', prec, 64), ".0") + " " + string("KMGTPE"[unit]) + "B"
}

func groupNoun(kind string) string {
	switch kind {
	case GroupLVM:
		return "the volume group"
	case GroupZFS:
		return "the ZFS pool"
	case GroupBtrfs:
		return "the btrfs"
	case GroupCeph:
		return "the Ceph OSD"
	case GroupBcache:
		return "the cache set"
	}
	return "the array"
}

// groupText is a group in the sentence: a volume group "data" with 5
// volumes.
func (s *Survey) groupText(x *lookup, g *Group) string {
	text := groupNoun(g.Kind)
	text = "a" + strings.TrimPrefix(text, "the")
	if strings.HasPrefix(text, "a array") {
		text = "an array"
	}
	if g.Name != "" {
		text += " " + quote(g.Name)
	}
	switch g.Kind {
	case GroupLVM:
		n := 0
		for _, k := range g.Members {
			if t := x.thing[k]; t != nil && (t.Kind == KindVolume || t.Kind == KindSnapshot) {
				n++
			}
		}
		text += " with " + count(n, "volume")
		if n == 0 {
			text = strings.TrimSuffix(text, " with 0 volumes") + " without volumes"
		}
	case GroupBtrfs, GroupZFS:
		text += " over " + count(len(g.Disks)+g.Missing, "disk")
	case GroupArray:
		if len(g.Members) > 0 {
			if t := x.thing[g.Members[0]]; t != nil && t.Role == RoleData && t.Holds != "" {
				text += " with " + t.Holds
			}
		}
	}
	return text
}

// dataText is a thing with data in the sentence.
func (t *Thing) dataText() string {
	text := t.Holds
	switch {
	case t.Holds == "ntfs":
		text = "a Windows file system"
	case t.Holds == "gpt" || t.Holds == "dos":
		return "a volume with a disk of its own, " + quote(t.Name)
	case t.Holds == "jbd" || t.Holds == "xfs_external_log":
		return "the journal of a file system"
	}
	switch {
	case t.Label != "":
		text += " " + quote(t.Label)
	case len(t.At) == 0:
		text += " on " + quote(t.Name)
	}
	if len(t.At) > 0 {
		text += " at " + quote(t.At[0])
	}
	return text
}

// kindNoun is what a closed thing is called in the sentence.
func kindNoun(kind string) string {
	switch kind {
	case KindWholeDisk:
		return "disk"
	case KindPartition, KindArray, KindContainer, KindSnapshot:
		return kind
	}
	return "volume"
}

// closedTexts are the things nothing could look into, like ones together:
// one encrypted disk, locked; 3 partitions with unknown bytes.
func (s *Survey) closedTexts(x *lookup, skip map[string]bool) ([]string, int) {
	type sort struct{ kind, how string }
	var order []sort
	n, total := map[sort]int{}, 0
	for i := range s.Things {
		t := &s.Things[i]
		if t.Role != RoleClosed || skip[t.Key] || !x.counts(t.Key) {
			continue
		}
		k := sort{t.Kind, "closed"}
		switch {
		case lockedTypes[t.Holds]:
			k.how = "locked"
		case t.Holds == HoldsBytes && t.Kind != KindArray && !slices.ContainsFunc(s.Notes, func(n Note) bool { return n.Key == t.Key && n.Code == NoteClosed }):
			k.how = "bytes"
		}
		if n[k]++; n[k] == 1 {
			order = append(order, k)
		}
		total++
	}
	var out []string
	for _, k := range order {
		noun, number := kindNoun(k.kind), "one"
		if n[k] > 1 {
			number, noun = strconv.Itoa(n[k]), noun+"s"
		}
		switch k.how {
		case "locked":
			out = append(out, number+" encrypted "+noun+", locked")
		case "bytes":
			out = append(out, number+" "+noun+" with unknown bytes")
		default:
			out = append(out, number+" closed "+noun)
		}
	}
	return out, total
}

// counts says whether a thing lies on a disk that counts for the server's
// word, or on none that is known.
func (x *lookup) counts(key string) bool {
	on := x.disks(key)
	return len(on) == 0 || slices.ContainsFunc(on, func(k string) bool { return !x.disk[k].hidden() })
}

// Sentence says in at most 256 characters what is there: the systems, then
// what is beside them, at most two by name, then how much is used. Names
// of the server stand in double quotes.
func (s *Survey) Sentence() string {
	word := s.Word()
	if word == NotLooked {
		if s != nil && s.Format == Format && s.From == FromDisks {
			return "not looked at: only which disks there are"
		}
		if s != nil && s.Format == Format && !s.Root {
			return "not looked at: the login is not root and has no sudo"
		}
		return "not looked at"
	}
	if s.TooMany > 0 {
		for _, n := range s.Notes {
			if n.Code == NoteTooMany {
				return cut(n.Text, maxSentence)
			}
		}
		return count(s.TooMany, "thing") + ": too many to list"
	}
	x := s.lookup()
	n, empty := 0, 0
	for i := range s.Disks {
		if d := &s.Disks[i]; !d.hidden() {
			n++
			if d.Word == Blank {
				empty++
			}
		}
	}
	switch {
	case word == Blank && n == 1:
		return "one disk, and it looks empty"
	case word == Blank:
		return count(n, "disk") + ", all look empty"
	case n == 0 && len(s.Disks) == 0:
		return "no disk was found"
	}

	var items []string
	skip, told := map[string]bool{}, map[string]bool{}
	for i := range s.Groups {
		g := &s.Groups[i]
		if !slices.ContainsFunc(g.Disks, x.counts) || x.ofSystem(g) {
			continue
		}
		// an array under a volume group is told with that
		under := g.Kind == GroupArray && len(g.Members) > 0 && x.thing[g.Members[0]] != nil && x.thing[g.Members[0]].Role == RoleCarrier
		if !under && !skip["group"+g.Kind+g.UUID] {
			items = append(items, s.groupText(x, g))
		}
		for _, k := range g.Members {
			x.upward(k, told, func(t *Thing) { skip[t.Key] = true })
		}
	}
	// a journal is told with the file system that needs it
	for i := range s.Things {
		for _, k := range s.Things[i].Needs {
			if t := x.thing[k]; t != nil && (t.Holds == "jbd" || t.Holds == "xfs_external_log") {
				skip[k] = true
			}
		}
	}
	seen := map[string]bool{}
	for i := range s.Things {
		t := &s.Things[i]
		if t.Role == RoleData && !skip[t.Key] && !seen[t.fsKey()] && x.counts(t.Key) {
			seen[t.fsKey()] = true
			items = append(items, t.dataText())
		}
	}
	closed, closedCount := s.closedTexts(x, skip)
	if len(items) < 2 || word == CannotTell {
		items = append(items, closed...)
	}

	var names, folders []string
	for _, y := range s.Systems {
		if t := x.thing[y.Root]; t == nil || x.counts(t.Key) {
			names = append(names, cut(y.Name, maxQuoted))
		} else {
			continue
		}
		if t := x.thing[y.Root]; t != nil {
			for _, f := range t.Folders {
				if f.Data {
					folders = append(folders, f.Path)
				}
			}
		}
	}
	base := ""
	if len(names) > 2 {
		names = append(names[:2], count(len(names)-2, "other system"))
	}
	base = list(names)
	if len(folders) > 0 {
		base += " with data in " + cut(folders[0], maxQuoted)
		switch {
		case len(folders) == 2:
			base += " and " + cut(folders[1], maxQuoted)
		case len(folders) > 2:
			base += ", " + cut(folders[1], maxQuoted) + " and " + count(len(folders)-2, "other folder")
		}
	}
	more := 0
	if len(items) > 2 {
		more = len(items) - 2
		items = items[:2]
	}
	rest := strings.Join(items, " and ")
	if more > 0 {
		rest = items[0] + ", " + items[1] + " and " + strconv.Itoa(more) + " more"
	}
	text := base
	switch {
	case base != "" && rest != "":
		text += ", and " + rest
	case rest != "":
		text = rest
	case base != "" && word == OldSystem:
		text += " only"
	case base == "":
		unused := 0
		for i := range s.Things {
			if t := &s.Things[i]; t.Kind == KindWholeDisk && t.Role == RoleEmpty && x.counts(t.Key) {
				unused++
			}
		}
		switch {
		case n == 0:
			text = "no disk but volumes, USB or read-only disks"
		case unused == 1 && n == 1:
			text = "1 disk with an LVM physical volume that no volume group uses"
		case unused == n:
			text = count(n, "disk") + " with LVM physical volumes that no volume group uses"
		case unused > 0:
			text = count(n, "disk") + " with partitions or LVM physical volumes and nothing in them"
		default:
			text = count(n, "disk") + " with partitions and nothing in them"
		}
	}
	used, some := s.used(x)
	if used > 0 {
		text += ", "
		if !some {
			text += "at least "
		}
		text += bytesText(used) + " used"
	}
	if word == CannotTell {
		switch {
		case closedCount == 1:
			text += ": cannot tell what is in it"
		case closedCount > 1:
			text += ": cannot tell what is in them"
		case slices.ContainsFunc(s.Notes, func(n Note) bool { return n.Code == NoteLimit }):
			text += ": cannot tell what else, the look did not end in its time"
		case slices.ContainsFunc(s.Notes, func(n Note) bool { return n.Code == NoteUnlisted }):
			text += ": cannot tell what else, the volumes of LVM could not be listed"
		case used == 0 && len(names) > 0:
			text += ": cannot tell how much it holds"
		case !some && len(names) > 0:
			text += ": cannot tell how much more"
		}
	}
	return cut(text, maxSentence)
}

// used is what all file systems on the disks that count hold together, and
// whether that is all of it.
func (s *Survey) used(x *lookup) (int64, bool) {
	var sum int64
	all, seen := true, map[string]bool{}
	for i := range s.Things {
		t := &s.Things[i]
		if !x.counts(t.Key) || seen[t.fsKey()] || t.Role != RoleSystem && t.Role != RoleData && t.Role != RoleBoot && t.Role != RoleClosed {
			continue
		}
		seen[t.fsKey()] = true
		switch {
		case t.Used >= 0 && x.astray(t):
			// what lies in a file is in the sum with the file
		case t.Used >= 0 && sum <= math.MaxInt64-t.Used:
			sum += t.Used
		case t.Role != RoleBoot || t.unsure():
			all = false
		}
	}
	return sum, all
}

func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// --- the shape -----------------------------------------------------------

// minorMatters are the systems whose versions are year and month, or whose
// second number is a release of its own.
var minorMatters = map[string]bool{"ubuntu": true, "nixos": true, "alpine": true, "opensuse-leap": true, "amzn": true}

// Shape is the same for servers that look alike: the word, the systems
// without their minor versions, the kinds of disks with their sizes in
// steps of 20 %, the kinds and names of groups. No serial number and no
// used size is in it, so that many servers can be told together.
func (s *Survey) Shape() string {
	lines := []string{"word " + s.Word()}
	if s == nil {
		return digest(16, lines...)
	}
	for _, y := range s.Systems {
		v := y.Version
		n := 1
		if minorMatters[y.ID] {
			n = 2
		}
		if p := strings.Split(v, "."); len(p) > n {
			v = strings.Join(p[:n], ".")
		}
		lines = append(lines, "system "+strings.TrimSuffix(y.Name, y.Version)+v)
	}
	for _, d := range s.Disks {
		step := 0.0
		if d.Size > 0 {
			step = math.Round(math.Log(float64(d.Size)) / math.Log(1.2))
		}
		lines = append(lines, fmt.Sprintf("disk %s %.0f", d.Kind, step))
	}
	for _, g := range s.Groups {
		lines = append(lines, "group "+g.Kind+" "+g.Name)
	}
	slices.Sort(lines[1:])
	return digest(16, lines...)
}
