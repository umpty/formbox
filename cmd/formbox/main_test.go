package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests here know the program only from outside. If they imported a package of it,
// Go would not count what the built program covers.

const (
	patience    = 2 * time.Minute
	phrase      = "a quiet lamp in june"
	serving     = "serve"
	changing    = "password"
	dataFlag    = "--data"
	portFlag    = "--listen"
	nameKey     = "name"
	visitorName = "Ann"
	messageKey  = "message"
	browser     = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
)

// One program at a time: they all write their coverage to the same file, and two at once get in each other's way.
//
//nolint:gochecknoglobals // it guards a directory that all tests share
var coverage sync.Mutex

func TestAnswersArguments(t *testing.T) {
	t.Parallel()

	binary := build(t)

	for _, test := range []struct {
		name        string
		arguments   []string
		environment []string
		code        int
		stdout      string
		stderr      string
	}{
		{name: "nothing", stdout: "formbox serve"},
		{name: "help", arguments: []string{"--help"}, stdout: "Exit codes: 0 success, 1 failure, 2 wrong usage"},
		{name: "short help", arguments: []string{"-h"}, stdout: "Usage:"},
		{name: "help of a command", arguments: []string{serving, "--help"}, stdout: "FORMBOX_SMTP_PASSWORD_FILE"},
		{name: "version", arguments: []string{"--version"}, stdout: "formbox "},
		{name: "completion", arguments: []string{"completion", "bash"}, stdout: "formbox"},
		{name: "unknown option", arguments: []string{"--unknown"}, code: 2, stderr: "usage: formbox"},
		{name: "unknown command", arguments: []string{"unknown"}, code: 2, stderr: `unknown command "unknown"`},
		{name: "nearly a command", arguments: []string{"serv"}, code: 2, stderr: "did you mean serve"},
		{name: "argument too many", arguments: []string{serving, "x"}, code: 2, stderr: "usage: formbox serve"},
		{name: "bad setting", arguments: []string{serving, "--rate", "0"}, code: 2, stderr: `--rate "0" is out of range`},
		{name: "bad variable", arguments: []string{serving}, environment: []string{"FORMBOX_SMTP=x"}, code: 2, stderr: `--smtp "x" needs a host and a port`},
		{name: "password without data", arguments: []string{changing, dataFlag, t.TempDir()}, code: 1, stderr: "there is no data in this directory"},
		{name: "backup of nothing", arguments: []string{"backup", "x", dataFlag, t.TempDir()}, code: 1, stderr: "there is no data in this directory"},
		{name: "backup to nowhere", arguments: []string{"backup"}, code: 2, stderr: "usage: formbox backup <file>"},
		{name: "health of nothing", arguments: []string{"health", portFlag, "127.0.0.1:1"}, code: 1, stderr: "health: "},
		{name: "health of nonsense", arguments: []string{"health", portFlag, "x"}, code: 2, stderr: portFlag},
		{name: "no such address", arguments: []string{serving, portFlag, "192.0.2.1:1", dataFlag, t.TempDir()}, code: 1, stderr: "listen"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr strings.Builder

			command := exec.CommandContext(t.Context(), binary, test.arguments...)
			command.Env = append(os.Environ(), test.environment...)
			command.Stdout = &stdout
			command.Stderr = &stderr

			if got := exitCode(t, run(command)); got != test.code {
				t.Errorf("exit code = %d, want %d", got, test.code)
			}

			expect(t, "stdout", stdout.String(), test.stdout)

			if test.stderr == "" && stderr.Len() > 0 {
				t.Errorf("stderr = %q, want nothing", stderr.String())
			}

			expect(t, "stderr", stderr.String(), test.stderr)
		})
	}
}

func TestFailsWhenOutputCannotBeWritten(t *testing.T) {
	t.Parallel()

	readOnly, err := os.Open(os.DevNull)
	check(t, err)

	defer shut(t, readOnly)

	command := exec.CommandContext(t.Context(), build(t), "--version")
	command.Stdout = readOnly

	if got := exitCode(t, run(command)); got != 1 {
		t.Errorf("exit code = %d, want 1", got)
	}
}

