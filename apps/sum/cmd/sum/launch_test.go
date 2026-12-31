package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/buildinfo"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/service"
)

// fakeService stands in for the user service: starting it serves a host from
// dir in this process, and stopping it closes that host.
type fakeService struct {
	t          *testing.T
	dir        string
	configured bool
	calls      []string
	host       *host.Host
	done       chan error
}

func newFakeService(t *testing.T) *fakeService {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-launch-")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeService{t: t, dir: dir}
	t.Cleanup(func() {
		_ = f.stop()
		os.RemoveAll(dir)
	})
	return f
}

func (f *fakeService) socket() string { return filepath.Join(f.dir, "host.sock") }

func (f *fakeService) serve() error {
	h, err := host.Open(f.dir)
	if err != nil {
		return err
	}
	f.host = h
	f.done = make(chan error, 1)
	go func(done chan error) { done <- h.Serve() }(f.done)
	return nil
}

func (f *fakeService) stop() error {
	if f.host == nil {
		return service.ErrNotRunning
	}
	err := f.host.Close()
	<-f.done
	f.host = nil
	return err
}

func (f *fakeService) supervisor() supervisor {
	record := func(name string, op func() error) func() error {
		return func() error {
			f.calls = append(f.calls, name)
			return op()
		}
	}
	return supervisor{
		configured: func() (bool, error) { return f.configured, nil },
		setup: record("setup", func() error {
			f.configured = true
			return f.serve()
		}),
		start: record("start", f.serve),
		stop:  record("stop", f.stop),
	}
}

func (f *fakeService) ensure(build string) ([]string, error) {
	var statuses []string
	err := ensureHost(f.socket(), build, f.supervisor(), func(status string) { statuses = append(statuses, status) })
	return statuses, err
}

func TestLaunchSetsUpTheServiceOnFirstUse(t *testing.T) {
	f := newFakeService(t)
	statuses, err := f.ensure(buildinfo.String())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.calls, []string{"setup"}) || !reflect.DeepEqual(statuses, []string{"Setting up the host"}) {
		t.Fatalf("calls %v, statuses %v", f.calls, statuses)
	}
	if err = waitForHost(f.socket(), time.Second); err != nil {
		t.Fatalf("host is not answering after launch: %v", err)
	}
}

func TestLaunchStartsAConfiguredStoppedService(t *testing.T) {
	f := newFakeService(t)
	f.configured = true
	statuses, err := f.ensure(buildinfo.String())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.calls, []string{"start"}) || !reflect.DeepEqual(statuses, []string{"Starting the host"}) {
		t.Fatalf("calls %v, statuses %v", f.calls, statuses)
	}
}

func TestLaunchLeavesAHostOfTheSameBuildRunning(t *testing.T) {
	f := newFakeService(t)
	f.configured = true
	if err := f.serve(); err != nil {
		t.Fatal(err)
	}
	if err := waitForHost(f.socket(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	statuses, err := f.ensure(buildinfo.String())
	if err != nil || len(f.calls) != 0 || len(statuses) != 0 {
		t.Fatalf("calls %v, statuses %v, err %v", f.calls, statuses, err)
	}
}

func TestLaunchRestartsASupervisedHostOfAnotherBuildOnce(t *testing.T) {
	f := newFakeService(t)
	f.configured = true
	if err := f.serve(); err != nil {
		t.Fatal(err)
	}
	if err := waitForHost(f.socket(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	first := f.host
	statuses, err := f.ensure("sum 9.9.9 (commit new)")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.calls, []string{"stop", "start"}) || !reflect.DeepEqual(statuses, []string{"Restarting the host", "Starting the host"}) {
		t.Fatalf("calls %v, statuses %v", f.calls, statuses)
	}
	if f.host == first {
		t.Fatal("the host was not replaced")
	}
	if err = waitForHost(f.socket(), time.Second); err != nil {
		t.Fatalf("host is not answering after its restart: %v", err)
	}
}

func TestLaunchUsesAnUnsupervisedHostOfAnotherBuildAsItIs(t *testing.T) {
	f := newFakeService(t)
	if err := f.serve(); err != nil {
		t.Fatal(err)
	}
	if err := waitForHost(f.socket(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	statuses, err := f.ensure("sum 9.9.9 (commit new)")
	if err != nil || len(f.calls) != 0 || len(statuses) != 0 {
		t.Fatalf("calls %v, statuses %v, err %v", f.calls, statuses, err)
	}
}

func TestLaunchReportsAServiceThatCannotBeSetUp(t *testing.T) {
	f := newFakeService(t)
	sv := f.supervisor()
	refused := errors.New("no user service manager")
	sv.setup = func() error { return refused }
	if err := ensureHost(f.socket(), buildinfo.String(), sv, func(string) {}); !errors.Is(err, refused) {
		t.Fatalf("setup failure: %v", err)
	}
}

func TestLaunchChoosesTheFirstSpaceThenTheOnlySpace(t *testing.T) {
	f := newFakeService(t)
	if err := f.serve(); err != nil {
		t.Fatal(err)
	}
	if err := waitForHost(f.socket(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	space, err := chooseSpace(f.socket())
	if err != nil || space != firstSpace {
		t.Fatalf("space on a host with none = %q, %v", space, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err = protocol.Call(ctx, f.socket(), protocol.Request{Command: "send", Space: "work", RequestID: "launch-test", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if space, err = chooseSpace(f.socket()); err != nil || space != "work" {
		t.Fatalf("space on a host with one = %q, %v", space, err)
	}
}

func TestLaunchArgumentsAcceptOnlyAnOptionalSpace(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		space string
		ok    bool
	}{
		{nil, "", true},
		{[]string{"--space", "work"}, "work", true},
		{[]string{"--space", ""}, "", false},
		{[]string{"--space"}, "", false},
		{[]string{"work"}, "", false},
		{[]string{"--space", "work", "extra"}, "", false},
	} {
		space, ok := launchSpace(tc.args)
		if space != tc.space || ok != tc.ok {
			t.Errorf("launchSpace(%v) = %q, %t", tc.args, space, ok)
		}
	}
}
