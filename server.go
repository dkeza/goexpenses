package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"goexpenses/database"
	"goexpenses/midware"
	"goexpenses/migrations"
	"goexpenses/routes"
	"goexpenses/util"
	"goexpenses/version"

	"github.com/labstack/echo/v4"
	_ "github.com/lib/pq"
)

// embeddedFiles contains every read-only file required at runtime.
//
//go:embed templates/*.html static db/*.sql
var embeddedFiles embed.FS

const (
	gracefulShutdownTimeout = 10 * time.Second
	readHeaderTimeout       = 5 * time.Second
	readTimeout             = 15 * time.Second
	writeTimeout            = 30 * time.Second
	idleTimeout             = 2 * time.Minute
)

// configureHTTPServer bounds how long a client may hold a connection so slow
// or idle clients cannot exhaust server resources.
func configureHTTPServer(server *http.Server) {
	server.ReadHeaderTimeout = readHeaderTimeout
	server.ReadTimeout = readTimeout
	server.WriteTimeout = writeTimeout
	server.IdleTimeout = idleTimeout
}

type applicationServer interface {
	Start(address string) error
	Shutdown(context.Context) error
}

type Template struct {
	templates *template.Template
}

func templateFunctions() template.FuncMap {
	belgrade, _ := time.LoadLocation("Europe/Belgrade")
	return template.FuncMap{
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
		"FormatAdminTime": func(dt time.Time) string {
			return dt.In(belgrade).Format("02.01.2006 15:04:05")
		},
		"FormatCurrency": func(c float64) string {
			return fmt.Sprintf("%.2f", c)
		},
		"GetLangText":     util.GetLangText,
		"FormatDateTime":  formatDateTime,
		"FormatDate":      formatDate,
		"FormatVisibleId": formatVisibleID,
		"AppVersion":      version.Label,
		"AssetVersion":    version.AssetTag,
	}
}

// formatDate turns a "2006-01-02..." value into "02.01.2006". Values too
// short to contain a date are returned unchanged instead of failing the page.
func formatDate(dt string) string {
	if len(dt) < 10 {
		return dt
	}
	return dt[8:10] + "." + dt[5:7] + "." + dt[0:4]
}

// formatDateTime turns a "2006-01-02T15:04:05..." value into
// "02.01.2006 15:04:05", or returns the date alone when no time is present.
func formatDateTime(dt string) string {
	if len(dt) < 19 {
		return formatDate(dt)
	}
	return formatDate(dt) + " " + dt[11:19]
}

// formatVisibleID shows the last ten characters of a public ID.
func formatVisibleID(vid string) string {
	if len(vid) <= 10 {
		return vid
	}
	return vid[len(vid)-10:]
}

func parseTemplates() (*template.Template, error) {
	return template.New("").Funcs(templateFunctions()).ParseFS(embeddedFiles, "templates/*.html")
}

func (t *Template) Render(w io.Writer, name string, data interface{}, c echo.Context) error {
	return t.templates.ExecuteTemplate(w, name, data)
}

func initializeApplication() error {
	if err := util.ReadSettings(); err != nil {
		return err
	}

	connectionContext, cancelConnection := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelConnection()
	if err := database.Connect(connectionContext); err != nil {
		return err
	}

	initialSchema, err := embeddedFiles.ReadFile("db/pg_structure.sql")
	if err != nil {
		database.Db.Close()
		return fmt.Errorf("read embedded database schema: %w", err)
	}
	migrationContext, cancelMigrations := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelMigrations()
	if err := migrations.Apply(migrationContext, database.Db, initialSchema, migrations.SchemaVersion); err != nil {
		database.Db.Close()
		return err
	}
	warnIfTOTPKeyUnusable()
	return nil
}

// warnIfTOTPKeyUnusable reports at startup that users with two-factor
// authentication cannot sign in with a code. Sign-in then fails closed: the
// second factor is never skipped, only recovery codes work.
func warnIfTOTPKeyUnusable() {
	keyErr := util.TOTPKeyError()
	if keyErr == nil {
		return
	}
	users := 0
	if err := database.Db.Get(&users, `SELECT COUNT(*) FROM users WHERE totp_enabled_at IS NOT NULL`); err != nil {
		log.Printf("could not count users with two-factor authentication: %v", err)
		return
	}
	if users > 0 {
		log.Printf("WARNING: %v, but %d user(s) have two-factor authentication: they can sign in with recovery codes only", keyErr, users)
	}
}

func serveUntilShutdown(ctx context.Context, server applicationServer, address string) error {
	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- server.Start(address)
	}()

	select {
	case err := <-serverErrors:
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("start HTTP server: %w", err)
	case <-ctx.Done():
		shutdownContext, cancelShutdown := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
		defer cancelShutdown()
		if err := server.Shutdown(shutdownContext); err != nil {
			return fmt.Errorf("shut down HTTP server: %w", err)
		}

		err := <-serverErrors
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("stop HTTP server: %w", err)
	}
}

