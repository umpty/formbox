package server

import (
	"errors"
	"fmt"
	"math"
	"net"
	netmail "net/mail"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/post"
)

const (
	largestUpload = 100 << 20
	largestRate   = 10000
	kibi          = 1 << 10
	connections   = 2000
	defaultPort   = "8080"
	loopbackHost  = "127.0.0.1"
	plainScheme   = "http"
	secureScheme  = "https"
	windows       = "windows"
	encryptedPort = "465"
)

// The reasons to refuse a setting.
var (
	errURL      = errors.New("needs an address such as https://forms.example.com, without a path")
	errInsecure = errors.New("sends the password over plain HTTP. Use https, or set FORMBOX_INSECURE_HTTP=true to accept that")
	errSize     = errors.New("needs a size such as 500K, 25M or 10G")
	errRange    = errors.New("is out of range")
	errListen   = errors.New("needs a host and a port, such as 127.0.0.1:8080 or :8080")
	errBool     = errors.New("needs true or false")
	errMailHost = errors.New("needs a host and a port, such as mail.example.com:587")
	errMailFrom = errors.New("needs a mail address, such as forms@example.com")
	errSecurity = errors.New("needs starttls, tls or none")
	errPassword = errors.New("FORMBOX_SMTP_PASSWORD and FORMBOX_SMTP_PASSWORD_FILE are both set")
	errNoUser   = errors.New("a password for the mail server needs FORMBOX_SMTP_USER")
	errNoHome   = errors.New("no directory for data is known, set FORMBOX_DATA")
)

// Setting is one thing that can be configured, as an option or in the environment.
type Setting struct {
	Option   string
	Variable string
	Default  string
	Help     string
}

// SettingList lists the settings of the server.
func SettingList() []Setting {
	return []Setting{
		{"listen", "FORMBOX_LISTEN", loopbackHost + ":" + defaultPort, "address and port to listen on"},
		{"url", "FORMBOX_URL", "", "public address, such as https://forms.example.com (default http://127.0.0.1 with the port)"},
		{"data", "FORMBOX_DATA", "", "directory of the data (default " + dataHelp() + ")"},
		{"smtp", "FORMBOX_SMTP", "", "mail server, such as mail.example.com:587"},
		{"smtp-security", "FORMBOX_SMTP_SECURITY", "", "starttls, tls or none (default tls on port 465, otherwise starttls)"},
		{"smtp-user", "FORMBOX_SMTP_USER", "", "name to sign in with at the mail server"},
		{"mail-from", "FORMBOX_MAIL_FROM", "", "address that mail comes from"},
		{"rate", "FORMBOX_RATE", "10", "entries per minute that a form takes in the long run, before it suspects those who send many"},
		{"max-upload", "FORMBOX_MAX_UPLOAD", "10M", "largest size of all files of an entry, up to 100M"},
		{"max-storage", "FORMBOX_MAX_STORAGE", "10G", "refuse entries when the data is this large, 0 for no limit"},
		{"visitor-storage", "FORMBOX_VISITOR_STORAGE", "", "what one network address can store in a day, 0 for no limit (default by --max-upload and --max-storage, see the README)"},
		{"min-free", "FORMBOX_MIN_FREE", "256M", "refuse entries when the disk has less free than this"},
		{"insecure-http", "FORMBOX_INSECURE_HTTP", "false", "allow a public address without https"},
	}
}

// The variables that hold the password for the mail server. An option would show it in the list of processes.
const (
	PasswordVariable     = "FORMBOX_SMTP_PASSWORD"      //nolint:gosec // the name, not the password
	PasswordFileVariable = "FORMBOX_SMTP_PASSWORD_FILE" //nolint:gosec // the name, not the password
)

func dataHelp() string {
	if runtime.GOOS == windows {
		return `%LOCALAPPDATA%\formbox`
	}

	if runtime.GOOS == "darwin" {
		return "~/Library/Application Support/formbox"
	}

	return "~/.local/share/formbox"
}

// Settings are the checked settings of the server.
type Settings struct {
	Listen     string
	Public     *url.URL
	Data       string
	Mail       mail.Server
	MaxUpload  int64
	Rate       int
	MaxStorage int64
	// VisitorStorage is how much one visitor can store in a day, as post.Limits has it.
	VisitorStorage int64
	MinFree        int64
	// CleanEvery is the time between two looks for entries that are too old. It is no option.
	CleanEvery time.Duration
	// Connections is how many are open at once. It is no option.
	Connections int
}

// Parse checks the settings. The function gives the text of a setting by the name of its option.
func Parse(text func(option string) string) (*Settings, error) {
	settings := &Settings{Listen: text("listen"), CleanEvery: time.Minute, Connections: connections}
	settings.Mail.User = text("smtp-user")

	var insecure bool

	checks := []struct {
		option string
		check  func(text string) error
	}{
		{"listen", checkListen},
		{"max-upload", into(&settings.MaxUpload, sizeWithin(1, largestUpload))},
		{"max-storage", into(&settings.MaxStorage, sizeWithin(0, math.MaxInt64))},
		{"visitor-storage", into(&settings.VisitorStorage, parseVisitorStorage)},
		{"min-free", into(&settings.MinFree, sizeWithin(0, math.MaxInt64))},
		{"rate", into(&settings.Rate, parseRate)},
		{"data", into(&settings.Data, DataDirectory)},
		{"insecure-http", into(&insecure, parseBool)},
		{"url", func(text string) error { return settings.setPublic(text, insecure) }},
		{"smtp", settings.setMailServer},
		{"smtp-security", settings.setSecurity},
		{"mail-from", settings.setSender},
	}

	var problems []error

	for _, one := range checks {
		if err := one.check(text(one.option)); err != nil {
			problems = append(problems, fmt.Errorf("--%s %q %w", one.option, text(one.option), err))
		}
	}

	return settings, errors.Join(append(problems, settings.setPassword())...)
}