func TestStopsQuietlyWhenOutputIsClosed(t *testing.T) {
	t.Parallel()

	reader, writer, err := os.Pipe()
	check(t, err)
	check(t, reader.Close())

	defer shut(t, writer)

	var stderr strings.Builder

	command := exec.CommandContext(t.Context(), build(t), "--help")
	command.Stdout = writer
	command.Stderr = &stderr

	err = run(command)
	if runtime.GOOS == "windows" {
		check(t, err)
	} else if !killedBy(err, syscall.SIGPIPE) {
		t.Errorf("run: %v, want %v", err, syscall.SIGPIPE)
	}

	if stderr.Len() > 0 {
		t.Errorf("stderr = %q, want nothing", stderr.String())
	}
}

type server struct {
	command *exec.Cmd
	address string
	notes   *notes
	done    chan error
	ended   bool
}

type notes struct {
	mutex sync.Mutex
	text  bytes.Buffer
}

func (n *notes) Write(data []byte) (int, error) {
	n.mutex.Lock()
	defer n.mutex.Unlock()

	return n.text.Write(data) //nolint:wrapcheck // it never fails
}

func (n *notes) String() string {
	n.mutex.Lock()
	defer n.mutex.Unlock()

	return n.text.String()
}

// owner is somebody who chose a password and made a form.
type owner struct {
	client *http.Client
	path   string
}

// serve starts a server and waits until it listens. The caller holds the lock on the coverage.
func serve(t *testing.T, data string, arguments ...string) *server {
	t.Helper()

	//nolint:gosec // it runs the program that was built here
	command := exec.CommandContext(context.WithoutCancel(t.Context()), build(t),
		append([]string{serving, portFlag, "127.0.0.1:0", dataFlag, data, "--min-free", "1M"}, arguments...)...)
	running := &server{command: command, notes: &notes{}, done: make(chan error, 1)}
	command.Stderr = running.notes

	prepare(command)

	stdout, err := command.StdoutPipe()
	check(t, err)
	check(t, command.Start())

	scanner := bufio.NewScanner(stdout)

	for running.address == "" && scanner.Scan() {
		var line struct {
			Message string `json:"msg"`
			Address string `json:"address"`
		}

		check(t, json.Unmarshal(scanner.Bytes(), &line))

		if line.Message == "listening" {
			running.address = "http://" + line.Address
		}
	}

	if running.address == "" {
		t.Fatalf("the server does not listen: %v %s", command.Wait(), running.notes)
	}

	go func() {
		_, err := io.Copy(io.Discard, stdout)
		running.done <- errors.Join(err, command.Wait())
	}()

	t.Cleanup(func() {
		if !running.ended {
			running.kill(t)
		}
	})

	return running
}

func (s *server) kill(t *testing.T) {
	t.Helper()
	check(t, s.command.Process.Kill())

	s.ended = true

	if err := <-s.done; err == nil {
		t.Error("the server ended by itself")
	}
}

func (s *server) stop(t *testing.T) {
	t.Helper()

	check(t, interrupt(s.command.Process))

	s.ended = true

	if err := <-s.done; err != nil {
		t.Errorf("stop: %v\n%s", err, s.notes)
	}
}

type answer struct {
	status int
	body   string
	path   string
}

// call sends a request the way a browser does. It returns an error when there was no complete answer.
func call(t *testing.T, client *http.Client, method, address string, fields url.Values) (answer, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(fields.Encode()))
	check(t, err)

	request.Header.Set("User-Agent", browser)
	request.Header.Set("Accept-Language", "en")

	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	response, err := client.Do(request)
	if err != nil {
		return answer{}, err //nolint:wrapcheck // the callers only look whether it is there
	}

	content, err := io.ReadAll(response.Body)

	return answer{response.StatusCode, string(content), response.Request.URL.Path}, errors.Join(err, response.Body.Close())
}

func get(t *testing.T, client *http.Client, address string) answer {
	t.Helper()

	got, err := call(t, client, http.MethodGet, address, nil)
	check(t, err)

	return got
}

func submit(t *testing.T, client *http.Client, address string, fields url.Values) answer {
	t.Helper()

	got, err := call(t, client, http.MethodPost, address, fields)
	check(t, err)

	if got.status != http.StatusOK {
		t.Fatalf("%s: %d %s", address, got.status, got.body)
	}

	return got
}

