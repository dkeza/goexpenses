package util

import "time"

type Data struct {
	User   User
	Active string
	// CookieId is the hash of the session token, or "" without a session.
	CookieId string
	// StartSession creates a session for a visitor who has none; it sets
	// CookieId. See EnsureSession.
	StartSession func() error
	Username     string
	Incomesum    string
	Incomesume   string
	Saldo        string
	Saldoe       string
	Expensesum   string
	Expensesume  string
	Lang         string
	Csrf         string
	CSPNonce     string
	Token        string
	LoginNext    string
	// HideThirdPartyScripts keeps analytics and ads off pages whose URL
	// carries a secret token.
	HideThirdPartyScripts bool
	// SaldoNegative marks a balance where expenses exceed incomes.
	SaldoNegative         bool
	Flash                 string
	PostFilter            PostFilterView
	Eur                   float64
	Eurdate               string
	Expenses_id           string
	Last_post_description string
	Message_success       int
	RateLimitRetryAfter   int
	RateLimitBackURL      string
	Date                  string
	Accounts              []Account
	// AccountRole is the user's role on the selected account; CanEdit
	// reports whether that role may change the account's records.
	AccountRole string
	CanEdit     bool
	// PendingInvitations counts open invitations to other accounts.
	PendingInvitations int
	Posts              []Post
	PostHistory        []PostVersion
	Pagination         Pagination
	Expenses           []Expense
	ExpensesAdd        []Expense
	Incomes            []Income
}

// EnsureSession creates a session if the request has none and reports whether
// there is one to store values in. Pages are shown without a session, so that
// visits by bots do not fill the database.
func (data *Data) EnsureSession() (bool, error) {
	if data.CookieId == "" && data.StartSession != nil {
		if err := data.StartSession(); err != nil {
			return false, err
		}
	}
	return data.CookieId != "", nil
}

// PostFilterView is the posts list filter as the filter form and the filter
// summary show it.
type PostFilterView struct {
	From          string // yyyy-mm-dd
	To            string // yyyy-mm-dd
	FromLabel     string // dd.mm.yyyy
	ToLabel       string // dd.mm.yyyy
	Text          string
	Type          string // the form value, such as "expense:<p_id>"
	Kind          string // "", "expense" or "income"
	CategoryLabel string // description of the selected expense or income type
	Active        bool
}

type Pagination struct {
	NextCursor string
	PrevCursor string
	HasNext    bool
	HasPrev    bool
}

// Account
type Account struct {
	Id          int    `db:"id"`
	Description string `db:"description"`
	Deleted     int    `db:"deleted"`
	Fromdate    string `db:"fromdate"`
	Todate      string `db:"todate"`
	Role        string `db:"role"`
}

// Roles of account members. Owners and editors change the account's
// records; viewers only read them.
const (
	RoleOwner  = "owner"
	RoleEditor = "editor"
	RoleViewer = "viewer"
)

// RoleCanEdit reports whether a member with the role may change records.
func RoleCanEdit(role string) bool {
	return role == RoleOwner || role == RoleEditor
}

// Expense
type Expense struct {
	Id                 int     `db:"id"`
	Pid                string  `db:"p_id"`
	Description        string  `db:"description"`
	Amount             float64 `db:"amount"`
	Amounte            float64 `db:"amounte"`
	ExpensesId         int     `db:"expenses_id"`
	ExpensesPid        string  `db:"expenses_pid"`
	ExpenseDescription string  `db:"expensedescription"`
}

// Income
type Income struct {
	Id          int    `db:"id"`
	Pid         string `db:"p_id"`
	Description string `db:"description"`
}

type Post struct {
	Id          int       `db:"id"`
	Pid         string    `db:"p_id"`
	Description string    `db:"description"`
	Expense     string    `db:"expense"`
	Income      string    `db:"income"`
	Date        string    `db:"date"`
	DateTime    time.Time `db:"datetime"`
	DateOnly    string    `db:"dateonly"`
	TimeOnly    string    `db:"timeonly"`
	Timestamp   string    `db:"created_ts"`
	Amount      float64   `db:"amount"`
	Amounte     float64   `db:"amounte"`
	Exchange    float64   `db:"exchange"`
}

// PostVersion is a previous version of a post, kept when the post changed.
type PostVersion struct {
	ChangedAt   time.Time `db:"changed_at"`
	Description string    `db:"description"`
	CreatedAt   time.Time `db:"created_at"`
	Amount      float64   `db:"amount"`
}

type Session struct {
	Id                    int    `db:"id"`
	Uuid                  string `db:"uuid"`
	User_id               int    `db:"user_id"`
	Lang                  string `db:"lang"`
	Message               string `db:"message"`
	Expenses_id           int    `db:"expenses_id"`
	Last_post_description string `db:"last_post_description"`
	Message_success       int    `db:"message_success"`
	CreatedAt             string `db:"created_at"`
}

type Param struct {
	Id    int `db:"id"`
	Build int `db:"build"`
}

type User struct {
	Id                  int    `db:"id"`
	IsAdmin             bool   `db:"is_admin"`
	Name                string `db:"name"`
	Username            string `db:"username"`
	Email               string `db:"email"`
	Password            string `db:"password"`
	Default_accounts_id int    `db:"default_accounts_id"`
	Lang                string `db:"lang"`
}

type PasswordReset struct {
	Id        int    `db:"id"`
	Email     string `db:"email"`
	Token     string `db:"token"`
	Done      int    `db:"done"`
	CreatedAt string `db:"created_at"`
}

type Currency struct {
	Id   int     `db:"id"`
	Code string  `db:"code"`
	Rate float64 `db:"rate"`
	Date string  `db:"date"`
}
