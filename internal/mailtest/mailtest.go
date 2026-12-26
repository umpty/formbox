// Package mailtest is a mail server for tests.
package mailtest

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const waiting = 100

// Server takes mail and does what the test wants.
type Server struct {
	Host, Port string
	// Roots trust the certificate of the server.
	Roots *x509.CertPool
	// Mails are the mails that arrived, with the commands that came before.
	Mails chan string

	listener net.Listener
	certs    *tls.Config
	work     sync.WaitGroup

	mutex  sync.Mutex
	offers string
	refuse string
}

// Start starts a server that offers the extensions, one per line.
func Start(tb testing.TB, offers string) *Server {
	tb.Helper()

	borrowed := httptest.NewTLSServer(nil)
	defer borrowed.Close()

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}

	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		tb.Fatal(err)
	}

	server := &Server{
		Host: host, Port: port, Roots: x509.NewCertPool(), Mails: make(chan string, waiting), listener: listener,
		certs: &tls.Config{Certificates: borrowed.TLS.Certificates, MinVersion: tls.VersionTLS12}, offers: offers,
	}
	server.Roots.AddCert(borrowed.Certificate())
	server.work.Go(server.accept)

	tb.Cleanup(func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			tb.Error(err)
		}

		server.work.Wait()
	})

	return server
}

// Refuse makes the server answer a command with an error from now on. Nothing means that it takes everything.
func (s *Server) Refuse(command string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.refuse = command
}

func (s *Server) refuses(line string) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	return s.refuse != "" && strings.HasPrefix(line, s.refuse)
}

func (s *Server) accept() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}

		s.work.Go(func() { s.serve(conn) })
	}
}

type session struct {
	conn   net.Conn
	reader *bufio.Reader
	log    strings.Builder
	safe   bool
}

func (s *session) sayf(format string, values ...any) {
	if _, err := fmt.Fprintf(s.conn, format+"\r\n", values...); err != nil {
		return
	}
}

func (s *Server) serve(conn net.Conn) {
	session := &session{conn: conn, reader: bufio.NewReader(conn)}

	defer func() {
		if err := session.conn.Close(); err != nil {
			return
		}
	}()

	session.sayf("220 test")

	for {
		line, err := session.reader.ReadString('\n')
		if err != nil {
			return
		}

		line = strings.TrimSpace(line)
		session.log.WriteString(line + "\n")

		if s.refuses(line) {
			session.sayf("550 5.7.1 not wanted")

			continue
		}

		if !s.answer(session, line) {
			return
		}
	}
}

func (s *Server) answer(session *session, line string) bool {
	command, _, _ := strings.Cut(line, " ")

	switch strings.ToUpper(command) {
	case "EHLO":
		session.sayf("250-test")

		s.offer(session)
	case "STARTTLS":
		session.sayf("220 go")
		session.conn = tls.Server(session.conn, s.certs)
		session.reader, session.safe = bufio.NewReader(session.conn), true
	case "AUTH":
		if strings.HasSuffix(line, "LOGIN") {
			s.askForLogin(session)
		}

		session.sayf("235 fine")
	case "DATA":
		session.sayf("354 go")
		s.take(session)
		session.sayf("250 taken")
	case "QUIT":
		session.sayf("221 bye")

		return false
	default:
		session.sayf("250 fine")
	}

	return true
}

func (s *Server) offer(session *session) {
	for offer := range strings.FieldsFuncSeq(s.offers, func(letter rune) bool { return letter == '\n' }) {
		if !session.safe || offer != "STARTTLS" {
			session.sayf("250-%s", offer)
		}
	}

	session.sayf("250 8BITMIME")
}

func (*Server) askForLogin(session *session) {
	for _, question := range []string{"Username:", "Password:"} {
		session.sayf("334 %s", base64.StdEncoding.EncodeToString([]byte(question)))

		line, err := session.reader.ReadString('\n')
		if err != nil {
			return
		}

		answer, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
		if err != nil {
			return
		}

		session.log.WriteString("answer " + string(answer) + "\n")
	}
}

func (s *Server) take(session *session) {
	for {
		line, err := session.reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) || line == ".\r\n" || line == "" {
			break
		}

		session.log.WriteString(line)
	}

	s.Mails <- session.log.String()
	session.log.Reset()
}
