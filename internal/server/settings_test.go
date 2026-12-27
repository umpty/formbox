package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/post"
	"github.com/umpty/formbox/internal/server"
)

const (
	noSize      = "needs a size"
	hostAndPort = "needs a host and a port"
)

const (
	listenOption = "listen"
	urlOption    = "url"
	outOfRange   = "is out of range"
)

func parse(changes ...string) (*server.Settings, error) {
	given := map[string]string{"data": "x"}

	for _, setting := range server.SettingList() {
		if _, found := given[setting.Option]; !found {
			given[setting.Option] = setting.Default
		}
	}

	for index := 0; index+1 < len(changes); index += 2 {
		given[changes[index]] = changes[index+1]
	}

	return server.Parse(func(option string) string { return given[option] }) //nolint:wrapcheck // the test looks into it
}

func TestDefaults(t *testing.T) { //nolint:paralleltest // it looks at the environment
	settings := assert.Must(parse())(t)
	assert.Equal(t, "address", settings.Public.String(), "http://127.0.0.1:8080")
	assert.Equal(t, "sizes", []int64{settings.MaxUpload, settings.MaxStorage, settings.MinFree}, []int64{10 << 20, 10 << 30, 256 << 20})
	assert.Equal(t, "mail", settings.Mail.Host, "")
}

func TestMailSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	assert.OK(t, os.WriteFile(path, []byte("geheim\n"), 0o600))
	t.Setenv(server.PasswordFileVariable, path)

	settings := assert.Must(parse("smtp", "mail.example.org:465", "smtp-user", "me", "mail-from", "Forms <forms@example.org>"))(t)
	assert.Equal(t, "server", []string{settings.Mail.Host, settings.Mail.Port, string(settings.Mail.Security), settings.Mail.Password, settings.Mail.From.Address},
		[]string{"mail.example.org", "465", "tls", "geheim", "forms@example.org"})

	settings = assert.Must(parse("smtp", "mail.example.org:587", "smtp-user", "me", "mail-from", "forms@example.org"))(t)
	assert.Equal(t, "security", settings.Mail.Security, mail.StartTLS)

	settings = assert.Must(parse("smtp", "localhost:25", "smtp-security", "none", "smtp-user", "me", "mail-from", "forms@example.org"))(t)
	assert.Equal(t, "security", settings.Mail.Security, mail.Open)

	_, err := parse()
	assert.True(t, "a password without a user", err != nil)
	t.Setenv(server.PasswordVariable, "x")

	_, err = parse("smtp-user", "me")
	assert.Contains(t, err.Error(), "are both set")
	assert.Lacks(t, err.Error(), "geheim")
	t.Setenv(server.PasswordVariable, "")
	t.Setenv(server.PasswordFileVariable, path+"x")

	_, err = parse("smtp-user", "me")
	assert.Contains(t, err.Error(), server.PasswordFileVariable)
}

func TestRefusesWrongSettings(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ option, text, says string }{
		{listenOption, "8080", hostAndPort},
		{listenOption, ":x", hostAndPort},
		{urlOption, "forms.example.com", "needs an address such as"},
		{urlOption, "https://forms.example.com/path", "without a path"},
		{urlOption, "http://forms.example.com", "over plain HTTP"},
		{"rate", "0", outOfRange},
		{"rate", "x", outOfRange},
		{"max-upload", "101M", outOfRange},
		{"max-upload", "1X", noSize},
		{"max-storage", "x", noSize},
		{"min-free", "-1", outOfRange},
		{"visitor-storage", "much", noSize},
		{"insecure-http", "maybe", "needs true or false"},
		{"smtp", "mail.example.com", "needs a host and a port, such as mail.example.com:587"},
		{"smtp", ":587", hostAndPort},
		{"smtp-security", "ssl", "needs starttls, tls or none"},
		{"mail-from", "x", "needs a mail address"},
		{"mail-from", "\"a b\"@example.org", "needs a mail address"},
	} {
		_, err := parse(test.option, test.text)
		if err == nil || !strings.Contains(err.Error(), "--"+test.option) || !strings.Contains(err.Error(), test.says) {
			t.Errorf("--%s %q: %v, want %q", test.option, test.text, err, test.says)
		}
	}

	_, err := parse("smtp", "mail.example.org:587")
	assert.True(t, "a mail server without a sender", err != nil)
}

func TestAcceptsOtherAddresses(t *testing.T) {
	t.Parallel()

	for _, changes := range [][]string{
		{urlOption, "https://forms.example.com/"},
		{urlOption, "http://localhost:9"},
		{urlOption, "http://[::1]:9"},
		{urlOption, "http://forms.example.com", "insecure-http", "true"},
		{listenOption, "[::]:0"},
		{"max-storage", "0"},
	} {
		_, err := parse(changes...)
		assert.OK(t, err)
	}
}

func TestTheBudgetOfAVisitorHasADefault(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]int64{"": post.Usual, "0": 0, "2G": 2 << 30} {
		assert.Equal(t, text, assert.Must(parse("visitor-storage", text))(t).VisitorStorage, want)
	}
}

func TestDataDirectories(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/data")
	t.Setenv("LOCALAPPDATA", "/data")
	assert.Equal(t, "standard", assert.Must(server.DataDirectory(""))(t), filepath.FromSlash("/data/formbox"))
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("HOME", "/home/x")
	t.Setenv("USERPROFILE", "/home/x")
	assert.Contains(t, assert.Must(server.DataDirectory(""))(t), "formbox")
	assert.Equal(t, "own", assert.Must(server.DataDirectory("x"))(t), "x")
}
