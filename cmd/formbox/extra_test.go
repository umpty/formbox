package main_test

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests need more than a plain checkout: a file system that is small, or a machine that does nothing else.
// The workflow extra gives them both.

const (
	piece      = 200 << 10
	unbound    = "10000"
	everything = "all"
	formKey    = "form"
	latestKey  = "latest"
	stateKey   = "state"
)

// smallDisk makes a server on a file system of a few megabytes, at the path in FORMBOX_SMALL_DISK.
// A file takes a part of it. The result removes that file.
func smallDisk(t *testing.T, name, free string) (running *server, owner *owner, makeRoom func()) {
	t.Helper()

	small := os.Getenv("FORMBOX_SMALL_DISK")
	if small == "" {
		t.Skip("FORMBOX_SMALL_DISK is not set")
	}

	coverage.Lock()
	t.Cleanup(coverage.Unlock)

	filler, data := filepath.Join(small, "filler"), filepath.Join(small, name)
	check(t, os.WriteFile(filler, make([]byte, 4<<20), 0o600)) //nolint:gosec // whoever runs the test chooses the path

	running = serve(t, data, "--min-free", free, "--rate", unbound)
	owner = settle(t, running)

	t.Cleanup(func() { check(t, os.RemoveAll(data)) }) //nolint:gosec // whoever runs the test chooses the path

	return running, owner, func() { check(t, os.Remove(filler)) } //nolint:gosec // see above
}

// fillUp makes two more forms and sends entries until thirty are refused, and returns the others with the number of their form.
func fillUp(t *testing.T, running *server, owner *owner) map[string]int {
	t.Helper()

	paths := []string{owner.path, newForm(t, running, owner), newForm(t, running, owner)}
	confirmed, refused := map[string]int{}, 0

	for number := 0; refused < 30 && number < 1000; number++ {
		form := number % len(paths)
		message := strconv.Itoa(number) + strings.Repeat("x", piece)

		got, err := call(t, http.DefaultClient, http.MethodPost, running.address+paths[form], url.Values{nameKey: {visitorName}, messageKey: {message}})
		check(t, err)

		switch got.status {
		case http.StatusOK:
			confirmed[message] = form + 1
		case http.StatusServiceUnavailable:
			refused++

			expect(t, "the text comes back", got.body, message)
		default:
			t.Fatalf("status = %d", got.status)
		}
	}

	if refused < 30 || len(confirmed) == 0 {
		t.Fatalf("%d confirmed and %d refused, the disk was never full", len(confirmed), refused)
	}

	t.Logf("%d confirmed, %d refused", len(confirmed), refused)

	return confirmed
}

// The setting leaves nothing free, so that the disk itself gets full.
func TestLosesNothingOnAFullDisk(t *testing.T) { //nolint:paralleltest // it measures the disk
	running, owner, makeRoom := smallDisk(t, "full", "0")
	confirmed := fillUp(t, running, owner)
	intact(t, running, owner, confirmed)

	// There may or may not be a last page for this. It says which, and nothing breaks.
	got, err := call(t, owner.client, http.MethodPost, running.address+"/delete", url.Values{formKey: {"2"}, stateKey: {everything}, latestKey: {"1"}})
	check(t, err)

	if got.status != http.StatusOK && !strings.Contains(got.body, "The disk is full") {
		t.Errorf("delete: %d %s", got.status, got.body)
	}

	running.kill(t)
	running = serve(t, filepath.Join(os.Getenv("FORMBOX_SMALL_DISK"), "full"), "--min-free", "0", "--rate", unbound)
	intact(t, running, owner, confirmed)
	makeRoom()
	check(t, running.send(t, owner.path, "space again"))

	confirmed["space again"] = 1
	intact(t, running, owner, confirmed)
	running.stop(t)
}

// With the part of the disk that is left free, everything but storing goes on.
func TestDeletesWhenItIsFull(t *testing.T) { //nolint:paralleltest // it measures the disk
	running, owner, _ := smallDisk(t, "spare", "6M")
	confirmed := fillUp(t, running, owner)
	submit(t, owner.client, running.address+"/logout", nil)
	submit(t, owner.client, running.address+"/login", url.Values{changing: {phrase}})
	submit(t, owner.client, running.address+"/delete", url.Values{formKey: {"2"}, stateKey: {everything}, latestKey: {"99999"}})

	for message, form := range confirmed {
		if form == 2 {
			delete(confirmed, message)
		}
	}

	intact(t, running, owner, confirmed)

	// It looks at the disk once a second.
	wait(t, "room", func() bool { return running.send(t, owner.path, "space again") == nil })

	confirmed["space again"] = 1
	intact(t, running, owner, confirmed)
	running.stop(t)
}

