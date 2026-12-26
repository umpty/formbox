package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

// Security is how the connection to the mail server is protected.
type Security string

const (
	// StartTLS begins in the open and refuses to go on without encryption.
	StartTLS Security = "starttls"
	// TLS is encrypted from the first byte.
	TLS Security = "tls"
	// Open is not encrypted. It is for a server on the same machine.
	Open Security = "none"
)

const (
	connectTime = 15 * time.Second
	sendTime    = 90 * time.Second
)

// The reasons why a mail cannot be sent.
var (
	ErrNoServer   = errors.New("no mail server is set")
	errNoStartTLS = errors.New("the mail server offers no STARTTLS")
	errNoAuth     = errors.New("the mail server offers no way to sign in that formbox knows")
	errSlow       = errors.New("the mail server takes too long")
	errOpen       = errors.New("the password is not sent without encryption")
)

// Server is the mail server that takes the mail.
type Server struct {
	Host     string
	Port     string
	Security Security
	User     string
	Password string
	From     mail.Address
	// Roots are the authorities to trust. Nil means those of the machine.
	Roots *x509.CertPool
}

// Send hands a message to the server. Without an error the server has taken it.
func (s *Server) Send(ctx context.Context, message *Message) error {
	if s == nil || s.Host == "" {
		return ErrNoServer
	}

	ctx, cancel := context.WithTimeout(ctx, sendTime)
	defer cancel()

	conn, err := (&net.Dialer{Timeout: connectTime}).DialContext(ctx, "tcp", net.JoinHostPort(s.Host, s.Port))
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	// Closing the connection ends the talk wherever it is. Nobody can be told when that fails, and it makes no difference.
	hangUp := func() { conn.Close() } //nolint:errcheck,gosec // see above
	defer hangUp()

	stop := context.AfterFunc(ctx, hangUp)
	defer stop()

	err = s.talk(conn, message)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", errSlow, err)
	}

	return err
}

func (s *Server) tls() *tls.Config {
	return &tls.Config{ServerName: s.Host, RootCAs: s.Roots, MinVersion: tls.VersionTLS12}
}

func (s *Server) talk(conn net.Conn, message *Message) error {
	if s.Security == TLS {
		conn = tls.Client(conn, s.tls())
	}

	client, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		return fmt.Errorf("greeting: %w", err)
	}

	if failure := s.begin(client); failure != nil {
		return failure
	}

	if err = client.Mail(s.From.Address); err != nil {
		return fmt.Errorf("sender: %w", err)
	}

	if err = client.Rcpt(message.To); err != nil {
		return fmt.Errorf("recipient: %w", err)
	}

	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("content: %w", err)
	}

	if _, err = writer.Write(message.bytes(s.From)); err != nil {
		return fmt.Errorf("content: %w", err)
	}

	if err = writer.Close(); err != nil {
		return fmt.Errorf("content: %w", err)
	}

	// The server has the mail. What happens to the goodbye makes no difference, and sending it again would be wrong.
	client.Quit() //nolint:errcheck,gosec // see above

	return nil
}

// begin greets the server, turns on the encryption and signs in.
func (s *Server) begin(client *smtp.Client) error {
	if err := client.Hello(s.greeting()); err != nil {
		return fmt.Errorf("greeting: %w", err)
	}

	if s.Security == StartTLS {
		if offered, _ := client.Extension("STARTTLS"); !offered {
			return errNoStartTLS
		}

		if err := client.StartTLS(s.tls()); err != nil {
			return fmt.Errorf("encryption: %w", err)
		}
	}

	if s.User != "" {
		if err := s.signIn(client); err != nil {
			return fmt.Errorf("sign in: %w", err)
		}
	}

	return nil
}

// greeting is the name that the server is greeted with. The name of the machine would tell more than the mail server has to know.
func (s *Server) greeting() string {
	return s.From.Address[strings.LastIndexByte(s.From.Address, '@')+1:]
}

func (s *Server) signIn(client *smtp.Client) error {
	if s.Security == Open && !isLocal(s.Host) {
		return errOpen
	}

	_, offered := client.Extension("AUTH")
	methods := strings.FieldsSeq(strings.ToUpper(offered))

	for method := range methods {
		switch method {
		case "PLAIN":
			return client.Auth(plain{s.User, s.Password}) //nolint:wrapcheck // the caller says what it was doing
		case "LOGIN":
			return client.Auth(&login{user: s.User, password: s.Password}) //nolint:wrapcheck // the caller says what it was doing
		}
	}

	return errNoAuth
}

func isLocal(host string) bool {
	address := net.ParseIP(host)

	return host == "localhost" || address != nil && address.IsLoopback()
}

type plain struct{ user, password string }

func (p plain) Start(*smtp.ServerInfo) (protocol string, first []byte, err error) {
	return "PLAIN", []byte("\x00" + p.user + "\x00" + p.password), nil
}

func (plain) Next([]byte, bool) ([]byte, error) { return nil, nil }

// login is an older way, and the only one that some servers have.
type login struct {
	user, password string
	asked          int
}

func (*login) Start(*smtp.ServerInfo) (protocol string, first []byte, err error) {
	return "LOGIN", nil, nil
}

func (l *login) Next(_ []byte, more bool) ([]byte, error) { //nolint:revive // the interface has it
	if !more {
		return nil, nil
	}

	l.asked++
	if l.asked == 1 {
		return []byte(l.user), nil
	}

	return []byte(l.password), nil
}
