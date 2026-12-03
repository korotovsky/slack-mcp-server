package provider

import (
	"net/http"

	"github.com/rusq/slackdump/v3/auth"
)

func newBrowserSessionAuth(xoxcToken, xoxdCookie, dbdCookie string) (auth.ValueAuth, error) {
	sessionAuth, err := auth.NewValueAuth(xoxcToken, xoxdCookie)
	if err != nil || dbdCookie == "" {
		return sessionAuth, err
	}

	sessionCookies := append(sessionAuth.Cookies(), &http.Cookie{
		Name:   "dbd",
		Value:  dbdCookie,
		Path:   "/",
		Domain: ".slack.com",
		Secure: true,
	})
	return auth.NewValueCookiesAuth(xoxcToken, sessionCookies)
}