// settle does what somebody does in the first minute: choose a password and make a form.
func settle(t *testing.T, running *server, pairs ...string) *owner {
	t.Helper()

	jar, err := cookiejar.New(nil)
	check(t, err)

	owner := &owner{client: &http.Client{Jar: jar}}
	pattern := regexp.MustCompile(`Choose a password at (\S+)\nSetup code: (\S+)\n`)
	wait(t, "a setup code", func() bool { return pattern.MatchString(running.notes.String()) })

	code := pattern.FindStringSubmatch(running.notes.String())[2]
	submit(t, owner.client, running.address+"/setup", url.Values{"code": {code}, changing: {phrase}})

	owner.path = newForm(t, running, owner, pairs...)

	return owner
}

// newForm makes a form and returns the path that its entries go to.
func newForm(t *testing.T, running *server, owner *owner, pairs ...string) string {
	t.Helper()

	fields := url.Values{nameKey: {"Contact"}, "keep": {"90"}}
	for index := 0; index+1 < len(pairs); index += 2 {
		fields.Set(pairs[index], pairs[index+1])
	}

	path := regexp.MustCompile(`/f/[a-z0-9]+`).FindString(submit(t, owner.client, running.address+"/forms", fields).body)
	if path == "" {
		t.Fatal("no address on the page")
	}

	return path
}

// send fills in the form. Without an error the visitor saw that his message was sent.
func (s *server) send(t *testing.T, path, message string) error {
	t.Helper()

	got, err := call(t, http.DefaultClient, http.MethodPost, s.address+path, url.Values{nameKey: {visitorName}, messageKey: {message}})
	if err != nil {
		return err
	}

	if got.status != http.StatusOK || !strings.HasSuffix(got.path, "/sent") {
		return fmt.Errorf("status %d", got.status) //nolint:err113 // the callers only look whether it is there
	}

	return nil
}

// entries returns the messages of a form, with how often each is there.
func (s *server) entries(t *testing.T, owner *owner, formID int) map[string]int {
	t.Helper()

	found := map[string]int{}

	for line := range strings.Lines(get(t, owner.client, fmt.Sprintf("%s/export?form=%d&state=all&as=json", s.address, formID)).body) {
		var entry struct {
			Fields []map[string]string `json:"fields"`
		}

		check(t, json.Unmarshal([]byte(line), &entry))

		for _, field := range entry.Fields {
			if field["name"] == messageKey {
				found[field["value"]]++
			}
		}
	}

	return found
}

func TestTheStorageOfAVisitorIsASetting(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	running := serve(t, t.TempDir(), "--max-upload", "1M", "--visitor-storage", "4M")
	owner := settle(t, running, uploads, "yes")
	send := func(number int) int {
		kind, body := upload(t, strconv.Itoa(number), 1<<20-1000)
		status, _ := running.ask(t, request{"198.51.100.7", owner.path, kind, bytes.NewReader(body), len(body)})

		return status
	}

	for number := range 3 {
		if got := send(number); got != http.StatusSeeOther {
			t.Fatalf("status = %d", got)
		}
	}

	send(3)

	if got := send(4); got != http.StatusTooManyRequests {
		t.Errorf("beyond the setting: %d", got)
	}

	submit(t, owner.client, running.address+"/delete", url.Values{"state": {"all"}, "latest": {"9"}})

	if got := send(5); got != http.StatusSeeOther {
		t.Errorf("after everything was deleted: %d", got)
	}

	running.stop(t)
}

