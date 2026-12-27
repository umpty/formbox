package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests attack a server from outside. They know nothing about its code, so scripts/strangers.sh also runs them
// against an older version.

const (
	pairs = "Content-Type: application/x-www-form-urlencoded\r\n"
	// many is how often everybody else tries.
	many = 30

	signInPath = "/login"
)

// begin opens a connection and sends the start of a request.
func begin(t *testing.T, running *server, path, more string, length, sent int) net.Conn {
	t.Helper()

	host := strings.TrimPrefix(running.address, "http://")

	conn, err := (&net.Dialer{Timeout: patience}).DialContext(t.Context(), "tcp", host)
	if err != nil {
		return nil
	}

	if path == "" {
		return conn
	}

	writer := bufio.NewWriter(conn)

	_, err = fmt.Fprintf(writer, "POST %s HTTP/1.1\r\nHost: %s\r\n%sContent-Length: %d\r\n\r\n%s", path, host, more, length, strings.Repeat("x", sent))
	if err = errors.Join(err, writer.Flush()); err != nil {
		// The server did not want to have all of it, which is its right.
		return conn
	}

	return conn
}

func hangUp(t *testing.T, conns []net.Conn) {
	t.Helper()

	for _, conn := range conns {
		if conn != nil {
			shut(t, conn)
		}
	}
}

// request is something that somebody sends on a connection of his own.
type request struct {
	from, path, kind string
	body             io.Reader
	size             int
}

// ask returns the status and the answer, or zero when there was none.
func (s *server) ask(t *testing.T, one request) (status int, text string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	asked, err := http.NewRequestWithContext(ctx, http.MethodPost, s.address+one.path, one.body)
	check(t, err)

	asked.Close = true
	asked.ContentLength = int64(one.size)
	asked.Header.Set("Content-Type", one.kind)
	asked.Header.Set("User-Agent", browser)
	asked.Header.Set("Accept-Language", "en")

	if one.from != "" {
		asked.Header.Set("X-Forwarded-For", one.from)
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	response, err := client.Do(asked)
	if err != nil {
		return 0, err.Error()
	}

	content, err := io.ReadAll(response.Body)
	check(t, errors.Join(err, response.Body.Close()))

	return response.StatusCode, string(content)
}

func (s *server) fillIn(t *testing.T, from, path string, fields url.Values) int {
	t.Helper()

	body := fields.Encode()
	status, _ := s.ask(t, request{from: from, path: path, kind: "application/x-www-form-urlencoded", body: strings.NewReader(body), size: len(body)})

	return status
}

func (s *server) entry(t *testing.T, from, path, message string) int {
	t.Helper()

	return s.fillIn(t, from, path, url.Values{nameKey: {visitorName}, messageKey: {message}})
}

func guest(number int) string { return fmt.Sprintf("203.0.%d.%d", number/50, number%50*5) }

// expected counts the answers that are as they should be.
func expected(t *testing.T, what string, statuses []int, want ...int) {
	t.Helper()

	good, counts := 0, map[int]int{}
	for _, status := range statuses {
		counts[status]++

		if slices.Contains(want, status) {
			good++
		}
	}

	t.Logf("%s: %d of %d %v", what, good, len(statuses), counts)

	if good != len(statuses) {
		t.Errorf("%s: %v, want only %v", what, counts, want)
	}
}

// storm opens so many connections a second. Each sends the start of a request and then nothing.
type storm struct {
	perSecond  int
	path, more string
}

// rage goes on until it is stopped, and then tells how many connections there were in a second.
func (s storm) rage(t *testing.T, running *server) (stop func() int) {
	t.Helper()

	const every = 10 * time.Millisecond

	var (
		work   sync.WaitGroup
		mutex  sync.Mutex
		opened int
		over   bool
	)

	open := map[net.Conn]bool{}
	began := time.Now()
	done := make(chan struct{})
	one := func() {
		conn := begin(t, running, s.path, s.more, 1000, 1)
		if conn == nil {
			return
		}

		mutex.Lock()
		opened++
		open[conn] = !over
		late := over
		mutex.Unlock()

		if !late {
			linger(conn)
		}

		mutex.Lock()
		defer mutex.Unlock()

		delete(open, conn)
		shut(t, conn)
	}

	work.Go(func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()

		// A machine that is busy misses some ticks, and makes up for them.
		for launched := 0; ; {
			for due := int(time.Since(began).Seconds() * float64(s.perSecond)); launched < due; launched++ {
				work.Go(one)
			}

			select {
			case <-ticker.C:
			case <-done:
				return
			}
		}
	})

	return func() int {
		mutex.Lock()

		perSecond := int(float64(opened) / time.Since(began).Seconds())
		over = true

		for conn := range open {
			check(t, conn.SetReadDeadline(time.Unix(1, 0)))
		}

		mutex.Unlock()
		close(done)
		work.Wait()

		return perSecond
	}
}

