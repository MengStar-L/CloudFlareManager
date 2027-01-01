package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	aimodule "github.com/cf-r2-manager/cf-r2-manager/internal/modules/ai"
	"github.com/cf-r2-manager/cf-r2-manager/internal/modules/d1"
	"github.com/cf-r2-manager/cf-r2-manager/internal/modules/r2"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/accounts"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/audit"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/auth"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/config"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/credentials"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/database"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/httpapi"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/jobs"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/metrics"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/secret"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/update"
	aiprotocol "github.com/cf-r2-manager/cf-r2-manager/internal/protocol/ai"
	s3protocol "github.com/cf-r2-manager/cf-r2-manager/internal/protocol/s3"
	webdavprotocol "github.com/cf-r2-manager/cf-r2-manager/internal/protocol/webdav"
	webassets "github.com/cf-r2-manager/cf-r2-manager/web"
)

type Server struct {
	Config  config.Config
	Version string
	Logger  *slog.Logger
}

func (s Server) Run(ctx context.Context) error {
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}
	key, err := secret.LoadMasterKey(secret.ResolveMasterKeyPath(s.Config.MasterKeyFile))
	if err != nil {
		return err
	}
	cipher, err := secret.NewCipher(key)
	if err != nil {
		return err
	}
	db, err := database.Open(s.Config.DatabasePath)
	if err != nil {
		return err
	}
	defer db.Close()
	authStore := auth.NewStore(db)
	initialized, err := authStore.IsInitialized(ctx)
	if err != nil {
		return err
	}
	if !initialized {
		return errors.New("administrator is not initialized; run the init command first")
	}
	secretStore := secret.NewRepository(db, cipher)
	accountStore := accounts.NewStore(db, secretStore)
	credentialStore := credentials.NewStore(db, secretStore)
	jobStore := jobs.NewStore(db)
	auditStore := audit.NewStore(db)
	r2Store := r2.NewStore(db, r2.Limits{
		StorageBytes: s.Config.R2.StorageSoftLimit, AccountStorageBytes: s.Config.R2.AccountStorageSoftLimit,
		ClassA: s.Config.R2.ClassASoftLimit, ClassB: s.Config.R2.ClassBSoftLimit,
	})
	if err := r2Store.ClearBucketMaintenanceLocks(ctx); err != nil {
		return fmt.Errorf("clear stale R2 maintenance locks: %w", err)
	}
	r2.CleanupStagedUploads(s.Config.R2.TempDir, logger)
	webDAVLocks := webdavprotocol.NewLockStore(db)
	r2Service := r2.Service{
		Index: r2Store, Accounts: accountStore, Backend: r2.AWSBackend{},
		Usage: accounts.RemoteClient{}, WebDAVCoordinator: webDAVLocks,
		TempDir: s.Config.R2.TempDir, ChunkBytes: s.Config.R2.UploadChunkBytes, MaxPartBytes: s.Config.R2.MaxPartBytes, StagingBytes: s.Config.R2.StagingBytes, MinFreeBytes: s.Config.R2.MinFreeBytes,
	}
	if err := r2Service.RepairWebDAVNamespaceV1(ctx); err != nil {
		return fmt.Errorf("repair WebDAV namespace v1 state: %w", err)
	}
	webDAVCredentials, err := credentialStore.List(ctx, credentials.KindWebDAV)
	if err != nil {
		return fmt.Errorf("list WebDAV credentials for namespace migration: %w", err)
	}
	webDAVCredentialIDs := make([]string, 0, len(webDAVCredentials))
	for index := len(webDAVCredentials) - 1; index >= 0; index-- {
		webDAVCredentialIDs = append(webDAVCredentialIDs, webDAVCredentials[index].ID)
	}
	migration, err := r2Store.EnsureWebDAVNamespaces(ctx, webDAVCredentialIDs)
	if err != nil {
		return fmt.Errorf("migrate WebDAV namespaces: %w", err)
	}
	if migration.Deferred && len(webDAVCredentialIDs) != 0 {
		if err := r2Service.PrepareWebDAVNamespaceMigration(ctx); err != nil {
			return fmt.Errorf("settle R2 writes before WebDAV namespace migration: %w", err)
		}
		migration, err = r2Store.EnsureWebDAVNamespaces(ctx, webDAVCredentialIDs)
		if err != nil {
			return fmt.Errorf("migrate WebDAV namespaces after settling writes: %w", err)
		}
	}
	if migration.MigratedObjects > 0 {
		logger.Info("legacy R2 objects assigned to WebDAV mount", "credential_id", migration.TargetCredentialID, "objects", migration.MigratedObjects)
	}
	recoveryCtx, cancelRecovery := context.WithTimeout(ctx, 30*time.Second)
	recoveryErr := r2Service.RecoverInterruptedBeforeServing(recoveryCtx)
	cancelRecovery()
	if recoveryErr != nil {
		var pending *r2.RecoveryPendingError
		if !errors.As(recoveryErr, &pending) {
			return fmt.Errorf("recover R2 state before serving: %w", recoveryErr)
		}
		logger.Warn("R2 recovery pending; affected paths remain fenced and the console is available", "error", recoveryErr)
	}
	if _, err := db.ExecContext(ctx, "UPDATE d1_backups SET status='error',failure_reason='服务中断，备份未确认完成，请核对 R2 对象',updated_at=? WHERE status='exporting'", time.Now().UnixNano()); err != nil {
		return err
	}
	d1Client := &d1.Client{Accounts: accountStore, DB: db, Backups: r2Service}
	modelPolicy := aimodule.NewModelPolicy(db)
	neuronEstimator := aimodule.NewNeuronEstimator()
	aiGateway := &aimodule.Gateway{
		Accounts: accountStore, DB: db, Policy: modelPolicy, Estimator: neuronEstimator, NeuronSoftLimit: s.Config.AI.NeuronSoftLimit,
		MaxRetryAccounts: s.Config.AI.MaxRetryAccounts,
	}
	aiManagement := &aimodule.Management{Accounts: accountStore, Policy: modelPolicy, Estimator: neuronEstimator}
	aiUsage := &aimodule.UsageService{DB: db, Accounts: accountStore}
	runner := jobs.NewRunner(jobStore)
	runner.Logger = logger
	gate := &drainGate{}
	runner.BeginWork = gate.enter
	runner.DedicatedType = accounts.CapabilityJobType
	capabilityHandler := accounts.CapabilityJobHandler{Store: accountStore, Verifier: accounts.Verifier{}, DetectR2: r2Service.DetectAccountAccess}
	runner.Register(accounts.CapabilityJobType, capabilityHandler.Handle)
	maintenanceJobs := r2.MaintenanceJobs{Service: r2Service, Jobs: jobStore}
	runner.Register(r2.AdoptBucketJobType, maintenanceJobs.HandleAdopt)
	runner.Register(r2.OrphanScanJobType, maintenanceJobs.HandleOrphanScan)
	runner.Register(r2.RebuildIndexJobType, maintenanceJobs.HandleRebuild)
	runner.Register(r2.RecoverStateJobType, maintenanceJobs.HandleRecover)
	runner.Register(r2.RebalanceJobType, maintenanceJobs.HandleRebalance)
	runner.Register(r2.CleanupJobType, maintenanceJobs.HandleCleanup)
	runner.Register(r2.CapacitySyncJobType, maintenanceJobs.HandleCapacitySync)
	runner.Register(r2.MultipartExpiryJobType, maintenanceJobs.HandleMultipartExpiry)
	fileJobs := r2.FileJobs{Service: r2Service, Jobs: jobStore}
	runner.Register(r2.FileMoveJobType, fileJobs.HandleMove)
	runner.Register(r2.FileDeleteJobType, fileJobs.HandleDelete)
	bucketDeletionJobs := r2.BucketDeletionJobs{
		Service: r2Service, Jobs: jobStore, Remote: accounts.RemoteClient{}, Clear: r2.AWSBackend{}, Audit: auditStore,
	}
	runner.Register(r2.BucketDeletionJobType, bucketDeletionJobs.Handle)
	for _, jobType := range []string{r2.CapacitySyncJobType, r2.MultipartExpiryJobType, r2.CleanupJobType} {
		if _, _, err := jobStore.EnqueueUnique(ctx, jobType, jobType, "", map[string]string{"source": "startup"}, 6); err != nil {
			return fmt.Errorf("schedule %s: %w", jobType, err)
		}
	}

	restart := make(chan string, 1)
	updater := &update.Updater{Repo: update.DefaultRepo, CurrentVersion: s.Version, Logger: logger,
		BeforeReplace: gate.begin, Resume: gate.resume, RestartReady: func(version string) { restart <- version }}

	registry := metrics.NewRegistry()
	adminHandler := httpapi.New(httpapi.Dependencies{
		DB: db, Auth: authStore, Accounts: accountStore, Jobs: jobStore, Audit: auditStore,
		Credentials: credentialStore, R2: r2Store, R2Service: &r2Service, Updater: updater, D1: d1Client,
		AI: aiGateway, AIUsage: aiUsage, AIManagement: aiManagement, Static: webassets.Handler(), Version: s.Version,
		TrustedProxies: s.Config.TrustedProxies, LogicalBucket: s.Config.R2.LogicalBucket, Remote: accounts.RemoteClient{},
	})
	s3Handler := s3protocol.Handler{
		Bucket: s.Config.R2.LogicalBucket, Objects: r2Service,
		Auth: s3protocol.Authenticator{Resolve: func(ctx context.Context, accessKey string) (s3protocol.Identity, string, error) {
			secretValue, credential, err := credentialStore.Secret(ctx, credentials.KindS3, accessKey)
			if err != nil {
				return s3protocol.Identity{}, "", err
			}
			return s3protocol.Identity{ID: credential.ID, PublicID: credential.PublicID, Scopes: credential.Scopes}, secretValue, nil
		}},
	}
	webdavHandler := webdavprotocol.Handler{
		Objects: r2Service, Locks: webDAVLocks,
		Verify: func(ctx context.Context, username, password string) (webdavprotocol.Identity, error) {
			credential, err := credentialStore.Verify(ctx, credentials.KindWebDAV, username, password)
			if err != nil {
				return webdavprotocol.Identity{}, err
			}
			return webdavprotocol.Identity{ID: credential.ID, Scopes: credential.Scopes}, nil
		},
	}
	aiHandler := aiprotocol.Handler{
		Gateway: aiGateway,
		Models: func(ctx context.Context) ([]map[string]any, error) {
			account, err := aiManagement.PickAccount(ctx)
			if err != nil {
				return nil, err
			}
			return aiManagement.ListModels(ctx, account.ID)
		},
		Verify: func(ctx context.Context, publicID, secretValue string) (aiprotocol.Identity, error) {
			credential, err := credentialStore.Verify(ctx, credentials.KindAI, publicID, secretValue)
			if err != nil {
				return aiprotocol.Identity{}, err
			}
			return aiprotocol.Identity{ID: credential.ID, Scopes: credential.Scopes}, nil
		},
	}
	for name, address := range map[string]string{
		"s3": s.Config.Listeners.S3, "webdav": s.Config.Listeners.WebDAV, "ai": s.Config.Listeners.AI,
	} {
		if address != "" {
			logger.Warn("legacy protocol listener ignored; use the unified HTTP listener", "listener", name, "address", address, "http_address", s.Config.Listeners.HTTP)
		}
	}
	// The update request must not wait for itself. Only the admin route is exempt.
	guardedAdmin := gate.wrap(adminHandler)
	admin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/system/update" {
			adminHandler.ServeHTTP(w, r)
			return
		}
		guardedAdmin.ServeHTTP(w, r)
	})
	sharedHandler := protocolMux{
		Admin:  registry.Instrument("admin", admin),
		S3:     registry.Instrument("s3", gate.wrap(s3Handler)),
		WebDAV: registry.Instrument("webdav", gate.wrap(webdavHandler)),
		AI:     registry.Instrument("ai", gate.wrap(aiHandler)),
	}
	servers := []*http.Server{
		newHTTPServer("http", s.Config.Listeners.HTTP, sharedHandler),
		newHTTPServer("metrics", s.Config.Listeners.Metrics, registry.Handler(db, s.Version)),
	}

	listeners := make([]net.Listener, len(servers))
	for i, server := range servers {
		listener, err := net.Listen("tcp", server.Addr)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", server.Addr, err)
		}
		listeners[i] = listener
		defer listener.Close()
	}
	if target := os.Getenv("CFM_PENDING_VERSION"); target != "" {
		if strings.TrimPrefix(target, "v") != strings.TrimPrefix(s.Version, "v") {
			return fmt.Errorf("installed version %s differs from expected %s", s.Version, target)
		}
		_ = os.Unsetenv("CFM_PENDING_VERSION")
		logger.Info("update ready", "version", target)
	}
	workers, stop := context.WithCancel(ctx)
	defer stop()
	errCh := make(chan error, len(servers)+1)
	runnerDone := make(chan struct{})
	go func() { defer close(runnerDone); errCh <- runner.Run(workers) }()
	go scheduleR2Maintenance(workers, jobStore, logger)
	for i, server := range servers {
		go func() {
			logger.Info("listener started", "name", server.ErrorLog.Prefix(), "address", server.Addr)
			if err := server.Serve(listeners[i]); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
				return
			}
			errCh <- nil
		}()
	}
	var next string
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil {
			return err
		}
	case next = <-restart:
	}
	stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, server := range servers {
		_ = server.Shutdown(shutdownCtx)
	}
	if next != "" {
		<-runnerDone
		if err := db.Close(); err != nil {
			logger.Warn("close database before restart", "error", err)
		}
		_ = os.Setenv("CFM_PENDING_VERSION", next)
		updater.Restart()
	}
	return nil
}