func TestLosesNothingWhenItIsKilled(t *testing.T) {
	t.Parallel()

	const visitors = 12

	rounds := 6
	if text := os.Getenv("FORMBOX_KILLS"); text != "" {
		number, err := strconv.Atoi(text)
		check(t, err)

		rounds = number
	}

	coverage.Lock()
	defer coverage.Unlock()

	data := t.TempDir()
	running := serve(t, data, "--rate", "10000")
	owner := settle(t, running)

	var (
		mutex     sync.Mutex
		confirmed = map[string]bool{}
	)

	for round := range rounds {
		enough := make(chan struct{})
		target := len(confirmed) + 20 + rand.IntN(200) //nolint:gosec // it only spreads the moments

		var work sync.WaitGroup

		for visitor := range visitors {
			work.Go(func() {
				for number := 0; ; number++ {
					message := fmt.Sprintf("%d-%d-%d-%s", round, visitor, number, strings.Repeat("x", number*997%30000))
					if running.send(t, owner.path, message) != nil {
						return
					}

					mutex.Lock()
					confirmed[message] = true

					if len(confirmed) == target {
						close(enough)
					}
					mutex.Unlock()
				}
			})
		}

		<-enough
		running.kill(t)
		work.Wait()

		running = serve(t, data, "--rate", "10000")
	}

	there := running.entries(t, owner, 1)
	for message := range confirmed {
		if there[message] != 1 {
			t.Fatalf("an entry that was confirmed is there %d times", there[message])
		}
	}

	running.stop(t)
	t.Logf("%d confirmed entries survived %d kills", len(confirmed), rounds)
}

func TestStopsInOrder(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	data := t.TempDir()
	running := serve(t, data)
	owner := settle(t, running)

	check(t, running.send(t, owner.path, "hello"))

	for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusOK, "/f/unknown": http.StatusNotFound} {
		if got := get(t, http.DefaultClient, running.address+path); got.status != want {
			t.Errorf("%s: %d, want %d", path, got.status, want)
		}
	}

	second := exec.CommandContext(t.Context(), build(t), serving, portFlag, "127.0.0.1:0", dataFlag, data)
	output, err := second.CombinedOutput()

	if exitCode(t, err) != 1 {
		t.Errorf("a second server: %v", err)
	}

	expect(t, "second server", string(output), "another formbox is running")
	running.stop(t)

	running = serve(t, data)
	if running.entries(t, owner, 1)["hello"] != 1 {
		t.Error("the entry is gone")
	}

	if strings.Contains(running.notes.String(), "Setup code") {
		t.Error("a server with a password prints a setup code")
	}

	running.stop(t)
}

// mailServer takes one mail after another and passes on what it got.
func mailServer(t *testing.T) (address string, mails <-chan string) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	check(t, err)
	t.Cleanup(func() { shut(t, listener) })

	got := make(chan string, 10)

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			got <- takeMail(conn)
		}
	}()

	return listener.Addr().String(), got
}

func takeMail(conn net.Conn) string {
	defer func() {
		if err := conn.Close(); err != nil {
			return
		}
	}()

	var all strings.Builder

	reader := bufio.NewReader(conn)
	say := func(text string) bool {
		_, err := io.WriteString(conn, text+"\r\n")

		return err == nil
	}

	for inside, going := false, say("220 test"); going; {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}

		all.WriteString(line)

		switch {
		case inside && line != ".\r\n":
		case strings.HasPrefix(line, "DATA"):
			inside, going = true, say("354 go")
		case strings.HasPrefix(line, "QUIT"):
			going = false
		default:
			inside, going = false, say("250 fine")
		}
	}

	return all.String()
}

func TestMailsWhatComesIn(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	address, mails := mailServer(t)
	running := serve(t, t.TempDir(), "--smtp", address, "--smtp-security", "none", "--mail-from", "forms@example.org")
	owner := settle(t, running, "recipients", "owner@example.org")
	check(t, running.send(t, owner.path, "hello"))

	select {
	case mail := <-mails:
		expect(t, "mail", mail, "RCPT TO:<owner@example.org>")
		expect(t, "mail", mail, "Subject: Contact: Ann")
	case <-time.After(patience):
		t.Error("no mail came")
	}

	expect(t, "test mail", submit(t, owner.client, running.address+"/settings/mail", url.Values{"to": {"me@example.org"}}).body, "The mail server took it")
	running.stop(t)
}

