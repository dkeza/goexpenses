package routes

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goexpenses/database"
	"goexpenses/util"

	"github.com/labstack/echo/v4"
)

const adminPageSize = 50

type adminUser struct {
	ID            int        `db:"id"`
	Name          string     `db:"name"`
	Username      string     `db:"username"`
	Email         string     `db:"email"`
	CreatedAt     time.Time  `db:"created_at"`
	EmailVerified bool       `db:"email_verified"`
	IsAdmin       bool       `db:"is_admin"`
	BlockedAt     *time.Time `db:"blocked_at"`
	BlockedReason *string    `db:"blocked_reason"`
	TOTPEnabled   bool       `db:"totp_enabled"`
}

type adminEventRow struct {
	ID          int64     `db:"id"`
	Kind        string    `db:"kind"`
	Status      string    `db:"status"`
	UserID      *int      `db:"user_id"`
	UserExists  bool      `db:"user_exists"`
	ActorUserID *int      `db:"actor_user_id"`
	Subject     string    `db:"subject"`
	Detail      string    `db:"detail"`
	ItemCount   *int      `db:"item_count"`
	CreatedAt   time.Time `db:"created_at"`
}

type adminUserCounts struct {
	Accounts        int `db:"accounts"`
	DeletedAccounts int `db:"deleted_accounts"`
	Posts           int `db:"posts"`
	DeletedPosts    int `db:"deleted_posts"`
	Expenses        int `db:"expenses"`
	DeletedExpenses int `db:"deleted_expenses"`
	Incomes         int `db:"incomes"`
	DeletedIncomes  int `db:"deleted_incomes"`
}

type adminPage struct {
	*util.Data
	Users        []adminUser
	Events       []adminEventRow
	Alerts       []adminEventRow
	SelectedUser adminUser
	UserCounts   adminUserCounts
	Query        string
	Status       string
	Kind         string
	EventStatus  string
	UserFilter   string
	FromDate     string
	ToDate       string
	Page         int
	HasNext      bool
	TotalUsers   int
	NewUsers     int
	BlockedUsers int
	PendingUsers int
	Deleted      bool
}

func adminOnly(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		data := c.Get("data").(*util.Data)
		if data.User.Id == 0 {
			return c.Redirect(http.StatusSeeOther, "/login?next=/admin")
		}
		if !data.User.IsAdmin {
			return echo.NewHTTPError(http.StatusForbidden, "admin access required")
		}
		return next(c)
	}
}

func adminPageNumber(c echo.Context) int {
	page, err := strconv.Atoi(c.QueryParam("page"))
	if err != nil || page < 1 || page > 100000 {
		return 1
	}
	return page
}

