package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"goexpenses/util"
)

const countSessions = `SELECT COUNT(*) FROM sessions`

func TestHTTPVisitsDoNotCreateSessions(t *testing.T) {
	server, db := startTestApp(t)
	client := newTestClient(t, server)
	for _, path := range []string{"/", "/?lang=EN", "/?lang=XX", "/login", "/register", "/reset", "/changepassword", "/posts", "/admin", "/login/2fa", "/account/2fa", "/missing"} {
		client.get(path)
	}
	client.post("/missing", nil)
	client.post("/logout", nil)
	client.post("/login/2fa", url.Values{"code": {"123456"}})
	if count := countRows(t, db, countSessions); count != 0 {
		t.Fatalf("visits created %d sessions", count)
	}
}

func TestHTTPVisitorSessionKeepsMessageAndLanguage(t *testing.T) {
	server, db := startTestApp(t)
	client := newTestClient(t, server)
	client.get("/")

	// The first refused sign-in needs a session for its message.
	if response := client.post("/auth", url.Values{"username": {"nobody"}, "password": {"wrong-password-1"}}); response.location != "/login" {
		t.Fatalf("refused sign-in = %d to %q", response.status, response.location)
	}
	const message = "Unknown user or invalid password!"
	if page := client.get("/login"); !strings.Contains(page.body, message) {
		t.Error("the message of the refused sign-in is missing")
	}
	if page := client.get("/login"); strings.Contains(page.body, message) {
		t.Error("the message is shown twice")
	}

	client.get("/?lang=DE")
	if page := client.get("/login"); !strings.Contains(page.body, `<html lang="de"`) {
		t.Error("the chosen language was not kept")
	}
	if count := countRows(t, db, countSessions); count != 1 {
		t.Errorf("%d sessions for one visitor, want 1", count)
	}

	other := newTestClient(t, server)
	other.get("/?lang=DE")
	if page := other.get("/login"); !strings.Contains(page.body, `<html lang="de"`) {
		t.Error("the language chosen on the first visit was not kept")
	}
}

func TestHTTPSignInWithoutSessionCreatesOne(t *testing.T) {
	server, db := startTestApp(t)
	user := createTestUser(t, db, "newcomer")
	client := newTestClient(t, server)
	// Only the final token is sent, not one that the sign-in has replaced.
	form := url.Values{"username": {user.username}, "password": {integrationPassword}}
	request, err := http.NewRequest(http.MethodPost, server.URL+"/auth", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	signIn, err := client.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	signIn.Body.Close()
	sent := 0
	for _, cookie := range signIn.Cookies() {
		if cookie.Name == util.SessionCookieName {
			sent++
		}
	}
	if signIn.Header.Get("Location") != "/posts" || sent != 1 {
		t.Errorf("sign-in = %d to %q with %d session cookies, want 1", signIn.StatusCode, signIn.Header.Get("Location"), sent)
	}
	if response := client.get("/posts"); response.status != http.StatusOK {
		t.Fatalf("posts after sign-in = %d to %q", response.status, response.location)
	}
	if countRows(t, db, countSessions) != 1 || countRows(t, db, countSessions+` WHERE user_id = $1`, user.id) != 1 {
		t.Error("sign-in did not leave exactly one session of the user")
	}
}

func TestHTTPVisitorSessionsAreLimited(t *testing.T) {
	server, db := startTestApp(t)
	user := createTestUser(t, db, "unaffected")
	for range 105 {
		// A new client without cookies each time.
		if page := newTestClient(t, server).get("/?lang=DE"); page.status != http.StatusOK || !strings.Contains(page.body, `<html lang="de"`) {
			t.Fatalf("page in the chosen language = %d", page.status)
		}
	}
	if count := countRows(t, db, countSessions); count != 100 {
		t.Errorf("%d sessions, want the limit of 100", count)
	}
	client := newTestClient(t, server)
	client.get("/")
	if response := client.post("/auth", url.Values{"username": {"nobody"}, "password": {"wrong-password-1"}}); response.location != "/login" {
		t.Errorf("refused sign-in over the limit = %d to %q", response.status, response.location)
	}
	client.login(user)
}

func TestDeleteOldSessionsKeepsSignedInUsers(t *testing.T) {
	_, db := startTestApp(t)
	if _, err := db.Exec(`INSERT INTO sessions (uuid, user_id, created_at) VALUES
		('visitor-new', 0, NOW() - INTERVAL '12 hours'), ('visitor-old', 0, NOW() - INTERVAL '3 days'),
		('user-kept', 7, NOW() - INTERVAL '20 days'), ('user-expired', 7, NOW() - INTERVAL '40 days')`); err != nil {
		t.Fatal(err)
	}
	if err := util.DeleteOldSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	left := []string{}
	if err := db.Select(&left, `SELECT uuid FROM sessions ORDER BY uuid`); err != nil {
		t.Fatal(err)
	}
	if strings.Join(left, " ") != "user-kept visitor-new" {
		t.Errorf("sessions left = %v", left)
	}
}

// A reset link is usually opened in a browser without a session.
func TestHTTPPasswordResetWithoutSession(t *testing.T) {
	server, db := startTestApp(t)
	user := createTestUser(t, db, "resetter")
	token, tokenHash, err := util.NewPasswordResetToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO passwordresets (email, token) VALUES ($1, $2)`, user.username+"@example.com", tokenHash); err != nil {
		t.Fatal(err)
	}
	client := newTestClient(t, server)
	if page := client.get("/resetpassword?t=" + token); page.status != http.StatusOK || countRows(t, db, countSessions) != 0 {
		t.Fatalf("reset page = %d, want 200 without a session", page.status)
	}
	const newPassword = "a-new-password-1"
	if response := client.post("/changepassword", url.Values{"_token": {token}, "password": {newPassword}, "repeatpassword": {newPassword}}); response.location != "/login" {
		t.Fatalf("reset = %d to %q, want a redirect to /login", response.status, response.location)
	}
	if page := client.get("/login"); !strings.Contains(page.body, "Saved") {
		t.Error("the confirmation message is missing")
	}
	if response := client.post("/auth", url.Values{"username": {user.username}, "password": {newPassword}}); response.location != "/posts" {
		t.Fatalf("sign-in with the new password = %d to %q", response.status, response.location)
	}
}