func scheduleR2Maintenance(ctx context.Context, store *jobs.Store, logger *slog.Logger) {
	recovery := time.NewTicker(5 * time.Minute)
	defer recovery.Stop()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-recovery.C:
			if _, _, err := store.EnqueueUnique(ctx, r2.RecoverStateJobType, "auto-recover", "", map[string]string{"source": "periodic"}, 4); err != nil {
				logger.Warn("schedule interrupted uploads", "error", err)
			}
		case <-ticker.C:
			for _, jobType := range []string{r2.CapacitySyncJobType, r2.MultipartExpiryJobType, r2.CleanupJobType} {
				if _, _, err := store.EnqueueUnique(ctx, jobType, jobType, "", map[string]string{"source": "hourly"}, 6); err != nil {
					logger.Error("could not schedule R2 maintenance", "job_type", jobType, "error", err)
				}
			}
		}
	}
}

func newHTTPServer(name, address string, handler http.Handler) *http.Server {
	errorLog := slog.NewLogLogger(slog.Default().Handler(), slog.LevelError)
	errorLog.SetPrefix(name + " ")
	return &http.Server{
		Addr: address, Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20,
		ErrorLog: errorLog,
	}
}

func unavailableHandler(message string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintf(w, `{%q:%q}`, "error", message)
	})
}
