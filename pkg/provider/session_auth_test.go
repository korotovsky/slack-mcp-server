package provider

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var fakeXoxcToken = "xoxc-1111111111-2222222222-3333333333-" + strings.Repeat("a", 64)

const fakeXoxdCookie = "xoxd-fake-d-cookie"

func sessionCookieNames(sessionCookies []*http.Cookie) []string {
	names := make([]string, 0, len(sessionCookies))
	for _, sessionCookie := range sessionCookies {
		names = append(names, sessionCookie.Name)
	}
	return names
}

func TestUnitBrowserSessionAuthWithoutDbdKeepsDefaultCookies(t *testing.T) {
	sessionAuth, err := newBrowserSessionAuth(fakeXoxcToken, fakeXoxdCookie, "")
	require.NoError(t, err)

	assert.Equal(t, fakeXoxcToken, sessionAuth.SlackToken())
	assert.Equal(t, []string{"d", "d-s"}, sessionCookieNames(sessionAuth.Cookies()))
}

func TestUnitBrowserSessionAuthWithDbdAddsDbdCookie(t *testing.T) {
	sessionAuth, err := newBrowserSessionAuth(fakeXoxcToken, fakeXoxdCookie, "v1-signed-fake-dbd")
	require.NoError(t, err)

	sessionCookies := sessionAuth.Cookies()
	assert.Equal(t, fakeXoxcToken, sessionAuth.SlackToken())
	assert.Equal(t, []string{"d", "d-s", "dbd"}, sessionCookieNames(sessionCookies))

	dbdCookie := sessionCookies[2]
	assert.Equal(t, "v1-signed-fake-dbd", dbdCookie.Value)
	assert.Equal(t, ".slack.com", dbdCookie.Domain)
	assert.Equal(t, "/", dbdCookie.Path)
	assert.True(t, dbdCookie.Secure)
}