func into[T any](target *T, parse func(string) (T, error)) func(string) error {
	return func(text string) error {
		value, err := parse(text)
		*target = value

		return err
	}
}

func (s *Settings) setMailServer(text string) error {
	if text == "" {
		return nil
	}

	host, port, err := net.SplitHostPort(text)
	if number, failure := strconv.ParseUint(port, 10, 16); err != nil || host == "" || failure != nil || number == 0 {
		return errMailHost
	}

	s.Mail.Host, s.Mail.Port = host, port

	return nil
}

func (s *Settings) setSecurity(text string) error {
	switch security := mail.Security(text); {
	case text == "" && s.Mail.Port == encryptedPort:
		s.Mail.Security = mail.TLS
	case text == "":
		s.Mail.Security = mail.StartTLS
	case security == mail.TLS, security == mail.StartTLS, security == mail.Open:
		s.Mail.Security = security
	default:
		return errSecurity
	}

	return nil
}

func (s *Settings) setSender(text string) error {
	if text == "" && s.Mail.Host == "" {
		return nil
	}

	parsed, err := netmail.ParseAddress(text)
	if err != nil {
		return errMailFrom
	}

	if _, valid := mail.Address(parsed.Address); !valid {
		return errMailFrom
	}

	s.Mail.From = *parsed

	return nil
}

func (s *Settings) setPassword() error {
	password, path := os.Getenv(PasswordVariable), os.Getenv(PasswordFileVariable)

	if password != "" && path != "" {
		return errPassword
	}

	if path != "" {
		content, err := os.ReadFile(path) //nolint:gosec // the path is a setting of the owner
		if err != nil {
			return fmt.Errorf("%s: %w", PasswordFileVariable, err)
		}

		password = strings.TrimRight(string(content), "\r\n")
	}

	if password != "" && s.Mail.User == "" {
		return errNoUser
	}

	s.Mail.Password = password

	return nil
}

func (s *Settings) setPublic(text string, insecure bool) error { //nolint:revive // it is a setting too
	address, err := parseURL(text, s.Listen)
	if err != nil {
		return err
	}

	s.Public = address

	if insecure {
		return nil
	}

	return checkPrivate(address)
}

// checkPrivate refuses an address where the password can be read on its way.
func checkPrivate(address *url.URL) error {
	if address.Scheme == plainScheme && !loopback(address.Hostname()) {
		return errInsecure
	}

	return nil
}

func parseBool(text string) (bool, error) {
	value, err := strconv.ParseBool(text)
	if err != nil {
		return false, errBool
	}

	return value, nil
}

func parseVisitorStorage(text string) (int64, error) {
	if text == "" {
		return post.Usual, nil
	}

	return parseSize(text, 0, math.MaxInt64)
}

func parseRate(text string) (int, error) {
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 || number > largestRate {
		return 0, errRange
	}

	return number, nil
}

// DataDirectory returns the directory of the data, or the usual place on this system when the text is empty.
func DataDirectory(text string) (string, error) {
	if text != "" {
		return text, nil
	}

	if directory := os.Getenv("XDG_DATA_HOME"); directory != "" && runtime.GOOS != windows {
		return filepath.Join(directory, "formbox"), nil
	}

	if directory := os.Getenv("LOCALAPPDATA"); directory != "" && runtime.GOOS == windows {
		return filepath.Join(directory, "formbox"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", errNoHome
	}

	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "formbox"), nil
	}

	return filepath.Join(home, ".local", "share", "formbox"), nil
}

func checkListen(address string) error {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return errListen
	}

	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 && port != "0" {
		return errListen
	}

	return nil
}

func parseURL(text, listen string) (*url.URL, error) {
	if text == "" {
		_, port, err := net.SplitHostPort(listen)
		if err != nil {
			port = defaultPort
		}

		return &url.URL{Scheme: plainScheme, Host: net.JoinHostPort(loopbackHost, port)}, nil
	}

	parsed, err := url.Parse(strings.TrimSuffix(text, "/"))
	if err != nil || parsed.Hostname() == "" || parsed.Scheme != plainScheme && parsed.Scheme != secureScheme {
		return nil, errURL
	}

	plain := &url.URL{Scheme: parsed.Scheme, Host: parsed.Host}
	if plain.String() != parsed.String() {
		return nil, errURL
	}

	return plain, nil
}

func loopback(host string) bool {
	address := net.ParseIP(host)

	return strings.EqualFold(host, "localhost") || address != nil && address.IsLoopback()
}

func sizeWithin(smallest, largest int64) func(string) (int64, error) {
	return func(text string) (int64, error) { return parseSize(text, smallest, largest) }
}

func parseSize(text string, smallest, largest int64) (int64, error) {
	units := map[string]int64{"": 1, "K": kibi, "M": kibi * kibi, "G": kibi * kibi * kibi, "T": kibi * kibi * kibi * kibi}

	digits := strings.TrimRight(text, "KMGTkmgt")

	unit, found := units[strings.ToUpper(text[len(digits):])]
	if !found {
		return 0, errSize
	}

	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, errSize
	}

	if number < 0 || number > largest/unit || number*unit < smallest {
		return 0, errRange
	}

	return number * unit, nil
}
