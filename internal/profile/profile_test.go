package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func repoFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "profiles", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fakeResolver(ref string) ([]string, error) {
	switch ref {
	case "ump":
		return []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOiy2Pa5thF4H4bUQ5+xccU90Xt+8VpqYwHR9OKucTeN ump@test"}, nil
	case "local":
		return nil, nil
	case "agent":
		return []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFMuCiD2rTA/oSMVg0nhlB+wcM4K0BBRvt44SxPJz6W2 me@laptop", "# a comment", ""}, nil
	}
	if IsKeyLine(ref) {
		return []string{ref}, nil
	}
	return nil, os.ErrNotExist
}

func TestDefaultProfileAndLayouts(t *testing.T) {
	p, err := Parse(repoFile(t, "ubuntu-26.04.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	layouts, err := ParseLayouts(repoFile(t, "layouts.yaml"))
	firewalls, err := ParseFirewalls(repoFile(t, "firewalls.yaml"))
	users, _ := ParseUsers(repoFile(t, "users.yaml"))
	userdata, uerr := ParseUserdata(repoFile(t, "userdata.yaml"))
	if uerr != nil {
		t.Fatal(uerr)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lvm-linear", "lvm-striped", "lvm-raid1", "lvm-example"} {
		l, ok := layouts[name]
		if !ok {
			t.Fatalf("layout %s missing", name)
		}
		if err := l.Validate(); err != nil {
			t.Errorf("layout %s: %v", name, err)
		}
	}
	spec, err := p.Resolve(layouts, firewalls, users, userdata, fakeResolver)
	if err != nil {
		t.Fatal(err)
	}
	if spec.OS != "ubuntu-26.04" || spec.Timezone != "UTC" || spec.Kernel.Mitigations || spec.Kernel.IPv6 || spec.Layout.Name != "lvm-linear" || len(spec.Layout.Parts) != 5 {
		t.Errorf("spec: %+v", spec)
	}
	if len(spec.Users) != 1 || spec.Users[0].Name != "ump" || !spec.Users[0].Sudo || len(spec.Users[0].Keys) != 1 || !strings.HasPrefix(spec.Users[0].Keys[0], "ssh-ed25519 ") || spec.Users[0].Shell != "/bin/bash" {
		t.Errorf("users: %+v", spec.Users)
	}
	if spec.Admin() != "ump" || !spec.Network.Rename {
		t.Errorf("admin %q, network %+v", spec.Admin(), spec.Network)
	}
	if spec.Firewall.Policy != "drop" || len(spec.Firewall.Allow) != 2 || spec.Firewall.Allow[0].Proto != "icmp" || spec.Firewall.Allow[1] != (Allow{Proto: "tcp", Port: "22"}) {
		t.Errorf("firewall: %+v", spec.Firewall)
	}
	if len(spec.Userdata) != 1 || spec.Userdata[0].Name != "ubuntu" || spec.Userdata[0].Type != "bash" || !strings.Contains(spec.Userdata[0].Script, "set -euo pipefail") {
		t.Errorf("userdata %v", spec.Userdata)
	}
	data, err := spec.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"os", "hostname", "timezone", "storage", "kernel", "layout", "users", "userdata", "firewall", "network", "profile"} {
		if _, ok := back[key]; !ok {
			t.Errorf("json lacks %s", key)
		}
	}
	if len(back) != 11 {
		t.Errorf("json has %d keys:\n%s", len(back), data)
	}
	if !strings.Contains(string(data), `"userdata": [`) || !strings.Contains(string(data), `"name": "ubuntu"`) || !strings.Contains(string(data), `"allow": [`) {
		t.Errorf("json:\n%s", data)
	}
}

func TestProfileFeatures(t *testing.T) {
	src := `
name: full
os: ubuntu-26.04
kernel: {mitigations: true, ipv6: true, extra: "console=ttyS0"}
disks:
  parts:
    - {type: slice, target: [first], size: 1M, filesystem: bios}
    - {type: slice, target: [first], size: 512M, filesystem: efi, mountpoint: /boot/efi}
    - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
    - {type: md, target: ["sd.*"], size: rest, raid: 1, filesystem: lvm, vg: vg0}
    - {type: lvm, vg: vg0, name: swap, size: 4G, filesystem: swap}
    - {type: lvm, vg: vg0, name: root, size: 30%, filesystem: xfs, mountpoint: /}
    - {type: lvm, vg: vg0, name: home, size: rest, raid: 0, filesystem: ext4, mountpoint: /home}
users:
  - name: root
    keys: [ump, agent]
  - name: ops
    sudo: true
    groups: [adm]
    shell: /bin/zsh
    keys: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFMuCiD2rTA/oSMVg0nhlB+wcM4K0BBRvt44SxPJz6W2 ops@x", agent]
userdata: [{name: web, script: "apt-get install -y nginx\n"}]
firewall:
  policy: drop
  allow: [icmp, ssh, tcp/80, udp/53, "tcp/8000-8100", {proto: tcp, port: 443, from: 10.0.0.0/8}]
provision:
  type: ansible-pull
  repo: https://git.example.net/infra.git
  playbook: site.yml
`
	p, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := p.Resolve(nil, nil, nil, nil, fakeResolver)
	if err != nil {
		t.Fatal(err)
	}
	if !spec.Kernel.Mitigations || !spec.Kernel.IPv6 || spec.Kernel.Extra != "console=ttyS0" {
		t.Errorf("kernel: %+v", spec.Kernel)
	}
	if spec.Layout.Name != "inline" || len(spec.Layout.Parts) != 7 || *spec.Layout.Parts[3].Raid != 1 {
		t.Errorf("layout: %+v", spec.Layout)
	}
	if len(spec.Users) != 2 || len(spec.Users[0].Keys) != 2 || spec.Users[1].Name != "ops" || !spec.Users[1].Sudo || spec.Users[1].Shell != "/bin/zsh" || len(spec.Users[1].Keys) != 2 {
		t.Errorf("users: %+v", spec.Users)
	}
	if len(spec.Firewall.Allow) != 6 || spec.Firewall.Allow[4] != (Allow{Proto: "tcp", Port: "8000-8100"}) || spec.Firewall.Allow[5] != (Allow{Proto: "tcp", Port: "443", From: "10.0.0.0/8"}) {
		t.Errorf("firewall: %+v", spec.Firewall.Allow)
	}
	// the provision section of an older profile is read and ignored: not
	// in the specification, not written back
	if data, _ := spec.JSON(); strings.Contains(string(data), "provision") || strings.Contains(string(data), "ansible-pull") {
		t.Errorf("provision in the specification:\n%s", data)
	}
	if out, _ := yaml.Marshal(p); strings.Contains(string(out), "provision") {
		t.Errorf("provision written back:\n%s", out)
	}
	if len(spec.Userdata) != 1 || spec.Userdata[0].Name != "web" || spec.Userdata[0].Type != "bash" || spec.Userdata[0].Script != "apt-get install -y nginx\n" {
		t.Errorf("userdata: %+v", spec.Userdata)
	}
}

// TestProvisionIgnored: the provision section of older profiles, in
// whatever shape, is accepted and changes nothing.
func TestProvisionIgnored(t *testing.T) {
	base := "name: t\nos: ubuntu-26.04\ndisks: lvm-linear\nusers:\n  - {name: root, keys: [ump]}\n"
	layouts, _ := ParseLayouts(repoFile(t, "layouts.yaml"))
	plain, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := plain.Resolve(layouts, nil, nil, nil, fakeResolver)
	wantJSON, _ := want.JSON()
	for _, section := range []string{"provision: {type: none}", "provision: {type: ansible-bootstrap}", "provision: {type: chef, repo: x}", "provision: none", "provision: [a, b]"} {
		p, err := Parse([]byte(base + section + "\n"))
		if err != nil {
			t.Errorf("%s: %v", section, err)
			continue
		}
		spec, err := p.Resolve(layouts, nil, nil, nil, fakeResolver)
		if err != nil {
			t.Errorf("%s: %v", section, err)
			continue
		}
		if got, _ := spec.JSON(); string(got) != string(wantJSON) {
			t.Errorf("%s: specification\n%s", section, got)
		}
	}
}

func TestProfileErrors(t *testing.T) {
	layouts, _ := ParseLayouts(repoFile(t, "layouts.yaml"))
	firewalls, _ := ParseFirewalls(repoFile(t, "firewalls.yaml"))
	userdata, _ := ParseUserdata(repoFile(t, "userdata.yaml"))
	users, _ := ParseUsers(repoFile(t, "users.yaml"))
	base := "name: t\nos: ubuntu-26.04\nusers:\n  - {name: root, keys: [ump]}\n"
	cases := []struct {
		name, src, want string
	}{
		{"unknown field", base + "disks: lvm-linear\ncolour: red\n", "field colour not found"},
		{"unknown layout", base + "disks: nope\n", `layout "nope" is not in layouts.yaml (known: lvm-example, lvm-linear, lvm-raid1, lvm-striped, zfs, zfs-mirror, zfs-raidz; ump config os update fetches the published ones)`},
		{"no users", "name: t\nos: ubuntu-26.04\ndisks: lvm-linear\nusers: []\n", "no users"},
		{"user without keys", "name: t\nos: ubuntu-26.04\ndisks: lvm-linear\nusers:\n  - {name: root, keys: []}\n", "has no keys"},
		{"bad user name", "name: t\nos: ubuntu-26.04\ndisks: lvm-linear\nusers:\n  - {name: Root, keys: [ump]}\n", `user name "Root" is not valid`},
		{"bad key ref", "name: t\nos: ubuntu-26.04\ndisks: lvm-linear\nusers:\n  - {name: root, keys: [nothing]}\n", `key "nothing"`},
		{"bad firewall", base + "disks: lvm-linear\nfirewall: {policy: drop, allow: [tcp/99999]}\n", "port 99999 is out of range"},
		{"bad firewall entry", base + "disks: lvm-linear\nfirewall: {policy: drop, allow: [smtp]}\n", `"smtp" is not icmp, ssh, tcp/PORT or udp/PORT`},
		{"bad policy", base + "disks: lvm-linear\nfirewall: {policy: deny}\n", `policy "deny" is not accept or drop`},
		{"unknown firewall", base + "disks: lvm-linear\nfirewall: nope\n", `firewall "nope" is not in firewalls.yaml`},
		{"no admin", "os: ubuntu-26.04\ndisks: lvm-linear\nusers:\n  - {name: ops, keys: [ump]}\n", "no user has sudo and root is not listed"},
		{"unknown user", "os: ubuntu-26.04\ndisks: lvm-linear\nusers: [nobody]\n", `user "nobody" is not in users.yaml (known: ump; ump config os update fetches the published ones)`},
		{"user twice", "os: ubuntu-26.04\ndisks: lvm-linear\nusers: [ump, {name: ump, sudo: true, keys: [ump]}]\n", "user ump is listed twice"},
		{"bad userdata name", base + "disks: lvm-linear\nuserdata: [\"rm -rf\"]\n", "is not a userdata name"},
		{"unknown userdata", base + "disks: lvm-linear\nuserdata: [nope]\n", `userdata "nope" is not in userdata.yaml`},
		{"empty userdata", base + "disks: lvm-linear\nuserdata: [{name: x, script: \"\"}]\n", "the script is empty"},
		{"userdata type", base + "disks: lvm-linear\nuserdata: [{name: x, type: chef, script: x}]\n", `type "chef" is not bash, nix`},
		{"two roots", base + "disks:\n  parts:\n    - {type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /}\n    - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /}\n", "mountpoint / is used twice"},
		{"root on lvm without boot", base + "disks:\n  parts:\n    - {type: slice, target: [first], size: rest, filesystem: lvm, vg: v}\n    - {type: lvm, vg: v, name: root, size: rest, filesystem: ext4, mountpoint: /}\n", "/boot must be a slice of its own"},
		{"lvm before vg", base + "disks:\n  parts:\n    - {type: lvm, vg: v, name: root, size: rest, filesystem: ext4, mountpoint: /}\n", `vg "v" is not made by an earlier slice or md part`},
		{"bad size", base + "disks:\n  parts:\n    - {type: slice, target: [first], size: big, filesystem: ext4, mountpoint: /}\n", `size "big"`},
		{"md without raid", base + "disks:\n  parts:\n    - {type: md, target: [first], size: rest, filesystem: ext4, mountpoint: /}\n", "an md part needs a raid level"},
		{"bad target", base + "disks:\n  parts:\n    - {type: slice, target: [\"(\"], size: rest, filesystem: ext4, mountpoint: /}\n", `target "("`},
		{"no root", base + "disks:\n  parts:\n    - {type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /data}\n", "no part is mounted at /"},
	}
	for _, c := range cases {
		p, err := Parse([]byte(c.src))
		if err == nil {
			_, err = p.Resolve(layouts, firewalls, users, userdata, fakeResolver)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
	}
}

func TestSet(t *testing.T) {
	layouts, _ := ParseLayouts(repoFile(t, "layouts.yaml"))
	firewalls, _ := ParseFirewalls(repoFile(t, "firewalls.yaml"))
	userdata, _ := ParseUserdata(repoFile(t, "userdata.yaml"))
	users, _ := ParseUsers(repoFile(t, "users.yaml"))
	p, err := Parse(repoFile(t, "ubuntu-26.04.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	q, err := p.Set([]string{"disks=lvm-striped", "kernel.ipv6=true", "kernel.extra=quiet splash", "users[0]={name: ump, sudo: true, keys: [ump, agent]}", "users[ump].shell=/bin/bash",
		"userdata=[ubuntu]", "users[+]={name: ops, sudo: true, keys: [ump]}", "network.rename=false", "firewall={policy: drop, allow: [icmp, ssh, tcp/80]}", "timezone=Europe/Berlin"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Disks.Name != "lvm-linear" || *p.Kernel.IPv6 || len(p.Users) != 1 || p.Users[0].Name != "ump" || p.Users[0].User != nil {
		t.Errorf("the original changed: %+v", p)
	}
	spec, err := q.Resolve(layouts, firewalls, users, userdata, fakeResolver)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Layout.Name != "lvm-striped" || !spec.Kernel.IPv6 || spec.Kernel.Mitigations || spec.Kernel.Extra != "quiet splash" || spec.Timezone != "Europe/Berlin" || spec.Network.Rename {
		t.Errorf("spec: %+v", spec)
	}
	if len(spec.Users) != 2 || spec.Users[0].Shell != "/bin/bash" || len(spec.Users[0].Keys) != 2 || spec.Users[1].Name != "ops" || !spec.Users[1].Sudo {
		t.Errorf("users: %+v", spec.Users)
	}
	if len(spec.Userdata) != 1 || spec.Userdata[0].Name != "ubuntu" || len(spec.Firewall.Allow) != 3 || spec.Firewall.Allow[2].Port != "80" {
		t.Errorf("userdata %v, firewall %+v", spec.Userdata, spec.Firewall)
	}
	for _, c := range []struct{ set, want string }{
		{"nope=1", "field nope not found"},
		{"kernel.colour=blue", "field colour not found"},
		{"users[3].shell=/bin/sh", "users has 1 entries, no index 3"},
		{"users[bob].shell=/bin/sh", `no entry of users named "bob"`},
		{"users[0].shell=/bin/sh", "users[0] is not a mapping"},
		{"disks", "expected FIELD=VALUE"},
		{"userdata=[a", "is not YAML"},
		{"os.name=x", "os is not a mapping"},
	} {
		if _, err := p.Set([]string{c.set}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.set, err, c.want)
		}
	}
}

func TestNixOSProfileAndUserdataTypes(t *testing.T) {
	layouts, _ := ParseLayouts(repoFile(t, "layouts.yaml"))
	firewalls, _ := ParseFirewalls(repoFile(t, "firewalls.yaml"))
	users, _ := ParseUsers(repoFile(t, "users.yaml"))
	userdata, err := ParseUserdata(repoFile(t, "userdata.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(repoFile(t, "nixos-25.11.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := p.Resolve(layouts, firewalls, users, userdata, fakeResolver)
	if err != nil {
		t.Fatal(err)
	}
	if spec.OS != "nixos-25.11" || len(spec.Userdata) != 1 || spec.Userdata[0].Type != "nix" || !strings.Contains(spec.Userdata[0].Script, "{ config, lib, pkgs, ... }:") {
		t.Errorf("nixos spec: %+v", spec.Userdata)
	}
	if Family("nixos-25.11") != "nixos" || Family("ubuntu-26.04") != "image" || UserdataType("nixos") != "nix" || UserdataType("image") != "bash" {
		t.Error("families")
	}
	// the other way round, in both directions, is refused by name
	q, _ := p.Set([]string{"userdata=[ubuntu]"})
	if _, err := q.Resolve(layouts, firewalls, users, userdata, fakeResolver); err == nil || !strings.Contains(err.Error(), "userdata ubuntu is bash, and nixos-25.11 takes nix userdata") {
		t.Errorf("bash on nixos: %v", err)
	}
	u, _ := Parse(repoFile(t, "ubuntu-26.04.yaml"))
	u, _ = u.Set([]string{"userdata=[nixos]"})
	if _, err := u.Resolve(layouts, firewalls, users, userdata, fakeResolver); err == nil || !strings.Contains(err.Error(), "userdata nixos is nix, and ubuntu-26.04 takes bash userdata") {
		t.Errorf("nix on ubuntu: %v", err)
	}
}

func TestDebianProfiles(t *testing.T) {
	layouts, _ := ParseLayouts(repoFile(t, "layouts.yaml"))
	firewalls, _ := ParseFirewalls(repoFile(t, "firewalls.yaml"))
	users, _ := ParseUsers(repoFile(t, "users.yaml"))
	userdata, _ := ParseUserdata(repoFile(t, "userdata.yaml"))
	for _, name := range []string{"debian-13", "debian-12"} {
		p, err := Parse(repoFile(t, name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		spec, err := p.Resolve(layouts, firewalls, users, userdata, fakeResolver)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if spec.OS != name || Family(spec.OS) != "image" || len(spec.Userdata) != 1 || spec.Userdata[0].Name != "debian" || spec.Userdata[0].Type != "bash" {
			t.Errorf("%s: os %s, userdata %+v", name, spec.OS, spec.Userdata)
		}
	}
}

// TestInlineTyposRefused: a misspelt key inside an inline firewall,
// user, layout or userdata, or a firewall rule, is an error like one at
// the top of the file, not a silently dropped setting.
func TestInlineTyposRefused(t *testing.T) {
	base := "name: t\nos: ubuntu-26.04\ndisks: lvm-linear\nusers:\n  - {name: root, keys: [ump]}\n"
	for _, c := range []struct{ name, yaml, want string }{
		{"firewall", base + "firewall:\n  policy: drop\n  alow: [ssh]\n", "line 8: field alow not found in type profile.Firewall"},
		{"rule", base + "firewall:\n  policy: drop\n  allow:\n    - {proto: tcp, port: \"22\", form: 10.0.0.0/8}\n", "field form not found in type profile.plain"},
		{"user", "name: t\nos: ubuntu-26.04\ndisks: lvm-linear\nusers:\n  - {name: root, keys: [ump], suod: true}\n", "field suod not found in type profile.User"},
		{"layout", "name: t\nos: ubuntu-26.04\nusers:\n  - {name: root, keys: [ump]}\ndisks:\n  prats: []\n", "field prats not found in type profile.Layout"},
	} {
		_, err := Parse([]byte(c.yaml))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := Parse([]byte(base + "firewall:\n  policy: drop\n  allow:\n    - ssh\n    - {proto: tcp, port: \"443\", from: 10.0.0.0/8}\n")); err != nil {
		t.Errorf("a correct inline firewall: %v", err)
	}
	if _, err := ParseFirewalls([]byte("firewalls:\n  web:\n    allow:\n      - {proto: tcp, port: \"80\", form: 10.0.0.0/8}\n")); err == nil || !strings.Contains(err.Error(), "field form not found") {
		t.Errorf("firewalls.yaml rule typo: %v", err)
	}
}

// TestKeepDataLayoutNameIsTaken: no layout has the name a keep-data
// installation is recorded with.
func TestKeepDataLayoutNameIsTaken(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "profiles", "layouts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	layouts, err := ParseLayouts(data)
	if err != nil {
		t.Fatal(err)
	}
	l := layouts["lvm-linear"]
	if err := l.Validate(); err != nil {
		t.Fatalf("lvm-linear: %v", err)
	}
	// the same layout under the name: the name alone is refused
	l.Name = KeepDataLayout
	if err := l.Validate(); err == nil || err.Error() != "layout keep-data: the name is taken: it is what an installation that kept the data is recorded with (ump server reinstall --keep-data), which applies no layout; give the layout another name" {
		t.Errorf("a layout named keep-data: %v", err)
	}
}

// TestFreeBSDProfilesAndZFSLayouts: the published FreeBSD profiles
// resolve with the published ZFS layouts and bash userdata, and a ZFS
// layout and FreeBSD go together and with nothing else.
func TestFreeBSDProfilesAndZFSLayouts(t *testing.T) {
	layouts, err := ParseLayouts(repoFile(t, "layouts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	firewalls, _ := ParseFirewalls(repoFile(t, "firewalls.yaml"))
	users, _ := ParseUsers(repoFile(t, "users.yaml"))
	userdata, _ := ParseUserdata(repoFile(t, "userdata.yaml"))
	// (the level of each: none a stripe, 1 a mirror, 5 raidz)
	for name, raid := range map[string]int{"zfs": -1, "zfs-mirror": 1, "zfs-raidz": 5} {
		l := layouts[name]
		if l == nil {
			t.Fatalf("layout %s missing", name)
		}
		if err := l.Validate(); err != nil || !l.IsZFS() {
			t.Errorf("layout %s: %v, zfs %v", name, err, l.IsZFS())
		}
		p := l.Parts[len(l.Parts)-1]
		if len(l.Parts) != 4 || p.Type != "zfs" || p.Name != "zroot" || p.Mountpoint != "/" || p.Size != "rest" || p.Filesystem != "" {
			t.Errorf("layout %s: %+v", name, l.Parts)
		}
		if (raid < 0 && p.Raid != nil) || (raid >= 0 && (p.Raid == nil || *p.Raid != raid)) {
			t.Errorf("layout %s: raid %v, want %d (-1: none)", name, p.Raid, raid)
		}
	}
	for _, name := range []string{"lvm-linear", "lvm-striped", "lvm-raid1", "lvm-example"} {
		if layouts[name].IsZFS() {
			t.Errorf("layout %s is no ZFS layout", name)
		}
	}
	if Family("freebsd-15.1") != "freebsd" || Family("freebsd-14.5") != "freebsd" || Family("freebsd-mine") != "freebsd" || UserdataType("freebsd") != "bash" {
		t.Error("families")
	}
	for _, name := range []string{"freebsd-15.1", "freebsd-14.5"} {
		p, err := Parse(repoFile(t, name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		spec, err := p.Resolve(layouts, firewalls, users, userdata, fakeResolver)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if spec.OS != name || spec.Layout.Name != "zfs" || len(spec.Userdata) != 1 || spec.Userdata[0].Name != "freebsd" || spec.Userdata[0].Type != "bash" || spec.Admin() != "ump" || spec.Users[0].Shell != "/bin/bash" || !spec.Network.Rename || spec.Firewall.Policy != "drop" {
			t.Errorf("%s: %+v", name, spec)
		}
		data, _ := spec.JSON()
		if !strings.Contains(string(data), `"type": "zfs"`) || !strings.Contains(string(data), `"name": "zroot"`) || strings.Contains(string(data), `"raid"`) || strings.Contains(string(data), `"pool"`) || strings.Contains(string(data), `"vdev"`) {
			t.Errorf("%s: the specification's layout:\n%s", name, data)
		}
		// the other layouts by name, as --layout gives them
		q, _ := p.Set([]string{"disks=zfs-mirror"})
		if spec, err = q.Resolve(layouts, firewalls, users, userdata, fakeResolver); err != nil {
			t.Fatalf("%s with zfs-mirror: %v", name, err)
		}
		if data, _ = spec.JSON(); !strings.Contains(string(data), `"name": "zroot"`) || !strings.Contains(string(data), `"raid": 1`) || strings.Contains(string(data), `"pool"`) || strings.Contains(string(data), `"vdev"`) {
			t.Errorf("%s with zfs-mirror: the specification's layout:\n%s", name, data)
		}
		// a layout of the Linux systems, and userdata of NixOS, are refused
		q, _ = p.Set([]string{"disks=lvm-raid1"})
		if _, err := q.Resolve(layouts, firewalls, users, userdata, fakeResolver); err == nil || err.Error() != "profile "+name+": layout lvm-raid1 has md, LVM or Linux file systems, which "+name+" does not take; its layouts are ZFS ones (zfs, zfs-mirror, zfs-raidz in layouts.yaml)" {
			t.Errorf("%s with lvm-raid1: %v", name, err)
		}
		q, _ = p.Set([]string{"userdata=[nixos]"})
		if _, err := q.Resolve(layouts, firewalls, users, userdata, fakeResolver); err == nil || !strings.Contains(err.Error(), "userdata nixos is nix, and "+name+" takes bash userdata") {
			t.Errorf("%s with nix userdata: %v", name, err)
		}
	}
	// the other way round: another system over a FreeBSD profile, a ZFS
	// layout for another system, FreeBSD over another system's profile
	f, _ := Parse(repoFile(t, "freebsd-15.1.yaml"))
	f, _ = f.Set([]string{"os=ubuntu-26.04"})
	if _, err := f.Resolve(layouts, firewalls, users, userdata, fakeResolver); err == nil || err.Error() != "profile freebsd-15.1: layout zfs is a ZFS layout, which only FreeBSD takes; ubuntu-26.04 takes the others (lvm-linear, ...)" {
		t.Errorf("ubuntu over the FreeBSD profile: %v", err)
	}
	for _, os := range []string{"ubuntu-26.04", "debian-13", "nixos-25.11", "archlinux"} {
		u, err := Parse(repoFile(t, os+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		q, _ := u.Set([]string{"disks=zfs-mirror"})
		if _, err := q.Resolve(layouts, firewalls, users, userdata, fakeResolver); err == nil || err.Error() != "profile "+os+": layout zfs-mirror is a ZFS layout, which only FreeBSD takes; "+os+" takes the others (lvm-linear, ...)" {
			t.Errorf("%s with zfs-mirror: %v", os, err)
		}
		if os == "nixos-25.11" {
			continue
		}
		q, _ = u.Set([]string{"os=freebsd-15.1"})
		if _, err := q.Resolve(layouts, firewalls, users, userdata, fakeResolver); err == nil || err.Error() != "profile "+os+": layout lvm-linear has md, LVM or Linux file systems, which freebsd-15.1 does not take; its layouts are ZFS ones (zfs, zfs-mirror, zfs-raidz in layouts.yaml)" {
			t.Errorf("freebsd-15.1 over %s: %v", os, err)
		}
	}
}

// TestZFSLayoutRules: what makes a layout with a zfs part valid.
func TestZFSLayoutRules(t *testing.T) {
	const boot = "      - {type: slice, target: [first], size: 512K, filesystem: bios}\n      - {type: slice, target: [first], size: 512M, filesystem: efi, mountpoint: /boot/efi}\n"
	layout := func(parts string) *Layout {
		t.Helper()
		layouts, err := ParseLayouts([]byte("layouts:\n  z:\n    parts:\n" + parts))
		if err != nil {
			t.Fatalf("%v:\n%s", err, parts)
		}
		return layouts["z"]
	}
	for _, parts := range []string{
		boot + "      - {type: zfs, target: [\".*\"], size: rest, mountpoint: /}\n",
		boot + "      - {type: slice, target: [\".*\"], size: 4G, filesystem: swap}\n      - {type: zfs, target: [\"nvme.*\", \"sd.*\"], size: 80%, filesystem: zfs, name: tank, raid: 6, mountpoint: /}\n",
		"      - {type: zfs, target: [first], size: 100G, name: a0_b-c, raid: 0, mountpoint: /}\n      - {type: slice, target: [first], index: 128, size: 33M, filesystem: efi, mountpoint: /boot/efi}\n",
		"      - {type: slice, target: [first], size: 1%, filesystem: efi, mountpoint: /boot/efi}\n      - {type: zfs, target: [first], size: rest, mountpoint: /}\n",
		boot + "      - {type: zfs, target: [\".*\"], size: rest, raid: 1, mountpoint: /}\n",
		boot + "      - {type: zfs, target: [\".*\"], size: rest, name: zroot, raid: 5, mountpoint: /}\n",
	} {
		if l := layout(parts); l.Validate() != nil || !l.IsZFS() {
			t.Errorf("%v:\n%s", l.Validate(), parts)
		}
	}
	const zfs = "      - {type: zfs, target: [\".*\"], size: rest, mountpoint: /}\n"
	for _, c := range []struct{ name, parts, want string }{
		{"two pools", boot + zfs + "      - {type: zfs, target: [\"sd.*\"], size: rest, name: tank, mountpoint: /data}\n", "layout z, part 4 (zfs): a second zfs part: one makes the root pool, and no other pool is made in this version"},
		{"a root beside the pool", "      - {type: slice, target: [first], size: 20G, filesystem: ext4, mountpoint: /}\n" + zfs, "layout z, part 2 (zfs): mountpoint / is used twice"},
		{"a pool that is not the root", boot + "      - {type: zfs, target: [\".*\"], size: rest, mountpoint: /data}\n", "layout z, part 3 (zfs): a zfs part is the root pool and needs mountpoint /"},
		{"a pool without a mountpoint", boot + "      - {type: zfs, target: [\".*\"], size: rest}\n", "a zfs part is the root pool and needs mountpoint /"},
		{"a file system", boot + "      - {type: zfs, target: [\".*\"], size: rest, filesystem: ext4, mountpoint: /}\n", `a zfs part has no filesystem but zfs, not "ext4"`},
		{"a level of md and LVM that ZFS has not", boot + "      - {type: zfs, target: [\".*\"], size: rest, raid: 10, mountpoint: /}\n", "layout z, part 3 (zfs): raid 10 is not a level of a ZFS pool (0 a stripe, 1 a mirror, 5 raidz, 6 raidz2)"},
		{"the level 4", boot + "      - {type: zfs, target: [\".*\"], size: rest, raid: 4, mountpoint: /}\n", "raid 4 is not a level of a ZFS pool (0 a stripe, 1 a mirror, 5 raidz, 6 raidz2)"},
		{"a number for raidz3, which has none", boot + "      - {type: zfs, target: [\".*\"], size: rest, raid: 7, mountpoint: /}\n", "raid 7 is not a level of a ZFS pool (0 a stripe, 1 a mirror, 5 raidz, 6 raidz2)"},
		{"a level below zero", boot + "      - {type: zfs, target: [\".*\"], size: rest, raid: -1, mountpoint: /}\n", "raid -1 is not a level of a ZFS pool"},
		{"a reserved pool name", boot + "      - {type: zfs, target: [\".*\"], size: rest, name: mirror0, mountpoint: /}\n", `name "mirror0" is not a name for a ZFS pool`},
		{"a pool name that starts with a digit", boot + "      - {type: zfs, target: [\".*\"], size: rest, name: 9pool, mountpoint: /}\n", `name "9pool" is not a name for a ZFS pool`},
		{"the pool name log", boot + "      - {type: zfs, target: [\".*\"], size: rest, name: log, mountpoint: /}\n", `name "log" is not a name for a ZFS pool`},
		{"a pool name that begins with one of ZFS's words", boot + "      - {type: zfs, target: [\".*\"], size: rest, name: cache0, mountpoint: /}\n", `layout z, part 3 (zfs): name "cache0" is not a name for a ZFS pool (a small letter, then small letters, digits, - and _; none that begins with mirror, raidz, draid, spare, log, cache, special or dedup)`},
		{"a pool name with a capital", boot + "      - {type: zfs, target: [\".*\"], size: rest, name: Tank, mountpoint: /}\n", `name "Tank" is not a name for a ZFS pool`},
		{"a pool name with a dot", boot + "      - {type: zfs, target: [\".*\"], size: rest, name: a.b, mountpoint: /}\n", `name "a.b" is not a name for a ZFS pool`},
		{"an EFI system partition too small", "      - {type: slice, target: [first], size: 32M, filesystem: efi, mountpoint: /boot/efi}\n" + zfs, "layout z, part 1 (slice): an efi part of 32M is too small for FreeBSD's FAT32 (33M at least)"},
		{"an EFI system partition in kilobytes", "      - {type: slice, target: [first], size: 512K, filesystem: efi, mountpoint: /boot/efi}\n" + zfs, "an efi part of 512K is too small"},
		{"no target", boot + "      - {type: zfs, size: rest, mountpoint: /}\n", "layout z, part 3 (zfs): no target"},
		{"a bad target", boot + "      - {type: zfs, target: [\"(\"], size: rest, mountpoint: /}\n", `target "("`},
		{"a bad size", boot + "      - {type: zfs, target: [\".*\"], size: half, mountpoint: /}\n", `size "half"`},
		{"a partition number", boot + "      - {type: zfs, target: [\".*\"], index: 3, size: rest, mountpoint: /}\n", "layout z, part 3 (zfs): a zfs part has target, size, name, raid and mountpoint; no index, label or vg"},
		{"a label", boot + "      - {type: zfs, target: [\".*\"], size: rest, label: root, mountpoint: /}\n", "no index, label or vg"},
		{"a volume group", boot + "      - {type: zfs, target: [\".*\"], size: rest, vg: vg0, mountpoint: /}\n", "no index, label or vg"},
		{"/boot beside the pool", boot + "      - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}\n" + zfs, "layout z, part 3 (slice): beside a zfs part a layout has efi, bios and swap slices only"},
		{"a data slice beside the pool", boot + zfs + "      - {type: slice, target: [\"sd.*\"], size: rest, filesystem: xfs, mountpoint: /data}\n", "layout z, part 4 (slice): beside a zfs part a layout has efi, bios and swap slices only"},
		{"md beside the pool", boot + "      - {type: md, target: [\".*\"], size: 4G, raid: 1, filesystem: swap}\n" + zfs, "layout z, part 3 (md): beside a zfs part a layout has efi, bios and swap slices only"},
		{"lvm beside the pool", boot + "      - {type: slice, target: [\"sd.*\"], size: rest, filesystem: lvm, vg: vg0}\n      - {type: lvm, vg: vg0, name: data, size: rest, filesystem: ext4, mountpoint: /data}\n" + zfs, "layout z, part 3 (slice): beside a zfs part a layout has efi, bios and swap slices only"},
	} {
		if err := layout(c.parts).Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// a part has the fields of every layout and no others: a pool's name
	// is name and its level raid, a number
	for _, c := range []struct{ name, part, want string }{
		{"pool", "{type: zfs, target: [\".*\"], size: rest, pool: zroot, mountpoint: /}", "field pool not found in type profile.Part"},
		{"vdev", "{type: zfs, target: [\".*\"], size: rest, vdev: mirror, mountpoint: /}", "field vdev not found in type profile.Part"},
		{"a level in words", "{type: zfs, target: [\".*\"], size: rest, raid: mirror, mountpoint: /}", "cannot unmarshal !!str `mirror` into int"},
	} {
		if _, err := ParseLayouts([]byte("layouts:\n  z:\n    parts:\n" + boot + "      - " + c.part + "\n")); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s in layouts.yaml: %v, want %q", c.name, err, c.want)
		}
		if _, err := Parse([]byte("name: z\nos: freebsd-15.1\nusers: [ump]\ndisks:\n  parts:\n" + strings.ReplaceAll(boot, "      - ", "    - ") + "    - " + c.part + "\n")); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s in a profile's own layout: %v, want %q", c.name, err, c.want)
		}
	}
	if err := layout("      - {type: raid, target: [first], size: rest, filesystem: ext4, mountpoint: /}\n").Validate(); err == nil || !strings.Contains(err.Error(), `unknown part type "raid" (slice, md, lvm, zfs, image)`) {
		t.Errorf("an unknown type: %v", err)
	}
	if len(ZFSRaid) != 4 || ZFSRaid[0] != "stripe" || ZFSRaid[1] != "mirror" || ZFSRaid[5] != "raidz" || ZFSRaid[6] != "raidz2" {
		t.Errorf("the levels of a pool: %v", ZFSRaid)
	}
}