func adminDashboard(c echo.Context) error {
	data := c.Get("data").(*util.Data)
	data.Active = "admin"
	page := adminPageNumber(c)
	query := strings.TrimSpace(c.QueryParam("q"))
	if runes := []rune(query); len(runes) > 100 {
		query = string(runes[:100])
	}
	status := c.QueryParam("status")
	if status != "blocked" && status != "pending" && status != "active" {
		status = "all"
	}
	view := adminPage{Data: data, Query: query, Status: status, Page: page, Deleted: c.QueryParam("deleted") == "1"}
	if err := database.Db.Get(&view.TotalUsers, `SELECT COUNT(*) FROM users`); err != nil {
		return databaseReadError(c, "count users", err)
	}
	if err := database.Db.Get(&view.NewUsers, `SELECT COUNT(*) FROM users WHERE created_at >= NOW() - INTERVAL '7 days'`); err != nil {
		return databaseReadError(c, "count new users", err)
	}
	if err := database.Db.Get(&view.BlockedUsers, `SELECT COUNT(*) FROM users WHERE blocked_at IS NOT NULL`); err != nil {
		return databaseReadError(c, "count blocked users", err)
	}
	if err := database.Db.Get(&view.PendingUsers, `SELECT COUNT(*) FROM users WHERE email_verified = false`); err != nil {
		return databaseReadError(c, "count pending users", err)
	}
	if err := database.Db.Select(&view.Alerts, `
		SELECT id, kind, status, user_id, actor_user_id, subject, detail, item_count, created_at
		FROM admin_events WHERE status NOT IN ('success', 'smtp_accepted')
		ORDER BY created_at DESC, id DESC LIMIT 5`); err != nil {
		return databaseReadError(c, "list recent problems", err)
	}
	statusCondition := ""
	switch status {
	case "blocked":
		statusCondition = "AND blocked_at IS NOT NULL"
	case "pending":
		statusCondition = "AND email_verified = false AND blocked_at IS NULL"
	case "active":
		statusCondition = "AND email_verified = true AND blocked_at IS NULL"
	}
	// statusCondition is selected only from the fixed cases above.
	err := database.Db.Select(&view.Users, `
		SELECT id, name, username, email, created_at, email_verified, is_admin, blocked_at, blocked_reason
		FROM users WHERE ($1 = '' OR strpos(lower(username), lower($1)) > 0 OR strpos(lower(email), lower($1)) > 0)
		`+statusCondition+` ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`,
		query, adminPageSize+1, (page-1)*adminPageSize)
	if err != nil {
		return databaseReadError(c, "list users", err)
	}
	view.HasNext = len(view.Users) > adminPageSize
	if view.HasNext {
		view.Users = view.Users[:adminPageSize]
	}
	return c.Render(http.StatusOK, "admin", view)
}