// linger waits until the server ends the connection.
func linger(conn net.Conn) {
	// Without this the machine would run out of ports. It fails when the server closed the connection already.
	if own, ok := conn.(*net.TCPConn); ok && own.SetLinger(0) != nil {
		return
	}

	if _, err := io.Copy(io.Discard, conn); err != nil {
		return
	}
}

func onlyLinux(t *testing.T) {
	t.Helper()

	if runtime.GOOS != "linux" {
		t.Skip("other systems refuse connections by themselves when so many come at once")
	}
}

// One address opens connections that never finish, to the page that the owner signs in at.
func TestHalfRequestsDoNotLockTheOwnerOut(t *testing.T) {
	t.Parallel()
	onlyLinux(t)

	const stranger = "X-Forwarded-For: 198.51.100.66\r\n"

	for _, test := range []struct {
		name  string
		storm storm
	}{
		{"512 a second", storm{512, signInPath, pairs + stranger}},
		{"1000 a second", storm{1000, signInPath, pairs + stranger}},
		{"2000 a second", storm{2000, signInPath, pairs + stranger}},
		{"2000 a second that name no visitor", storm{2000, signInPath, pairs}},
		{"3000 a second that say nothing", storm{3000, "", ""}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			coverage.Lock()
			defer coverage.Unlock()

			running := serve(t, t.TempDir())
			owner := settle(t, running)
			stop := test.storm.rage(t, running)
			fresh := &http.Client{Jar: owner.client.Jar, Transport: &http.Transport{DisableKeepAlives: true}}

			time.Sleep(2 * time.Second)

			signIns, pages, entries := make([]int, 0, many), make([]int, 0, many), make([]int, 0, many)

			for number := range many {
				signIns = append(signIns, running.fillIn(t, guest(number), signInPath, url.Values{changing: {phrase}}))

				page, err := call(t, fresh, http.MethodGet, running.address+"/", nil)
				if err != nil {
					t.Log(err)
				}

				pages = append(pages, page.status)
				entries = append(entries, running.entry(t, guest(number), owner.path, strconv.Itoa(number)))
			}

			t.Logf("%s: %d were opened a second", test.name, stop())
			expected(t, test.name+", sign-ins", signIns, http.StatusSeeOther)
			expected(t, test.name+", pages of the owner", pages, http.StatusOK)
			expected(t, test.name+", entries", entries, http.StatusSeeOther)
			running.stop(t)
		})
	}
}

// each does something so many times a second, until it is stopped.
func each(perSecond int, do func(number int)) (stop func()) {
	var work sync.WaitGroup

	done := make(chan struct{})

	work.Go(func() {
		ticker := time.NewTicker(time.Second / time.Duration(perSecond))
		defer ticker.Stop()

		for number := 0; ; number++ {
			select {
			case <-ticker.C:
			case <-done:
				return
			}

			work.Go(func() { do(number) })
		}
	})

	return func() {
		close(done)
		work.Wait()
	}
}

func TestWrongPasswordsDoNotLockTheOwnerOut(t *testing.T) {
	t.Parallel()
	onlyLinux(t)

	for name, address := range map[string]func(number int) string{
		"in one network":  func(number int) string { return fmt.Sprintf("2001:db8:5:%x::1", number%250) },
		"from everywhere": func(number int) string { return fmt.Sprintf("2001:db8:%x::1", number%250) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			coverage.Lock()
			defer coverage.Unlock()

			running := serve(t, t.TempDir())
			settle(t, running)

			// A machine that is busy with other things checks few passwords, and then nobody can sign in.
			alone := func(number int) time.Duration {
				started := time.Now()
				running.fillIn(t, fmt.Sprintf("192.0.2.%d", number), signInPath, url.Values{changing: {phrase}})

				return time.Since(started)
			}
			before := alone(1)

			stop := each(100, func(number int) {
				running.fillIn(t, address(number), signInPath, url.Values{changing: {"wrong"}})
			})

			time.Sleep(5 * time.Second)

			signIns := make([]int, 0, many)

			var longest time.Duration

			for number := range many {
				started := time.Now()

				signIns = append(signIns, running.fillIn(t, guest(number), signInPath, url.Values{changing: {phrase}}))
				longest = max(longest, time.Since(started))
			}

			stop()

			if after := alone(2); max(before, after) > 100*time.Millisecond {
				t.Skipf("one password alone takes %v and %v here", before, after)
			}

			t.Logf("the longest took %v", longest)
			expected(t, "100 wrong passwords a second "+name+", sign-ins", signIns, http.StatusSeeOther)
			running.stop(t)
		})
	}
}

