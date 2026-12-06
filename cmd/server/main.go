package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/joho/godotenv"

	"sharp-agent-server/config"
	"sharp-agent-server/handler"
	"sharp-agent-server/infra/cache"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/logger"
	"sharp-agent-server/infra/store/sqlite"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
	"sharp-agent-server/infra/store/sqlite/usecase"
	"sharp-agent-server/pkg/authtoken"
)

type httpServer struct {
	base      *handler.BaseHandler
	worker    *hermes.Worker
	listen    string
	maxHTTP   int
	inference http.Handler
}

func main() {
	log := logger.InitLogger()
	if err := run(log); err != nil {
		log.Error("server stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot load .env")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	db, err := sqlite.New(ctx, cfg.DatabasePath)
	if err != nil {
		return fmt.Errorf("open SQLite: %w", err)
	}
	defer db.Close()

	storage := store.NewStorage(db)
	workspaces, err := hermes.NewWorkspaces(ctx, cfg.Workspaces, storage)
	if err != nil {
		return err
	}
	defer workspaces.Close()

	if len(os.Args) > 1 {
		if len(os.Args) != 4 || os.Args[1] != "add-user" {
			return errors.New("usage: sharp-agent-server add-user USERNAME WORKSPACE_ID")
		}
		password, err := config.ReadSecret("SHARP_USER_PASSWORD")
		if err != nil {
			return err
		}
		if err := addUser(ctx, storage, workspaces, os.Args[2], os.Args[3], password); err != nil {
			return err
		}
		log.Info("user provisioned", "workspace", os.Args[3])
		return nil
	}

	var catalogCache hermes.CatalogCache
	if cfg.RedisURL != "" {
		redisCache, err := cache.NewRedis(cfg.RedisURL)
		if err != nil {
			return err
		}
		defer redisCache.Close()
		catalogCache = redisCache
	}
	operations := usecase.NewUseCase(db, storage, cfg.Load.QueuedRuns, workspaces.IDs())
	windowsKeys := make(map[string]string, len(cfg.Workspaces))
	for _, workspace := range cfg.Workspaces {
		windowsKeys[workspace.ID] = workspace.Key
	}
	server := &httpServer{
		base: &handler.BaseHandler{
			Db: db, Store: storage, UseCase: operations, Workspaces: workspaces, Audio: cfg.Audio, CatalogCache: catalogCache,
			WindowsKeys: windowsKeys, Log: log, AttachmentQuotaBytes: cfg.AttachmentQuotaBytes,
		},
		worker: hermes.NewWorker(workspaces, storage, operations.Runs, cfg.DatabasePath, log, cfg.Load.ConcurrentRuns),
		listen: cfg.Listen, maxHTTP: cfg.Load.HTTPRequests,
	}
	endpoint := strings.TrimSpace(os.Getenv("SHARP_METADATA_URL"))
	proxyEndpoint := strings.TrimSpace(os.Getenv("SHARP_QWEN_PROXY_UPSTREAM"))
	if endpoint != "" && proxyEndpoint != "" && endpoint != proxyEndpoint {
		return errors.New("SHARP_METADATA_URL and SHARP_QWEN_PROXY_UPSTREAM must refer to the same local inference endpoint")
	}
	if endpoint != "" || proxyEndpoint != "" {
		upstream := endpoint
		if upstream == "" {
			upstream = proxyEndpoint
		}
		localModel := hermes.NewMetadataWorker(db, upstream, log)
		if endpoint != "" {
			server.worker.Metadata = localModel
			server.base.VoiceText = localModel.VoiceText
			server.base.LiveVoice = localModel
			operations.Runs.MetadataEnabled = true
		}
		if proxyEndpoint != "" {
			server.inference, err = localModel.InferenceProxy(windowsKeys)
			if err != nil {
				return err
			}
		}
	}
	cancel()
	return server.httpStart()
}

func addUser(ctx context.Context, storage store.Storage, workspaces *hermes.Workspaces, name, workspace, password string) error {
	name = strings.ToLower(strings.TrimSpace(name))
	if !authtoken.ValidUsername(name) {
		return errors.New("invalid username")
	}
	if length := utf8.RuneCountInString(password); length < authtoken.MinPasswordLength || length > authtoken.MaxPasswordLength {
		return fmt.Errorf("password must be between %d and %d characters", authtoken.MinPasswordLength, authtoken.MaxPasswordLength)
	}
	if _, found := workspaces.Get(workspace); !found {
		return errors.New("unknown workspace")
	}
	hash, err := authtoken.NewPassword(password)
	if err != nil {
		return err
	}
	if err := storage.Users.Create_User(ctx, models.User{ID: uuid.NewString(), Username: name, Workspace: workspace}, hash); err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	return nil
}
