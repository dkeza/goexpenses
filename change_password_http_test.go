package main

import (
	"net/http"
	"net/url"
	"testing"

	"goexpenses/util"
)

// TestHTTPChangePasswordRevokesResetLink checks that a reset link requested
// before a password change can no longer replace the new password.
func TestHTTPChangePasswordRevokesResetLink(t *testing.T) {
	server, db := startTestApp(t)
	user := createTestUser(t, db, "changer")
	token, tokenHash, err := util.NewPasswordResetToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO passwordresets (email, token) VALUES ($1, $2)`, user.username+"@example.com", tokenHash); err != nil {
		t.Fatal(err)
	}

	const newPassword = "a-new-password-1"
	client := newTestClient(t, server)
	client.login(user)
	changed := client.post("/changepassword", url.Values{"currentpassword": {integrationPassword}, "password": {newPassword}, "repeatpassword": {newPassword}})
	if changed.status != http.StatusSeeOther || changed.location != "/posts" {
		t.Fatalf("password change = %d to %q, want a redirect to /posts", changed.status, changed.location)
	}

	attacker := newTestClient(t, server)
	attacker.get("/")
	const otherPassword = "another-password-1"
	reset := attacker.post("/changepassword", url.Values{"_token": {token}, "password": {otherPassword}, "repeatpassword": {otherPassword}})
	if reset.status != http.StatusSeeOther || reset.location != "/reset" {
		t.Fatalf("old reset link = %d to %q, want a redirect to /reset", reset.status, reset.location)
	}
	if response := attacker.post("/auth", url.Values{"username": {user.username}, "password": {newPassword}}); response.location != "/posts" {
		t.Fatalf("sign-in with the new password = %d to %q", response.status, response.location)
	}
}

func TestHTTPChangePasswordLimitsGuesses(t *testing.T) {
	server, db := startTestApp(t)
	user := createTestUser(t, db, "guessed")
	client := newTestClient(t, server)
	client.login(user)

	const newPassword = "a-new-password-1"
	guess := url.Values{"currentpassword": {"wrong-password-1"}, "password": {newPassword}, "repeatpassword": {newPassword}}
	for i := range 10 {
		if response := client.post("/changepassword", guess); response.status != http.StatusSeeOther {
			t.Fatalf("guess %d = %d, want a redirect", i+1, response.status)
		}
	}
	if response := client.post("/changepassword", guess); response.status != http.StatusTooManyRequests {
		t.Fatalf("guess over the limit = %d, want 429", response.status)
	}
}
