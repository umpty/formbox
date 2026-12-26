package visitor_test

import (
	"net/http"
	"testing"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/visitor"
)

const (
	stranger = "203.0.113.9"
	behind   = "198.51.100.1"
	proxy    = "127.0.0.1:1"
	local    = "127.0.0.1"
)

func TestTellsWhoAsks(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		remote string
		header []string
		want   visitor.Visitor
	}{
		{"203.0.113.9:1", nil, visitor.Visitor{Address: stranger, Network: stranger}},
		{"203.0.113.9:1", []string{behind}, visitor.Visitor{Address: stranger, Network: stranger}},
		{proxy, []string{"6.6.6.6, 198.51.100.1"}, visitor.Visitor{Address: behind, Network: behind}},
		{"10.0.0.1:1", []string{"6.6.6.6", behind}, visitor.Visitor{Address: behind, Network: behind}},
		{"[::1]:1", []string{"2001:db8:1:2:3:4:5:6"}, visitor.Visitor{Address: "2001:db8:1:2:3:4:5:6", Network: "2001:db8:1:2::/64"}},
		{"[::ffff:127.0.0.1]:1", []string{"::ffff:198.51.100.1"}, visitor.Visitor{Address: behind, Network: behind}},
		{proxy, nil, visitor.Visitor{Address: local, Network: local, Shared: true}},
		{proxy, []string{"nonsense"}, visitor.Visitor{Address: local, Network: local, Shared: true}},
		{"@", nil, visitor.Visitor{Address: "@", Network: "@", Shared: true}},
	} {
		request := &http.Request{RemoteAddr: test.remote, Header: http.Header{"X-Forwarded-For": test.header}}
		assert.Equal(t, test.remote, visitor.Of(request), test.want)
	}
}
