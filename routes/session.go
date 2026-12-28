package routes

import (
	"time"

	"goexpenses/database"
	"goexpenses/util"

	"github.com/labstack/echo/v4"
)

const (
	newSessionRateLimit       = 100
	newSessionRateLimitWindow = time.Hour
)

// currentOrNewSession returns the hash of the request's session. A request
// without one gets a new, signed-out session and its cookie.
func currentOrNewSession(c echo.Context) (string, error) {
	if sessionHash, _ := c.Get("_id").(string); sessionHash != "" {
		return sessionHash, nil
	}
	token, tokenHash, err := util.NewSessionToken()
	if err != nil {
		return "", err
	}
	if _, err := database.Db.Exec(`INSERT INTO sessions (uuid) VALUES ($1)`, tokenHash); err != nil {
		return "", err
	}
	setSessionCookie(c, token, tokenHash)
	return tokenHash, nil
}

// StartVisitorSession gives a visitor a session to keep a message or the
// chosen language in. The number of new sessions per client is limited, as
// these requests need no sign-in; over the limit the visitor stays without a
// session. Signing in is not affected, it has its own limits.
func StartVisitorSession(c echo.Context) error {
	if sessionHash, _ := c.Get("_id").(string); sessionHash != "" {
		return nil
	}
	rule := rateLimitRule{key: rateLimitIPKey("new-session", c), limit: newSessionRateLimit, window: newSessionRateLimitWindow}
	if allowed, _ := publicRequestLimiter.allow(time.Now(), rule); !allowed {
		return nil
	}
	_, err := currentOrNewSession(c)
	return err
}
