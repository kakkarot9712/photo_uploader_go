// Command server runs the Photo Vault HTTP backend and provides a helper
// subcommand (`hash-password`) to generate Argon2id password hashes.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"photo-vault/internal/auth"
	"photo-vault/internal/config"
	"photo-vault/internal/gallery"
	"photo-vault/internal/handler"
	"photo-vault/internal/server"
	"photo-vault/internal/staging"
	"photo-vault/internal/storage"
	"photo-vault/internal/store"
	"photo-vault/internal/upload"
)

// AppVersion can be overridden at build time with -ldflags "-X main.AppVersion=1.0.0".
var AppVersion = "1.0.0"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		if err := runHashPassword(); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := runServer(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func runHashPassword() error {
	var password string
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Enter administrator password: ")
		pwBytes, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return fmt.Errorf("read password: %w", err)
		}
		password = string(pwBytes)
	} else {
		scanner := bufio.NewScanner(os.Stdin)
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return err
			}
			return errors.New("no password provided on stdin")
		}
		password = strings.TrimRight(scanner.Text(), "\r\n")
	}
	if len(password) < 8 {
		return errors.New("password must be at least 8 characters")
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	fmt.Println(hash)
	return nil
}

func runServer() error {
	// Load local .env if present without overriding explicit environment variables.
	if err := config.LoadDotEnv(".env"); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))
	slog.SetDefault(logger)

	logger.Info("starting photo-vault backend", slog.Any("config", cfg))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dbPath := filepath.Join(cfg.DataDir, "photo-vault.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			logger.Error("failed to close database", slog.String("error", err.Error()))
		}
	}()

	r2Store, err := storage.NewR2Store(ctx, storage.R2Config{
		AccountID:       cfg.R2AccountID,
		AccessKeyID:     cfg.R2AccessKeyID,
		SecretAccessKey: cfg.R2SecretAccessKey,
		BucketName:      cfg.R2BucketName,
		Region:          cfg.R2Region,
		Prefix:          cfg.R2Prefix,
		RequestTimeout:  cfg.HTTPRequestTimeout,
	})
	if err != nil {
		return fmt.Errorf("init R2 store: %w", err)
	}

	rcloneClient := gallery.NewRcloneClient(gallery.RcloneConfig{
		BaseURL:      cfg.RcloneRCURL,
		Username:     cfg.RcloneRCUsername,
		Password:     cfg.RcloneRCPassword,
		MountPath:    cfg.RcloneMountPath,
		MergerFSPath: cfg.MergerFSMountPath,
		VFSName:      cfg.RcloneVFSName,
		R2Prefix:     cfg.R2Prefix,
		Timeout:      cfg.HTTPRequestTimeout,
		Logger:       logger,
	})

	immichClient := gallery.NewImmichClient(gallery.ImmichConfig{
		BaseURL:   cfg.ImmichURL,
		APIKey:    cfg.ImmichAPIKey,
		LibraryID: cfg.ImmichLibraryID,
		Timeout:   cfg.HTTPRequestTimeout,
	})
	immichClient.SetR2Prefix(cfg.R2Prefix)

	syncWorker := gallery.NewWorker(st, rcloneClient, immichClient, logger, cfg.GalleryScanDebounce)
	syncWorker.SetR2Prefix(cfg.R2Prefix)
	minCooldown := 30 * time.Second
	if cfg.GalleryScanDebounce > minCooldown {
		minCooldown = cfg.GalleryScanDebounce
	}
	maxWait := 2 * time.Minute
	if minCooldown > maxWait {
		maxWait = minCooldown
	}
	syncWorker.SetScanCoalesceBounds(minCooldown, maxWait)
	if err := syncWorker.Start(ctx); err != nil {
		return fmt.Errorf("start gallery sync worker: %w", err)
	}

	cacheWarmer := gallery.NewCacheWarmer(rcloneClient, logger)
	syncWorker.SetCacheWarmer(cacheWarmer)
	cacheWarmer.Start(ctx)

	authSvc := auth.NewService(st, cfg.AdminUsername, cfg.AdminPasswordHash, cfg.SessionSecret, cfg.SessionTTL)
	loginLimiter := auth.NewLoginRateLimiter(5, 15*time.Minute)

	uploadSvc := upload.NewService(st, r2Store, syncWorker, logger, upload.Config{
		MaxUploadSizeBytes: cfg.MaxUploadSizeBytes(),
		MaxBatchSize:       cfg.MaxBatchSize,
		MaxStorageBytes:    cfg.MaxStorageBytes(),
		PresignedURLTTL:    cfg.PresignedURLTTL,
		AllowedMIMETypes:   cfg.AllowedMIMETypes,
		UsageCacheTTL:      cfg.StorageUsageCacheTTL,
	})

	uploadSvc.SetRcloneCacheFlusher(rcloneClient)

	var localPipeline *upload.LocalPipeline
	if cfg.LocalStagingEnabled {
		syncWorker.SetLocalStagingPath(cfg.LocalStagingPath)
		stagingMgr, err := staging.NewManager(staging.Config{
			StagingPath:      cfg.LocalStagingPath,
			TempPath:         cfg.LocalStagingTempPath,
			MaxSizeBytes:     cfg.LocalStagingMaxSizeBytes(),
			MinFreeBytes:     cfg.LocalStagingMinFreeBytes(),
			MaxFileSizeBytes: cfg.MaxUploadSizeBytes(),
			MaxConcurrent:    cfg.UploadWorkerConcurrency,
			Logger:           logger,
		})
		if err != nil {
			return fmt.Errorf("init local staging manager: %w", err)
		}
		if err := stagingMgr.EnsureDirs(); err != nil {
			return fmt.Errorf("prepare local staging directories: %w", err)
		}
		localPipeline = upload.NewLocalPipeline(
			st,
			r2Store,
			stagingMgr,
			rcloneClient,
			immichClient,
			syncWorker,
			uploadSvc.InvalidateUsageCache,
			logger,
			upload.PipelineConfig{
				ExternalLibraryPath: cfg.ImmichExternalLibraryPath,
				PollInterval:        cfg.ImmichProcessingPollInterval,
				ProcessingTimeout:   cfg.ImmichProcessingTimeout,
				CleanupInterval:     cfg.StagingCleanupInterval,
				CleanupGracePeriod:  cfg.StagingCleanupGracePeriod,
				Concurrency:         cfg.UploadWorkerConcurrency,
			},
		)
		uploadSvc.SetLocalStaging(stagingMgr, localPipeline)
		localPipeline.Start(ctx)
		logger.Info("local-first staging enabled",
			slog.String("staging_path", cfg.LocalStagingPath),
			slog.String("temp_path", cfg.LocalStagingTempPath),
			slog.Int64("max_size_mb", cfg.LocalStagingMaxSizeMB),
			slog.Int64("min_free_mb", cfg.LocalStagingMinFreeMB),
		)
	}

	// Pre-warm R2 storage usage cache in the background so the first dashboard open is instant.
	go func() {
		warmCtx, warmCancel := context.WithTimeout(ctx, 30*time.Second)
		defer warmCancel()
		if _, err := uploadSvc.GetUsage(warmCtx, false); err != nil && !errors.Is(err, context.Canceled) {
			logger.Debug("startup storage usage warm failed", slog.String("error", err.Error()))
		}
	}()

	// Sample host/process memory once per minute so leak history is populated even when no client is open.
	memSamplerDone := make(chan struct{})
	go func() {
		defer close(memSamplerDone)
		uploadSvc.SampleMemoryStats()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				uploadSvc.SampleMemoryStats()
			}
		}
	}()

	// Lightweight background reconciliation for expired pending uploads & sessions.
	reconcileDone := make(chan struct{})
	go func() {
		defer close(reconcileDone)
		reconcile := func() {
			rCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if n, err := uploadSvc.ReconcileExpired(rCtx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Warn("expired upload reconciliation error", slog.String("error", err.Error()))
			} else if n > 0 {
				logger.Info("reconciled expired uploads", slog.Int("count", n))
			}
			_, _ = st.CleanupExpiredSessions(rCtx, time.Now().UTC())
		}
		reconcile()
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				reconcile()
			}
		}
	}()

	authHandler := handler.NewAuthHandler(authSvc, loginLimiter, cfg.TrustProxyHeaders, logger)
	galleryHandler := handler.NewGalleryHandler(syncWorker, logger)
	galleryHandler.SetCacheWarmer(cacheWarmer)
	galleryHandler.SetQueuesProvider(immichClient)
	dashboardWS := handler.NewDashboardWSHandler(authSvc, uploadSvc, syncWorker, cacheWarmer, cfg.CORSAllowedOrigins, logger)
	uploadSvc.SetOnUsageRefreshed(dashboardWS.BroadcastUpdate)
	cacheWarmer.SetOnStatusChange(dashboardWS.BroadcastUpdate)

	httpHandler := server.NewHandler(server.Dependencies{
		Logger:             logger,
		AuthSvc:            authSvc,
		CORSAllowedOrigins: cfg.CORSAllowedOrigins,
		Auth:               authHandler,
		Uploads:            handler.NewUploadHandler(uploadSvc, logger),
		Photos:             handler.NewPhotoHandler(r2Store, uploadSvc, syncWorker, cfg.PresignedURLTTL, logger),
		Storage:            handler.NewStorageHandler(uploadSvc, logger),
		Gallery:            galleryHandler,
		DashboardWS:        dashboardWS,
		Meta:               handler.NewMetaHandler(AppVersion, cfg.ImmichPublicURL, uploadSvc),
		Health: handler.NewHealthHandler(
			func(c context.Context) error {
				_, err := st.GetGallerySyncState(c)
				return err
			},
			r2Store.CheckConnectivity,
			2*time.Minute,
		),
	})

	httpServer := &http.Server{
		Addr:              cfg.Address(),
		Handler:           httpHandler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.HTTPRequestTimeout,
		WriteTimeout:      cfg.HTTPRequestTimeout,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", slog.String("addr", cfg.Address()))
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("http server error: %w", err)
		}
	case <-ctx.Done():
		logger.Info("shutdown signal received; draining connections")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("http server graceful shutdown error", slog.String("error", err.Error()))
	}
	if localPipeline != nil {
		localPipeline.Stop(shutdownCtx)
	}
	syncWorker.Stop(shutdownCtx)
	select {
	case <-reconcileDone:
	case <-shutdownCtx.Done():
	}
	select {
	case <-memSamplerDone:
	case <-shutdownCtx.Done():
	}

	logger.Info("photo-vault shutdown complete")
	return nil
}