func adminUserDetails(c echo.Context) error {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id < 1 {
		return echo.NewHTTPError(http.StatusNotFound, "user not found")
	}
	view := adminPage{Data: c.Get("data").(*util.Data)}
	view.Active = "admin"
	err = database.Db.Get(&view.SelectedUser, `
		SELECT id, name, username, email, created_at, email_verified, is_admin, blocked_at, blocked_reason,
			totp_enabled_at IS NOT NULL AS totp_enabled
		FROM users WHERE id = $1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return echo.NewHTTPError(http.StatusNotFound, "user not found")
	}
	if err != nil {
		return databaseReadError(c, "load admin user", err)
	}
	view.UserCounts, err = loadAdminUserCounts(id)
	if err != nil {
		return databaseReadError(c, "count user account data", err)
	}
	if err := database.Db.Select(&view.Events, `
		SELECT id, kind, status, user_id, actor_user_id, subject, detail, item_count, created_at,
		EXISTS (SELECT 1 FROM users WHERE users.id = admin_events.user_id) AS user_exists
		FROM admin_events WHERE user_id = $1 ORDER BY created_at DESC, id DESC LIMIT 50`, id); err != nil {
		return databaseReadError(c, "load user events", err)
	}
	return c.Render(http.StatusOK, "admin-user", view)
}

func loadAdminUserCounts(id int) (adminUserCounts, error) {
	counts := adminUserCounts{}
	err := database.Db.Get(&counts, `
		WITH user_accounts AS (
			SELECT a.id,
				NOT EXISTS (SELECT 1 FROM accountsusers other WHERE other.accounts_id = a.id AND other.users_id <> $1)
				AND NOT EXISTS (SELECT 1 FROM users other WHERE other.default_accounts_id = a.id AND other.id <> $1) AS exclusive
			FROM accounts a
			WHERE EXISTS (SELECT 1 FROM accountsusers au WHERE au.accounts_id = a.id AND au.users_id = $1)
				OR EXISTS (SELECT 1 FROM users u WHERE u.id = $1 AND u.default_accounts_id = a.id)
		),
		account_counts AS (
			SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE exclusive) AS removed FROM user_accounts
		),
		post_counts AS (
			SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE ua.exclusive) AS removed
			FROM posts p JOIN user_accounts ua ON ua.id = p.accounts_id
		),
		expense_counts AS (
			SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE ua.exclusive) AS removed
			FROM expenses e JOIN user_accounts ua ON ua.id = e.accounts_id
		),
		income_counts AS (
			SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE ua.exclusive) AS removed
			FROM incomes i JOIN user_accounts ua ON ua.id = i.accounts_id
		)
		SELECT a.total AS accounts, a.removed AS deleted_accounts,
			p.total AS posts, p.removed AS deleted_posts,
			e.total AS expenses, e.removed AS deleted_expenses,
			i.total AS incomes, i.removed AS deleted_incomes
		FROM account_counts a CROSS JOIN post_counts p CROSS JOIN expense_counts e CROSS JOIN income_counts i`, id)
	return counts, err
}

func adminEvents(c echo.Context) error {
	view := adminPage{Data: c.Get("data").(*util.Data), Page: adminPageNumber(c)}
	view.Active = "admin"
	view.Kind = c.QueryParam("kind")
	switch view.Kind {
	case "exchange_rate", "session_cleanup", "unverified_cleanup", "email", "auth_login", "auth_logout", "user_block", "user_unblock", "user_delete",
		"auth_2fa_failed", "auth_2fa_recovery_used", "auth_2fa_key_error", "2fa_enabled", "2fa_disabled", "2fa_recovery_regenerated", "admin_2fa_reset":
	default:
		view.Kind = ""
	}
	view.EventStatus = c.QueryParam("status")
	switch view.EventStatus {
	case "success", "failed", "smtp_accepted", "smtp_unconfirmed", "smtp_pending":
	default:
		view.EventStatus = ""
	}
	var userID *int
	if value := c.QueryParam("user_id"); value != "" {
		id, err := strconv.Atoi(value)
		if err != nil || id < 1 {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid user ID")
		}
		userID = &id
		view.UserFilter = value
	}
	location, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "could not load time zone").SetInternal(err)
	}
	parseDate := func(value string) (*time.Time, error) {
		if value == "" {
			return nil, nil
		}
		date, err := time.ParseInLocation("2006-01-02", value, location)
		if err != nil || date.Format("2006-01-02") != value {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "invalid date")
		}
		utc := date.UTC()
		return &utc, nil
	}
	view.FromDate, view.ToDate = c.QueryParam("from"), c.QueryParam("to")
	from, err := parseDate(view.FromDate)
	if err != nil {
		return err
	}
	to, err := parseDate(view.ToDate)
	if err != nil {
		return err
	}
	if to != nil {
		end, _ := time.ParseInLocation("2006-01-02", view.ToDate, location)
		nextDay := end.AddDate(0, 0, 1).UTC()
		to = &nextDay
	}
	if err := database.Db.Select(&view.Events, `
		SELECT id, kind, status, user_id, actor_user_id, subject, detail, item_count, created_at,
		EXISTS (SELECT 1 FROM users WHERE users.id = admin_events.user_id) AS user_exists
		FROM admin_events WHERE ($1 = '' OR kind = $1)
		AND ($2 = '' OR status = $2)
		AND ($3::integer IS NULL OR user_id = $3)
		AND ($4::timestamptz IS NULL OR created_at >= $4)
		AND ($5::timestamptz IS NULL OR created_at < $5)
		ORDER BY created_at DESC, id DESC LIMIT $6 OFFSET $7`,
		view.Kind, view.EventStatus, userID, from, to, adminPageSize+1, (view.Page-1)*adminPageSize); err != nil {
		return databaseReadError(c, "list admin events", err)
	}
	view.HasNext = len(view.Events) > adminPageSize
	if view.HasNext {
		view.Events = view.Events[:adminPageSize]
	}
	return c.Render(http.StatusOK, "admin-events", view)
}

func changeUserBlock(c echo.Context, block bool) error {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id < 1 {
		return echo.NewHTTPError(http.StatusNotFound, "user not found")
	}
	actorID := c.Get("data").(*util.Data).User.Id
	if id == actorID {
		return echo.NewHTTPError(http.StatusForbidden, "cannot block your own account")
	}
	reason := strings.TrimSpace(c.FormValue("reason"))
	if block && (reason == "" || len([]rune(reason)) > 500) {
		return echo.NewHTTPError(http.StatusBadRequest, "a reason up to 500 characters is required")
	}
	tx, err := database.Db.Beginx()
	if err != nil {
		return databaseWriteError(c, "begin user block", err)
	}
	defer tx.Rollback()
	user := adminUser{}
	if err := tx.Get(&user, `SELECT id, username, is_admin, blocked_at FROM users WHERE id = $1 FOR UPDATE`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return echo.NewHTTPError(http.StatusNotFound, "user not found")
		}
		return databaseReadError(c, "load user to block", err)
	}
	if user.IsAdmin {
		return echo.NewHTTPError(http.StatusForbidden, "admin accounts cannot be blocked here")
	}
	status := "success"
	kind := "user_unblock"
	if block {
		kind = "user_block"
		if user.BlockedAt != nil {
			return echo.NewHTTPError(http.StatusConflict, "user is already blocked")
		}
		if _, err := tx.Exec(`UPDATE users SET blocked_at = NOW(), blocked_reason = $1 WHERE id = $2`, reason, id); err != nil {
			return databaseWriteError(c, "block user", err)
		}
		if _, err := tx.Exec(deleteUserSessionsQuery, id); err != nil {
			return databaseWriteError(c, "revoke user sessions", err)
		}
	} else {
		if user.BlockedAt == nil {
			return echo.NewHTTPError(http.StatusConflict, "user is not blocked")
		}
		if _, err := tx.Exec(`UPDATE users SET blocked_at = NULL, blocked_reason = NULL WHERE id = $1`, id); err != nil {
			return databaseWriteError(c, "unblock user", err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO admin_events (kind, status, user_id, actor_user_id, subject, detail)
		VALUES ($1, $2, $3, $4, $5, $6)`, kind, status, id, actorID, user.Username, reason); err != nil {
		return databaseWriteError(c, "record user block", err)
	}
	if err := tx.Commit(); err != nil {
		return databaseWriteError(c, "commit user block", err)
	}
	return c.Redirect(http.StatusSeeOther, "/admin/users/"+strconv.Itoa(id))
}