func TestTendsTheData(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	data := t.TempDir()
	running := serve(t, data)
	owner := settle(t, running)
	check(t, running.send(t, owner.path, "hello"))

	expectTool := func(want int, text, input string, arguments ...string) {
		t.Helper()

		command := exec.CommandContext(t.Context(), build(t), arguments...)
		command.Stdin = strings.NewReader(input)

		printed, ended := command.CombinedOutput()
		if code := exitCode(t, ended); code != want || !strings.Contains(string(printed), text) || text == "" && len(printed) > 0 {
			t.Errorf("%s: %d %q, want %d %q", arguments[0], code, printed, want, text)
		}
	}

	expectTool(0, "", "", "health", portFlag, strings.TrimPrefix(running.address, "http://"))
	expectTool(1, "at least 15 characters", "short\n", changing, dataFlag, data)
	expectTool(2, "needs a password", "", changing, dataFlag, data)
	expectTool(0, "new password for "+data+", every browser is signed out", "another long phrase\n", changing, dataFlag, data)

	restored := t.TempDir()
	copied := filepath.Join(restored, "formbox.db")
	expectTool(0, "", "", "backup", copied, dataFlag, data)
	expectTool(1, "exists already", "", "backup", copied, dataFlag, data)

	whole, err := exec.CommandContext(t.Context(), build(t), "backup", "-", dataFlag, data).Output()
	check(t, err)

	if want, err := os.ReadFile(copied); err != nil || !bytes.Equal(whole, want) { //nolint:gosec // the test made it
		t.Errorf("the backup on the standard output is another one: %d bytes, %v", len(whole), err)
	}

	if got := get(t, owner.client, running.address+"/"); got.path != signInPath {
		t.Error("a session survived the new password")
	}

	running.stop(t)

	running = serve(t, restored)
	submit(t, owner.client, running.address+"/login", url.Values{changing: {"another long phrase"}})

	if running.entries(t, owner, 1)["hello"] != 1 {
		t.Error("the backup has no entry")
	}

	running.stop(t)
}

func TestWarnsAboutUnknownSettings(t *testing.T) {
	t.Setenv("FORMBOX_SMPT", "x")
	t.Setenv("FORMBOX_RATE", "x")

	output, err := exec.CommandContext(t.Context(), build(t), serving, "--rate", "1", portFlag, "192.0.2.1:1", dataFlag, t.TempDir()).CombinedOutput()
	if exitCode(t, err) != 1 {
		t.Errorf("serve: %v", err)
	}

	expect(t, "output", string(output), `"variable":"FORMBOX_SMPT"`)

	if strings.Contains(string(output), "FORMBOX_RATE") {
		t.Error("a known setting is called unknown")
	}
}

func wait(t *testing.T, what string, holds func() bool) {
	t.Helper()

	for deadline := time.Now().Add(patience); !holds(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

func run(command *exec.Cmd) error {
	coverage.Lock()
	defer coverage.Unlock()

	if err := command.Run(); err != nil {
		return fmt.Errorf("%s: %w", command.Path, err)
	}

	return nil
}

func expect(t *testing.T, what, got, want string) {
	t.Helper()

	if !strings.Contains(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func exitCode(t *testing.T, err error) int {
	t.Helper()

	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}

	if err != nil {
		t.Fatalf("run: %v", err)
	}

	return 0
}

func killedBy(err error, signal syscall.Signal) bool {
	exit, found := errors.AsType[*exec.ExitError](err)
	if !found {
		return false
	}

	status, ok := exit.Sys().(syscall.WaitStatus)

	return ok && status.Signaled() && status.Signal() == signal
}

func shut(t *testing.T, closer io.Closer) {
	t.Helper()

	if err := closer.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func check(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

func build(t *testing.T) string {
	t.Helper()

	binary, err := built()
	check(t, err)

	return binary
}

func TestMain(m *testing.M) {
	m.Run()

	if binary, err := built(); err == nil {
		if err := os.RemoveAll(filepath.Dir(binary)); err != nil {
			panic(err)
		}
	}
}

//nolint:gochecknoglobals // the program is built once for all tests
var built = sync.OnceValues(func() (string, error) {
	directory, err := os.MkdirTemp("", "formbox-test-")
	if err != nil {
		return "", fmt.Errorf("directory: %w", err)
	}

	binary := filepath.Join(directory, "formbox")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}

	arguments := []string{"build", "-o", binary}
	if os.Getenv("GOCOVERDIR") != "" {
		arguments = append(arguments, "-cover", "-covermode=atomic")
	}

	if output, err := exec.CommandContext(context.Background(), "go", arguments...).CombinedOutput(); err != nil {
		return binary, fmt.Errorf("go build: %w: %s", err, output)
	}

	return binary, nil
})