// states counts the messages of a form by their state.
func (s *server) states(t *testing.T, owner *owner) map[string]string {
	t.Helper()

	found := map[string]string{}

	for line := range strings.Lines(get(t, owner.client, s.address+"/export?form=1&state=suspected&as=json").body) {
		var entry struct {
			Fields []map[string]string `json:"fields"`
		}

		check(t, json.Unmarshal([]byte(line), &entry))

		for _, field := range entry.Fields {
			if field["name"] == messageKey {
				found[field["value"]] = "suspected"
			}
		}
	}

	return found
}

// A few addresses send as much as they may. The rate is one a minute, so that it does not take long.
func TestAFewAddressesDoNotTakeAForm(t *testing.T) {
	t.Parallel()

	for name, address := range map[string]func(number int) string{
		"three addresses":     func(number int) string { return fmt.Sprintf("198.51.100.%d", number%3) },
		"one network of IPv6": func(number int) string { return fmt.Sprintf("2001:db8:1:%x::1", number%256) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			coverage.Lock()
			defer coverage.Unlock()

			running := serve(t, t.TempDir(), "--rate", "1")
			owner := settle(t, running)

			for number := range 300 {
				running.entry(t, address(number), owner.path, fmt.Sprintf("stranger %d", number))
			}

			statuses := make([]int, 0, many)
			for number := range many {
				statuses = append(statuses, running.entry(t, guest(number), owner.path, fmt.Sprintf("honest %d", number)))
			}

			suspected := 0

			for message := range running.states(t, owner) {
				if strings.HasPrefix(message, "honest") {
					suspected++
				}
			}

			expected(t, name+", entries of others", statuses, http.StatusSeeOther)
			t.Logf("%s, others that are not suspected: %d of %d", name, many-suspected, many)

			if suspected > 0 {
				t.Errorf("%d honest entries are suspected", suspected)
			}

			running.stop(t)
		})
	}
}

// upload makes an entry with a file of a certain size.
func upload(t *testing.T, message string, size int) (kind string, body []byte) {
	t.Helper()

	var written bytes.Buffer

	writer := multipart.NewWriter(&written)
	check(t, writer.WriteField(nameKey, visitorName))
	check(t, writer.WriteField(messageKey, message))

	file, err := writer.CreateFormFile("photo", "photo.jpg")
	check(t, err)

	_, err = file.Write(bytes.Repeat([]byte("x"), size))
	check(t, errors.Join(err, writer.Close()))

	return writer.FormDataContentType(), written.Bytes()
}

// slow gives a text at a certain speed.
type slow struct {
	io.Reader

	perSecond int
}

func (s slow) Read(into []byte) (int, error) {
	count, err := s.Reader.Read(into[:min(len(into), s.perSecond/50)])

	time.Sleep(time.Second * time.Duration(count) / time.Duration(s.perSecond))

	return count, err //nolint:wrapcheck // it is only passed on
}

func together(count int, send func(number int) int) []int {
	var work sync.WaitGroup

	statuses := make([]int, count)
	for index := range statuses {
		work.Go(func() { statuses[index] = send(index) })
	}

	work.Wait()

	return statuses
}

const uploads = "uploads"

// Two addresses send large entries and leave the last byte out.
func TestUnfinishedUploadsDoNotStopSlowOnes(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	running := serve(t, t.TempDir())
	owner := settle(t, running, uploads, "yes")

	const large = 9900 << 10

	conns := make([]net.Conn, 0, 12)

	defer func() { hangUp(t, conns) }()

	for number := range cap(conns) {
		conns = append(conns, begin(t, running, owner.path, fmt.Sprintf("Content-Type: multipart/form-data; boundary=x\r\nX-Forwarded-For: 198.51.100.%d\r\n", number%2), large, large-1))
	}

	time.Sleep(2 * time.Second)

	kind, body := upload(t, "a photo", 7<<20)
	statuses := together(4, func(number int) int {
		status, text := running.ask(t, request{guest(number), owner.path, kind, slow{bytes.NewReader(body), 300 << 10}, len(body)})
		if status != http.StatusSeeOther {
			t.Logf("%d %.300s", status, text)
		}

		return status
	})

	expected(t, "uploads at 300 KB a second next to unfinished ones", statuses, http.StatusSeeOther)
	running.stop(t)
}