func runApplication(ctx context.Context) error {
	if err := initializeApplication(); err != nil {
		return err
	}
	defer database.Db.Close()

	stopRateRefreshWorker, err := util.StartExchangeRateRefreshWorker(ctx)
	if err != nil {
		return err
	}
	defer stopRateRefreshWorker()

	jobLocation, err := time.LoadLocation(backgroundJobsTimezone)
	if err != nil {
		return fmt.Errorf("load background job timezone: %w", err)
	}
	jobScheduler := startBackgroundScheduler(ctx, jobLocation, []backgroundJob{
		{name: "delete old sessions", hour: 5, run: util.DeleteOldSessions},
		{name: "delete unverified users", hour: 5, minute: 10, run: routes.DeleteUnverifiedUsers},
		{
			name:        "refresh exchange rates",
			hour:        7,
			run:         util.RefreshExchangeRates,
			retryDelays: []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour},
		},
	})
	defer jobScheduler.Stop()

	e := routes.E

	t := &Template{
		templates: template.Must(parseTemplates()),
	}

	e.Renderer = t
	configureHTTPServer(e.Server)

	midware.SetMiddleware()

	staticFiles, err := fs.Sub(embeddedFiles, "static")
	if err != nil {
		panic(fmt.Errorf("open embedded static files: %w", err))
	}
	registerStaticRoutes(e, staticFiles)

	routes.DefineRoutes()

	e.Logger.Info("goexpenses " + version.Label() + " listening on port " + util.Settings.Port)
	serveErr := serveUntilShutdown(ctx, e, ":"+util.Settings.Port)
	emailContext, cancelEmails := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
	defer cancelEmails()
	if err := routes.WaitForEmails(emailContext); err != nil {
		e.Logger.Warn("shutdown before queued emails were sent")
	}
	if serveErr != nil {
		return serveErr
	}
	if ctx.Err() != nil {
		e.Logger.Info("Shutdown complete")
	}
	return nil
}

func registerStaticRoutes(e *echo.Echo, staticFiles fs.FS) {
	e.StaticFS("/static", staticFiles)
	e.FileFS("/favicon.ico", "favicon.ico", staticFiles)
	e.FileFS("/ads.txt", "ads.txt", staticFiles)
	// The service worker must be served from the root to control every page.
	e.FileFS("/sw.js", "sw.js", staticFiles, withHeader("Cache-Control", "no-cache"))
	e.GET("/manifest.webmanifest", serveManifest)
}

type manifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
}

type webAppManifest struct {
	ID              string         `json:"id"`
	Lang            string         `json:"lang"`
	Name            string         `json:"name"`
	ShortName       string         `json:"short_name"`
	Description     string         `json:"description"`
	StartURL        string         `json:"start_url"`
	Scope           string         `json:"scope"`
	Display         string         `json:"display"`
	Orientation     string         `json:"orientation"`
	BackgroundColor string         `json:"background_color"`
	ThemeColor      string         `json:"theme_color"`
	Icons           []manifestIcon `json:"icons"`
}

// manifestLanguages maps the app's language codes to BCP 47 tags.
var manifestLanguages = map[string]string{"EN": "en", "DE": "de", "RS": "sr-Latn", "SR": "sr-Cyrl"}

// serveManifest names the installed app in the language chosen when it was
// installed; the header links the manifest with the page's language. The id
// stays the same, so a later language change renames the same installed app.
func serveManifest(c echo.Context) error {
	lang := c.QueryParam("lang")
	if _, ok := manifestLanguages[lang]; !ok {
		lang = "EN"
	}
	c.Response().Header().Set("Cache-Control", "no-cache")
	c.Response().Header().Set(echo.HeaderContentType, "application/manifest+json")
	return json.NewEncoder(c.Response()).Encode(webAppManifest{
		ID:              "/",
		Lang:            manifestLanguages[lang],
		Name:            util.GetLangText("Expenses App", lang),
		ShortName:       util.GetLangText("Expenses", lang),
		Description:     util.GetLangText("Track Your incomes and expenses.", lang),
		StartURL:        "/",
		Scope:           "/",
		Display:         "standalone",
		Orientation:     "portrait",
		BackgroundColor: "#f5f7fb",
		ThemeColor:      "#ffffff",
		Icons: []manifestIcon{
			{Src: "/static/icons/icon-192.png", Sizes: "192x192", Type: "image/png", Purpose: "any"},
			{Src: "/static/icons/icon-512.png", Sizes: "512x512", Type: "image/png", Purpose: "any"},
			{Src: "/static/icons/icon-maskable-512.png", Sizes: "512x512", Type: "image/png", Purpose: "maskable"},
		},
	})
}

// withHeader sets a response header before the route handler runs.
func withHeader(name, value string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Response().Header().Set(name, value)
			return next(c)
		}
	}
}

func main() {
	fmt.Println("Starting...")
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := runApplication(ctx)
	stopSignals()
	if err != nil {
		log.Fatalf("application stopped: %v", err)
	}
}
