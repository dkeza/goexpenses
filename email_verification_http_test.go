package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"goexpenses/routes"
	"goexpenses/util"
)

// TestHTTPConfirmingEmailNeedsRegistrationPassword registers with someone
// else's address: its owner, who has the link but not the password, cannot
// activate the account.
func TestHTTPConfirmingEmailNeedsRegistrationPassword(t *testing.T) {
	server, db := startTestApp(t)
	user := createTestUser(t, db, "squatter")
	token, tokenHash, err := util.NewPasswordResetToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET email_verified = false, verification_token = $1, verification_sent_at = NOW() WHERE id = $2`, tokenHash, user.id); err != nil {
		t.Fatal(err)
	}
	verified := `SELECT COUNT(*) FROM users WHERE id = $1 AND email_verified`

	client := newTestClient(t, server)
	page := client.get("/verify-email?t=" + token)
	if page.status != http.StatusOK || !strings.Contains(page.body, `name="password"`) {
		t.Fatalf("confirmation page = %d, want a password field", page.status)
	}
	for _, password := range []string{"", "owner-of-address-1"} {
		refused := client.post("/verify-email", url.Values{"t": {token}, "password": {password}})
		if refused.status != http.StatusUnprocessableEntity || !strings.Contains(refused.body, "Invalid password!") || !strings.Contains(refused.body, token) {
			t.Fatalf("password %q = %d, want the form again with an error", password, refused.status)
		}
		if countRows(t, db, verified, user.id) != 0 {
			t.Fatalf("password %q activated the account", password)
		}
	}
	confirmed := client.post("/verify-email", url.Values{"t": {token}, "password": {integrationPassword}})
	if confirmed.status != http.StatusSeeOther || confirmed.location != "/login" || countRows(t, db, verified, user.id) != 1 {
		t.Fatalf("right password = %d to %q", confirmed.status, confirmed.location)
	}
	client.login(user)
}

func TestDeleteUnverifiedUsers(t *testing.T) {
	_, db := startTestApp(t)
	setUp := func(username, change string) testUser {
		user := createTestUser(t, db, username)
		if _, err := db.Exec(`UPDATE users SET `+change+` WHERE id = $1`, user.id); err != nil {
			t.Fatal(err)
		}
		return user
	}
	const old = `created_at = NOW() - INTERVAL '3 days'`
	expired := setUp("expired", `email_verified = false, verification_sent_at = NOW(), `+old)
	withRecords := setUp("with-records", `email_verified = false, `+old)
	createTestRecords(t, db, withRecords, "kept")
	kept := []testUser{
		withRecords,
		setUp("recent", `email_verified = false`),
		setUp("verified", old),
		setUp("blocked", `email_verified = false, blocked_at = NOW(), `+old),
	}
	if _, err := db.Exec(`INSERT INTO admin_events (kind, status, user_id, subject, detail) VALUES ('email', 'smtp_accepted', $1, 'expired@example.com', 'email_verification')`, expired.id); err != nil {
		t.Fatal(err)
	}

	// The second run has nothing left to delete.
	for range 2 {
		if err := routes.DeleteUnverifiedUsers(context.Background()); err != nil {
			t.Fatalf("DeleteUnverifiedUsers: %v", err)
		}
	}

	if countRows(t, db, `SELECT COUNT(*) FROM users WHERE id = $1`, expired.id) != 0 ||
		countRows(t, db, `SELECT COUNT(*) FROM accounts WHERE id = $1`, expired.accountID) != 0 {
		t.Error("the expired registration or its account was kept")
	}
	for _, user := range kept {
		if countRows(t, db, `SELECT COUNT(*) FROM users u JOIN accountsusers au ON au.users_id = u.id JOIN accounts a ON a.id = au.accounts_id WHERE u.id = $1`, user.id) != 1 {
			t.Errorf("user %q or their account was deleted", user.username)
		}
	}
	if countRows(t, db, `SELECT COUNT(*) FROM admin_events WHERE subject LIKE 'expired@%'`) != 0 {
		t.Error("the deleted address is still in the events")
	}
	if countRows(t, db, `SELECT COUNT(*) FROM admin_events WHERE kind = 'unverified_cleanup' AND status = 'success' AND item_count = 1`) != 1 {
		t.Error("the deletion was not recorded once")
	}
	// The address and user name are free again.
	createTestUser(t, db, "expired")
}
