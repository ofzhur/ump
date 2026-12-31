// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/provider"
)

// qemuErase is what TestEraseInQEMU keeps from one run to the next, as a
// program that uses the library does.
type qemuErase struct {
	Disks      []disks.DiskRef   `json:"disks"`
	Names      map[string]string `json:"names"`
	Record     string            `json:"record"`
	Checkpoint Checkpoint        `json:"checkpoint"`
}

// TestEraseInQEMU is run by images/test-erase.sh against UMP's rescue system
// in QEMU, which stands for a provider's: it erases disks there. What it does
// is UMP_QEMU_ERASE:
//
//	disks       looks for the disks of UMP_QEMU_DISKS (NAME=SERIAL, or
//	            NAME=SIZE for one that has no serial number), and writes
//	            them down; a new erase begins with it
//	start       calls Erase once
//	unbootable  calls it until nothing starts from the disks any more, and
//	            ends the erase
//	finish      calls it until every disk that is there is erased
//	stop        ends the erase, and says whether it had come to its end
//	two         two callers at once, each with a record of its own, until
//	            both say that the disks are erased
//
// Its other variables:
//
//	UMP_QEMU_SSH  host:port where the machine answers
//	UMP_QEMU_KEY  the file of the private key that opens it
//	UMP_QEMU_JOB  the file that keeps the disks, the record and the
//	              checkpoint in between
func TestEraseInQEMU(t *testing.T) {
	what := qemuEnv("ERASE")
	if qemuEnv("SSH") == "" || what == "" {
		t.Skip("images/test-erase.sh runs it")
	}
	key, err := ssh.ParsePrivateKey(qemuFile(t, "KEY"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	e := &RescueEntry{
		Provider: qemuProvider{}, Machine: provider.Machine{Provider: "qemu", Account: "test", ID: "1", Name: "erase-test", IPv4: "203.0.113.10"},
		Signers: []ssh.Signer{key},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, qemuEnv("SSH"))
		},
		Progress: func(step Step, line string) { fmt.Printf("%s: %s\n", step, line) },
	}
	state := &qemuErase{}
	if what != "disks" {
		if err := json.Unmarshal(qemuFile(t, "JOB"), state); err != nil {
			t.Fatal(err)
		}
	}
	keep := func() {
		data, err := json.Marshal(state)
		if err == nil {
			err = os.WriteFile(qemuEnv("JOB"), data, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	defer keep()
	// each rescue system has a host key of its own, which EnterRescue would
	// have checked
	var host string
	c, err := Dial(ctx, Target{Address: hostPort(e.Machine.IPv4, sshPort), User: "root", Signers: e.Signers, Dial: e.Dial, HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		host = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if what == "disks" {
		state.Names = map[string]string{}
		s, err := Survey(ctx, c, disks.Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range strings.Fields(qemuEnv("DISKS")) {
			name, id, _ := strings.Cut(want, "=")
			n := len(state.Disks)
			for _, d := range s.Disks {
				if own := ownIDs(d.IDs); len(own) > 0 && strings.EqualFold(own[0], id) || len(own) == 0 && fmt.Sprint(d.Size) == id {
					state.Disks = append(state.Disks, disks.DiskRef{Key: d.Key, IDs: d.IDs, Table: d.Table, Size: d.Size, Use: disks.UseErase})
					state.Names[d.Key] = name
				}
			}
			if len(state.Disks) != n+1 {
				t.Fatalf("%d disks are %s", len(state.Disks)-n, want)
			}
		}
		state.Checkpoint = Checkpoint{Format: CheckpointFormat, Server: e.Machine.Ref(), Step: StepInRescue, Way: WayProvider, Address: e.Machine.IPv4}
	}
	state.Checkpoint.HostKeys.Rescue = host
	if what == "disks" {
		return
	}

	// erase calls Erase with a record until the state is as wanted, and says
	// what becomes of each disk
	erase := func(who string, cp *Checkpoint, record *string, want func(EraseState) bool) error {
		said := map[string]string{}
		for {
			s, err := Erase(ctx, e, cp, EraseJob{Disks: state.Disks, Record: *record, Save: func(_ context.Context, r string) error {
				if len(r) > MaxEraseRecord {
					return fmt.Errorf("a record of %d bytes", len(r))
				}
				*record = r
				return nil
			}})
			for _, d := range s.Disks {
				line := string(d.Phase)
				if d.Missing || d.Reason != "" {
					line += ": " + d.Reason
				}
				if said[d.Key] != line {
					said[d.Key] = line
					fmt.Printf("%sdisk %s %s\n", who, state.Names[d.Key], line)
				}
			}
			if s.Unbootable && said[""] == "" {
				said[""] = "unbootable"
				fmt.Printf("%sunbootable\n", who)
			}
			if err != nil || want(s) {
				fmt.Printf("%sfinished %v, %d of %d bytes\n", who, s.Finished, s.Done, s.Total)
				return err
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	once := func(EraseState) bool { return true }
	switch what {
	case "start":
		err = erase("", &state.Checkpoint, &state.Record, once)
	case "unbootable":
		err = errors.Join(erase("", &state.Checkpoint, &state.Record, func(s EraseState) bool { return s.Unbootable }), StopErase(ctx, e, &state.Checkpoint))
	case "finish":
		err = erase("", &state.Checkpoint, &state.Record, finished)
	case "stop":
		err = StopErase(ctx, e, &state.Checkpoint)
	case "two":
		var wg sync.WaitGroup
		var errs [2]error
		var cps [2]Checkpoint
		var records [2]string
		for i := range errs {
			cps[i], records[i] = state.Checkpoint, state.Record
			wg.Go(func() { errs[i] = erase(fmt.Sprintf("caller %d: ", i+1), &cps[i], &records[i], finished) })
		}
		wg.Wait()
		err = errors.Join(errs[:]...)
		state.Record = records[0]
	default:
		t.Fatalf("UMP_QEMU_ERASE is %q", what)
	}
	if err != nil {
		t.Fatal(err)
	}
}