// Whoever comes too late in a crowd gets a page that says so, and his text.
func TestABurstOfUploadsGetsAnswers(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	running := serve(t, t.TempDir())
	owner := settle(t, running, uploads, "yes")

	statuses := together(60, func(number int) int {
		kind, body := upload(t, fmt.Sprintf("photo %d", number), 5<<20)
		status, text := running.ask(t, request{guest(number), owner.path, kind, bytes.NewReader(body), len(body)})

		if status == http.StatusTooManyRequests && !strings.Contains(text, fmt.Sprintf(`value="photo %d"`, number)) {
			t.Errorf("the text of %d did not come back: %.300s", number, text)
		}

		if status == 0 {
			t.Log(text)
		}

		return status
	})

	expected(t, "uploads at once with an answer", statuses, http.StatusSeeOther, http.StatusTooManyRequests)
	running.stop(t)
}

// Somebody sends the largest entries that fit, to every form that takes files.
func TestTheStorageIsNotForOneVisitor(t *testing.T) {
	t.Parallel()

	// The texts take what the files left.
	files := func(number int) (kind string, body []byte) { return upload(t, strconv.Itoa(number), 9<<20) }
	texts := func(number int) (kind string, body []byte) {
		return "application/x-www-form-urlencoded", []byte(messageKey + "=" + strings.Repeat(strconv.Itoa(number%10), 250<<10))
	}

	for _, test := range []struct {
		name      string
		addresses int
		files     int
	}{{"one address", 1, 4}, {"twenty addresses", 20, 20}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			coverage.Lock()
			defer coverage.Unlock()

			running := serve(t, t.TempDir(), "--max-storage", "40M")
			owner := settle(t, running, uploads, "yes")
			paths := []string{owner.path, newForm(t, running, owner, uploads, "yes"), newForm(t, running, owner)}

			for number := range 20 {
				pack := files
				if number >= test.files {
					pack = texts
				}

				kind, body := pack(number)
				from := fmt.Sprintf("198.51.100.%d", number%test.addresses)
				running.ask(t, request{from, paths[number%2], kind, bytes.NewReader(body), len(body)})
			}

			statuses := make([]int, 0, many)
			for number := range many {
				statuses = append(statuses, running.entry(t, guest(number), paths[number%3], fmt.Sprintf("honest %d", number)))
			}

			expected(t, test.name+" with large files, entries of others", statuses, http.StatusSeeOther)

			page, ready := get(t, owner.client, running.address+"/").body, get(t, owner.client, running.address+"/readyz").body
			t.Logf("%s, a warning on the page: %t, and for monitoring: %t of the time", test.name, strings.Contains(strings.ToLower(page), "storage"), strings.Contains(ready, "storage"))
			running.stop(t)
		})
	}
}

// Whoever knows the address of one form sends bodies that never end, from many addresses.
func TestSlowBodiesDoNotStopOtherVisitors(t *testing.T) {
	t.Parallel()
	onlyLinux(t)

	coverage.Lock()
	defer coverage.Unlock()

	running := serve(t, t.TempDir())
	owner := settle(t, running)
	other := newForm(t, running, owner)
	stop := each(200, func(number int) {
		conn := begin(t, running, owner.path, pairs+fmt.Sprintf("X-Forwarded-For: 198.%d.%d.%d\r\n", 18+number>>16&1, number>>8&255, number&255), 1000, 1)
		if conn != nil {
			linger(conn)
			shut(t, conn)
		}
	})

	time.Sleep(3 * time.Second)

	attacked, untouched, pages := make([]int, 0, many), make([]int, 0, many), make([]int, 0, many)

	for number := range many {
		attacked = append(attacked, running.entry(t, guest(number), owner.path, strconv.Itoa(number)))
		untouched = append(untouched, running.entry(t, guest(number), other, strconv.Itoa(number)))
		pages = append(pages, get(t, owner.client, running.address+"/").status)
	}

	expected(t, "the same form", attacked, http.StatusSeeOther)
	expected(t, "another form", untouched, http.StatusSeeOther)
	expected(t, "pages of the owner", pages, http.StatusOK)
	running.kill(t)
	stop()
}
