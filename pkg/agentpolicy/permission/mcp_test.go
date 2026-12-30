package permission

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestServerAddress(t *testing.T) {
	for _, tc := range []struct {
		url     string
		command []string
		server  string
		started []string
		want    bool
	}{
		{url: "https://A.example.com/*", server: "HTTPS://a.example.com/x", want: true},
		{url: "https://a.example.com/x", server: "https://a.example.com/X"},
		{url: "https://a.example.com/x", server: "https://a+example.com/x"},
		{url: "*"},
		{command: []string{"npx", "x"}, started: []string{"npx", "x"}, want: true},
		{command: []string{"npx", "*"}, started: []string{"npx", "x"}},
		{command: []string{"npx"}, server: "https://a"},
	} {
		assert.Equal(t, tc.want, ServerAddress(tc.url, tc.command)(tc.server, tc.started), "%+v", tc)
	}
}