func deleteUser(c echo.Context) error {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id < 1 {
		return echo.NewHTTPError(http.StatusNotFound, "user not found")
	}
	actorID := c.Get("data").(*util.Data).User.Id
	if id == actorID {
		return echo.NewHTTPError(http.StatusForbidden, "cannot delete your own account")
	}
	tx, err := database.Db.Beginx()
	if err != nil {
		return databaseWriteError(c, "begin user deletion", err)
	}
	defer tx.Rollback()
	var user struct {
		Username string `db:"username"`
		Email    string `db:"email"`
		IsAdmin  bool   `db:"is_admin"`
	}
	if err := tx.Get(&user, `SELECT username, email, is_admin FROM users WHERE id = $1 FOR UPDATE`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return echo.NewHTTPError(http.StatusNotFound, "user not found")
		}
		return databaseReadError(c, "load user to delete", err)
	}
	if user.IsAdmin {
		return echo.NewHTTPError(http.StatusForbidden, "admin accounts cannot be deleted here")
	}
	if c.FormValue("confirm_username") != user.Username {
		return echo.NewHTTPError(http.StatusBadRequest, "user name confirmation does not match")
	}

	// Lock account rows so a new membership or default account reference cannot
	// appear while deciding which accounts belong only to this user.
	accountIDs := []int{}
	if err := tx.Select(&accountIDs, `SELECT id FROM accounts WHERE id IN (
		SELECT accounts_id FROM accountsusers WHERE users_id = $1
		UNION SELECT default_accounts_id FROM users WHERE id = $1
	) ORDER BY id FOR UPDATE`, id); err != nil {
		return databaseReadError(c, "load user accounts to delete", err)
	}
	if _, err := tx.Exec(deleteUserSessionsQuery, id); err != nil {
		return databaseWriteError(c, "revoke deleted user sessions", err)
	}
	if _, err := tx.Exec(`DELETE FROM passwordresets WHERE lower(btrim(email)) = lower(btrim($1))`, user.Email); err != nil {
		return databaseWriteError(c, "delete password reset tokens", err)
	}
	if _, err := tx.Exec(`DELETE FROM accountsusers WHERE users_id = $1`, id); err != nil {
		return databaseWriteError(c, "remove user account memberships", err)
	}
	if err := executeExactlyOne(tx, `DELETE FROM users WHERE id = $1`, id); err != nil {
		return databaseWriteError(c, "delete user", err)
	}

	deletedAccounts := 0
	for _, accountID := range accountIDs {
		var exclusive bool
		if err := tx.Get(&exclusive, `SELECT NOT EXISTS (SELECT 1 FROM accountsusers WHERE accounts_id = $1)
			AND NOT EXISTS (SELECT 1 FROM users WHERE default_accounts_id = $1)`, accountID); err != nil {
			return databaseReadError(c, "check account membership", err)
		}
		if !exclusive {
			// A shared account whose only owner was deleted passes to its
			// longest-standing member, so someone can still manage it.
			if _, err := tx.Exec(`UPDATE accountsusers SET role = 'owner'
				WHERE id = (SELECT id FROM accountsusers WHERE accounts_id = $1 ORDER BY created_at, id LIMIT 1)
				  AND NOT EXISTS (SELECT 1 FROM accountsusers WHERE accounts_id = $1 AND role = 'owner')`, accountID); err != nil {
				return databaseWriteError(c, "keep an owner on shared account", err)
			}
			continue
		}
		for _, table := range []string{"posts", "expenses", "incomes"} {
			// Table names are fixed here; the account ID remains a query parameter.
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE accounts_id = $1`, accountID); err != nil {
				return databaseWriteError(c, "delete account data", err)
			}
		}
		if err := executeExactlyOne(tx, `DELETE FROM accounts WHERE id = $1`, accountID); err != nil {
			return databaseWriteError(c, "delete unused account", err)
		}
		deletedAccounts++
	}
	// E-mail events store the recipient address in subject. Keep event metadata
	// for the audit trail, but remove identifying text from the deleted account.
	if _, err := tx.Exec(`UPDATE admin_events SET subject = '', detail = ''
		WHERE user_id = $1 OR (kind = 'email' AND lower(btrim(subject)) = lower(btrim($2)))`, id, user.Email); err != nil {
		return databaseWriteError(c, "anonymize deleted user events", err)
	}
	if _, err := tx.Exec(`INSERT INTO admin_events (kind, status, user_id, actor_user_id, item_count)
		VALUES ('user_delete', 'success', $1, $2, $3)`, id, actorID, deletedAccounts); err != nil {
		return databaseWriteError(c, "record user deletion", err)
	}
	if err := tx.Commit(); err != nil {
		return databaseWriteError(c, "commit user deletion", err)
	}
	return c.Redirect(http.StatusSeeOther, "/admin?deleted=1")
}

func DefineAdminRoutes() {
	E.GET("/admin", adminDashboard, adminOnly)
	E.GET("/admin/users/:id", adminUserDetails, adminOnly)
	E.POST("/admin/users/:id/block", func(c echo.Context) error { return changeUserBlock(c, true) }, adminOnly)
	E.POST("/admin/users/:id/unblock", func(c echo.Context) error { return changeUserBlock(c, false) }, adminOnly)
	E.POST("/admin/users/:id/delete", deleteUser, adminOnly)
	E.POST("/admin/users/:id/2fa/reset", adminResetTwoFactor, adminOnly, rateLimitMiddleware(publicRequestLimiter, twoFactorManageRateLimitRules))
	E.GET("/admin/events", adminEvents, adminOnly)
}