func intact(t *testing.T, running *server, owner *owner, confirmed map[string]int) {
	t.Helper()

	there := []map[string]int{nil, running.entries(t, owner, 1), running.entries(t, owner, 2), running.entries(t, owner, 3)}
	for message, form := range confirmed {
		if there[form][message] != 1 {
			t.Fatalf("a confirmed entry of form %d is there %d times", form, there[form][message])
		}
	}

	if total := len(there[1]) + len(there[2]) + len(there[3]); total != len(confirmed) {
		t.Fatalf("%d entries are there and %d were confirmed", total, len(confirmed))
	}
}

// TestMeetsItsBudgets measures what docs/brief.md promises. It only runs when FORMBOX_BUDGETS is set.
func TestMeetsItsBudgets(t *testing.T) { //nolint:paralleltest // it measures time
	if os.Getenv("FORMBOX_BUDGETS") == "" {
		t.Skip("FORMBOX_BUDGETS is not set")
	}

	const (
		stored   = 50000
		visitors = 50
		rounds   = 400
		forms    = 10
	)

	coverage.Lock()
	defer coverage.Unlock()

	data := t.TempDir()
	running := serve(t, data, "--rate", unbound)
	owner := settle(t, running)

	paths := []string{owner.path}
	for len(paths) < forms {
		paths = append(paths, newForm(t, running, owner))
	}

	fill(t, running, paths, visitors, stored/visitors)
	running.stop(t)

	started := time.Now()
	running = serve(t, data, "--rate", unbound)

	budget(t, "start with 50,000 stored entries", time.Since(started), 500*time.Millisecond)

	began := time.Now()
	times := fill(t, running, paths, visitors, rounds)
	rate := float64(len(times)) / time.Since(began).Seconds()

	budget(t, "answer to an entry, 99th percentile", percentile(times, 99), 100*time.Millisecond)
	t.Logf("answer to an entry, median: %v", percentile(times, 50))
	t.Logf("entries per second: %.0f, budget 500", rate)

	if rate < 500 {
		t.Error("too few entries per second")
	}

	lists := make([]time.Duration, 0, 200)

	for range 200 {
		begun := time.Now()

		if got := get(t, owner.client, running.address+"/?state=all"); got.status != http.StatusOK {
			t.Fatalf("list: %d", got.status)
		}

		lists = append(lists, time.Since(begun))
	}

	budget(t, "first page of the list, 99th percentile", percentile(lists, 99), 100*time.Millisecond)

	begun := time.Now()
	get(t, owner.client, running.address+"/?q=nothing+like+it&state=all")
	t.Logf("search through everything: %v", time.Since(begun))

	resident := residentMemory(t, running.command.Process.Pid)
	t.Logf("resident memory: %d MB, budget 150 MB", resident>>20)

	if resident > 150<<20 {
		t.Error("too much memory")
	}

	begun = time.Now()

	submit(t, owner.client, running.address+"/delete", url.Values{formKey: {"1"}, stateKey: {everything}, latestKey: {"99999999"}})
	t.Logf("delete a tenth of it: %v", time.Since(begun))
	running.stop(t)
}

func fill(t *testing.T, running *server, paths []string, visitors, each int) []time.Duration {
	t.Helper()

	client := &http.Client{
		Transport:     &http.Transport{MaxIdleConnsPerHost: visitors},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()

	var (
		work  sync.WaitGroup
		mutex sync.Mutex
		times = make([]time.Duration, 0, visitors*each)
	)

	for visitor := range visitors {
		work.Go(func() {
			own := make([]time.Duration, 0, each)

			for number := range each {
				begun := time.Now()
				message := fmt.Sprintf("%d %d %d %s", begun.UnixNano(), visitor, number, strings.Repeat("the lamp is still there ", 40))

				got, err := call(t, client, http.MethodPost, running.address+paths[number%len(paths)], url.Values{nameKey: {visitorName}, messageKey: {message}})
				if err != nil || got.status != http.StatusSeeOther {
					t.Errorf("send: %d %v", got.status, err)

					return
				}

				own = append(own, time.Since(begun))
			}

			mutex.Lock()
			defer mutex.Unlock()

			times = append(times, own...)
		})
	}

	work.Wait()

	return times
}

func percentile(times []time.Duration, percent int) time.Duration {
	slices.Sort(times)

	return times[len(times)*percent/100]
}

func budget(t *testing.T, what string, took, allowed time.Duration) {
	t.Helper()
	t.Logf("%s: %v, budget %v", what, took, allowed)

	if took > allowed {
		t.Errorf("%s takes too long", what)
	}
}

func residentMemory(t *testing.T, process int) int64 {
	t.Helper()

	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", process))
	check(t, err)

	for line := range strings.Lines(string(status)) {
		if text, found := strings.CutPrefix(line, "VmRSS:"); found {
			size, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(text), " kB"), 10, 64)
			check(t, err)

			return size << 10
		}
	}

	t.Fatal("the system does not say how much memory is used")

	return 0
}
