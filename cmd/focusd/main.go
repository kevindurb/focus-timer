package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/kevindurb/focus-timer/internal/auth"
	"github.com/kevindurb/focus-timer/internal/config"
	"github.com/kevindurb/focus-timer/internal/httpapi"
	"github.com/kevindurb/focus-timer/internal/push"
	"github.com/kevindurb/focus-timer/internal/sessions"
	"github.com/kevindurb/focus-timer/internal/store"
	"github.com/kevindurb/focus-timer/internal/todoist"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	redactor := &httpapi.Redactor{}
	logger := httpapi.NewLogger(os.Stdout, redactor)

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		logger.Error("configuration error", "error", err)
		os.Exit(1)
	}
	registerSecrets(redactor, cfg)

	if err := run(cfg, logger); err != nil {
		logger.Error("startup failed", "error", err)
		os.Exit(1)
	}
}

func registerSecrets(r *httpapi.Redactor, cfg *config.Config) {
	r.Add(cfg.OIDCClientSecret)
	r.Add(string(cfg.SessionSecret))
	r.Add(base64.StdEncoding.EncodeToString(cfg.TokenEncryptionKey))
	r.Add(cfg.TodoistClientSecret)
	r.Add(cfg.VAPIDPrivateKey)
}

func run(cfg *config.Config, logger *slog.Logger) error {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "focus.db"), cfg.TokenEncryptionKey)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = st.Close() }()
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelStartup()

	authSvc, err := auth.New(startupCtx, auth.Config{
		Issuer:        cfg.OIDCIssuer,
		ClientID:      cfg.OIDCClientID,
		ClientSecret:  cfg.OIDCClientSecret,
		RedirectURL:   cfg.OIDCRedirectURL,
		AllowedGroup:  cfg.OIDCAllowedGroup,
		AllowedEmails: cfg.OIDCAllowedEmails,
		SessionSecret: cfg.SessionSecret,
		PublicURL:     cfg.PublicURL,
	}, st)
	if err != nil {
		return err
	}

	pushSvc, err := push.New(push.Config{
		PublicKey:  cfg.VAPIDPublicKey,
		PrivateKey: cfg.VAPIDPrivateKey,
		Subject:    cfg.VAPIDSubject,
	}, st, push.WithLogger(logger))
	if err != nil {
		return err
	}

	todoSvc := todoist.New(todoist.Config{
		ClientID:     cfg.TodoistClientID,
		ClientSecret: cfg.TodoistClientSecret,
		RedirectURL:  cfg.TodoistRedirectURL,
		Filter:       cfg.TodoistFilter,
	}, st, todoist.WithLogger(logger))

	// Background side effects outlive the sweeper tick but not shutdown.
	var sideEffects sync.WaitGroup
	kickWriteback := make(chan struct{}, 1)

	sessSvc := sessions.New(st, sessions.Config{
		DefaultDuration: cfg.DefaultDuration,
		MinDuration:     cfg.MinDuration,
		MaxDuration:     cfg.MaxDuration,
		Location:        cfg.Location,
	}, sessions.WithLogger(logger), sessions.WithCompletionHook(func(_ context.Context, sess store.Session) {
		notify := push.Notification{
			Title: "Focus complete",
			Body:  notificationBody(sess),
			URL:   "/",
		}
		sideEffects.Add(1)
		go func() {
			defer sideEffects.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := pushSvc.SendToUser(ctx, sess.UserID, notify); err != nil {
				logger.Warn("push delivery failed", "session_id", sess.ID, "error", err)
			}
		}()
		select {
		case kickWriteback <- struct{}{}:
		default:
		}
	}))

	apiSrv := httpapi.New(httpapi.Deps{
		Config:   cfg,
		Store:    st,
		Auth:     authSvc,
		Sessions: sessSvc,
		Todoist:  todoSvc,
		Push:     pushSvc,
		Logger:   logger,
		Version:  version,
	})
	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	appCtx, stopApp := context.WithCancel(context.Background())
	defer stopApp()

	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		sessSvc.RunSweeper(appCtx, 2*time.Second)
	}()
	workers.Add(1)
	go func() {
		defer workers.Done()
		todoSvc.RunWritebackWorker(appCtx, 5*time.Second, kickWriteback)
	}()

	serveErr := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.ListenAddr, "data_dir", cfg.DataDir, "tz", cfg.TZ, "version", version)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	select {
	case err := <-serveErr:
		if err != nil {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	case <-signalCtx.Done():
	}

	logger.Info("shutting down")

	// Stop producing work and release live streams before waiting on HTTP.
	stopApp()
	sessSvc.Hub().Shutdown()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	shutdownErr := httpServer.Shutdown(shutdownCtx)

	workers.Wait()
	sideEffects.Wait()

	if err := st.Close(); err != nil && shutdownErr == nil {
		shutdownErr = err
	}
	if shutdownErr != nil {
		return fmt.Errorf("shutdown: %w", shutdownErr)
	}
	logger.Info("stopped")
	return nil
}

func notificationBody(sess store.Session) string {
	title := sess.TaskTitle
	if title == "" {
		title = "Focus session"
	}
	minutes := (sess.ActualS() + 30) / 60
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("%s — %d min focused", title, minutes)
}
