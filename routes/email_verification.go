package routes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"goexpenses/database"
	"goexpenses/util"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

const (
	verificationTokenDuration   = 24 * time.Hour
	verificationResendInterval  = 15 * time.Minute
	verificationResponseMessage = "If the E-Mail address is awaiting verification, a confirmation link has been sent."
)

func newVerificationToken() (string, string, error) {
	return util.NewPasswordResetToken()
}

func hashVerificationToken(token string) (string, error) {
	return util.HashPasswordResetToken(token)
}

func verificationTokenValid(token string, now time.Time) (bool, error) {
	hash, err := hashVerificationToken(token)
	if err != nil {
		return false, nil
	}
	var exists bool
	err = database.Db.Get(&exists, `SELECT EXISTS (
		SELECT 1 FROM users WHERE verification_token = $1 AND email_verified = false AND verification_sent_at >= $2
	)`, hash, now.Add(-verificationTokenDuration))
	return exists, err
}

// confirmEmail activates a registration. The link proves access to the
// mailbox, but anyone can register with someone else's address, so the
// password chosen at registration is needed as well. Otherwise the owner of
// the address could activate an account that another person signs in to. A
// wrong password returns errInvalidCredentials and leaves the link valid.
func confirmEmail(token, password string, now time.Time) (bool, error) {
	hash, err := hashVerificationToken(token)
	if err != nil {
		return false, nil
	}
	storedPassword := ""
	err = database.Db.Get(&storedPassword, `SELECT password FROM users
		WHERE verification_token = $1 AND email_verified = false AND verification_sent_at >= $2`,
		hash, now.Add(-verificationTokenDuration))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if valid, _ := util.VerifyPassword(storedPassword, password); !valid {
		return false, errInvalidCredentials
	}
	result, err := database.Db.Exec(`UPDATE users
		SET email_verified = true, verification_token = NULL, verification_sent_at = NULL
		WHERE verification_token = $1 AND email_verified = false AND verification_sent_at >= $2`,
		hash, now.Add(-verificationTokenDuration))
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func requestVerification(email string, now time.Time) (recipient, token string, created bool, err error) {
	email = strings.ToLower(strings.TrimSpace(email))
	address, parseErr := mail.ParseAddress(email)
	if len(email) > registrationEmailMaxLength || parseErr != nil || address.Address != email {
		return "", "", false, nil
	}
	tx, err := database.Db.Beginx()
	if err != nil {
		return "", "", false, err
	}
	defer tx.Rollback()
	var user struct {
		ID     int          `db:"id"`
		Email  string       `db:"email"`
		SentAt sql.NullTime `db:"verification_sent_at"`
	}
	err = tx.Get(&user, `SELECT id, email, verification_sent_at FROM users
		WHERE lower(btrim(email)) = $1 AND email_verified = false FOR UPDATE`, email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if user.SentAt.Valid && now.Before(user.SentAt.Time.Add(verificationResendInterval)) {
		return "", "", false, nil
	}
	token, hash, err := newVerificationToken()
	if err != nil {
		return "", "", false, err
	}
	if _, err = tx.Exec(`UPDATE users SET verification_token = $1, verification_sent_at = $2 WHERE id = $3`, hash, now, user.ID); err != nil {
		return "", "", false, err
	}
	if err = tx.Commit(); err != nil {
		return "", "", false, err
	}
	return user.Email, token, true, nil
}

func sendVerificationEmail(recipient, token, lang string) {
	link := strings.TrimRight(util.Settings.Host, "/") + "/verify-email?t=" + url.QueryEscape(token)
	queueTrackedEmail("email_verification", emailMessage{
		Recipient: recipient,
		Subject:   "Goexpenses " + util.GetLangText("Confirm your E-Mail", lang),
		HTMLBody:  util.GetLangText("Click this link to confirm your E-Mail:", lang) + ` <a href="` + html.EscapeString(link) + `">` + util.GetLangText("Confirm E-Mail", lang) + `</a><br><br>` + util.GetLangText("If you did not register, ignore this e-mail.", lang),
	})
}

// DeleteUnverifiedUsers removes registrations that were not confirmed within
// 48 hours, so nobody can hold on to a user name or someone else's address.
// The age counts from the registration: requesting a new link does not extend
// it. Blocked users stay blocked. A user with any records or in a shared account
// is left alone: registering creates neither, and a shared account could lose
// its only owner.
func DeleteUnverifiedUsers(ctx context.Context) error {
	deleted := 0
	err := runTransaction(database.Db, func(tx *sqlx.Tx) error {
		userIDs := []int64{}
		if err := tx.SelectContext(ctx, &userIDs, `SELECT u.id FROM users u
			WHERE u.email_verified = false AND u.blocked_at IS NULL AND u.is_admin = false
			  AND u.created_at < NOW() - INTERVAL '48 hours'
			  AND NOT EXISTS (
				SELECT 1 FROM accountsusers au
				JOIN accountsusers other ON other.accounts_id = au.accounts_id AND other.users_id <> au.users_id
				WHERE au.users_id = u.id)
			  AND NOT EXISTS (
				SELECT 1 FROM accountsusers au WHERE au.users_id = u.id AND (
					EXISTS (SELECT 1 FROM posts WHERE accounts_id = au.accounts_id)
					OR EXISTS (SELECT 1 FROM expenses WHERE accounts_id = au.accounts_id)
					OR EXISTS (SELECT 1 FROM incomes WHERE accounts_id = au.accounts_id)))
			ORDER BY u.id FOR UPDATE OF u`); err != nil {
			return err
		}
		if len(userIDs) == 0 {
			return nil
		}
		users := pq.Array(userIDs)
		accountIDs := []int64{}
		if err := tx.SelectContext(ctx, &accountIDs, `SELECT id FROM accounts WHERE id IN (
			SELECT accounts_id FROM accountsusers WHERE users_id = ANY($1)
			UNION SELECT default_accounts_id FROM users WHERE id = ANY($1)
		) ORDER BY id FOR UPDATE`, users); err != nil {
			return err
		}
		// Like deleting a user as an administrator, this keeps the events but
		// removes the address from them.
		for _, query := range []string{
			`UPDATE admin_events SET subject = '', detail = '' WHERE user_id = ANY($1)
				OR (kind = 'email' AND lower(btrim(subject)) IN (SELECT lower(btrim(email)) FROM users WHERE id = ANY($1)))`,
			`DELETE FROM accountsusers WHERE users_id = ANY($1)`,
			`DELETE FROM users WHERE id = ANY($1)`,
		} {
			if _, err := tx.ExecContext(ctx, query, users); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM accounts a WHERE a.id = ANY($1)
			AND NOT EXISTS (SELECT 1 FROM accountsusers WHERE accounts_id = a.id)
			AND NOT EXISTS (SELECT 1 FROM users WHERE default_accounts_id = a.id)`, pq.Array(accountIDs)); err != nil {
			return err
		}
		deleted = len(userIDs)
		return nil
	})
	if err != nil {
		_ = util.RecordAdminEvent(ctx, util.AdminEvent{Kind: "unverified_cleanup", Status: "failed", Detail: "Database delete failed"})
		return fmt.Errorf("delete unverified users: %w", err)
	}
	return util.RecordAdminEvent(ctx, util.AdminEvent{Kind: "unverified_cleanup", Status: "success", ItemCount: &deleted})
}
