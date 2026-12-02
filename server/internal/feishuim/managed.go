package feishuim

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connie/server"
	"connie/server/internal/daemon"
	"connie/server/internal/privatefs"
	"connie/server/pkg/log"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

// BotProfile is read from a Server-owned private registry.
type BotProfile struct {
	AppID     string `json:"app_id"`
	TenantKey string `json:"tenant_key"`
	BotOpenID string `json:"bot_open_id"`
	Name      string `json:"name"`
	Owner     string `json:"owner_id,omitempty"`
	AppSecret string `json:"app_secret"`
}

func LoadBotProfiles(path string) ([]BotProfile, error) {
	var profiles []BotProfile
	if err := privatefs.ReadJSON(path, &profiles); err != nil {
		return nil, err
	}
	if len(profiles) > 64 {
		return nil, errors.New("too many Feishu bot profiles")
	}
	seen := make(map[string]bool, len(profiles))
	for i := range profiles {
		b := &profiles[i]
		if b.Owner == "" {
			b.Owner = "local-user"
		}
		b.AppSecret = strings.TrimSpace(b.AppSecret)
		b.Name = shorten(b.Name, 160)
		if !validID(b.AppID, "cli_") || !identifier.MatchString(b.TenantKey) || !validID(b.BotOpenID, "ou_") ||
			b.Name == "" || !identifier.MatchString(b.Owner) || b.AppSecret == "" || len(b.AppSecret) > 1024 || seen[b.AppID] {
			return nil, errors.New("invalid Feishu bot profile")
		}
		seen[b.AppID] = true
	}
	return profiles, nil
}

type managedSource interface {
	FeishuBindings(context.Context) ([]server.FeishuBinding, error)
	FeishuBindingActive(context.Context, server.FeishuBinding) (bool, error)
	SubmitFeishuMessage(context.Context, server.FeishuBinding, json.RawMessage) (string, error)
	FeishuReplyLog(context.Context, server.FeishuBinding, int64, int) (json.RawMessage, error)
}

type managedConnie struct {
	source  managedSource
	binding server.FeishuBinding
}

func (c managedConnie) submit(ctx context.Context, request json.RawMessage) (string, error) {
	id, err := c.source.SubmitFeishuMessage(ctx, c.binding, request)
	if errors.Is(err, server.ErrFeishuMessageRejected) {
		return "", &daemon.HTTPError{Status: http.StatusBadRequest}
	}
	return id, err
}

func (c managedConnie) log(ctx context.Context, after int64) ([]logEntry, error) {
	raw, err := c.source.FeishuReplyLog(ctx, c.binding, after, logPageSize)
	if err != nil {
		return nil, err
	}
	return decodeReplyLog(raw)
}

type botRun struct {
	client *feishuClient
	stop   func()
}

type projectRun struct {
	bridge   *bridge
	revision string
	stop     func()
}

type managedRoute struct{ bot, chat string }

type manager struct {
	source   managedSource
	store    *journal
	logger   *slog.Logger
	profiles map[string]BotProfile
	bots     map[string]botRun
	projects map[string]projectRun
	mu       sync.RWMutex
	routes   map[managedRoute]*bridge
	connect  func(BotProfile, func(context.Context, *larkim.P2MessageReceiveV1) error) (*feishuClient, func(context.Context) error)
}

// RunManaged serves all registered project bindings for this Server. It shares
// a connection per bot and retries unavailable storage or connections in place.
func RunManaged(ctx context.Context, source *server.Server, profiles []BotProfile, path, lockPath, logPath string, logger *slog.Logger) {
	path, pathErr := filepath.Abs(path)
	lockPath, lockErr := filepath.Abs(lockPath)
	if pathErr != nil || lockErr != nil {
		log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "journal_unavailable")
		return
	}
	for ctx.Err() == nil {
		if runManaged(ctx, source, profiles, path, lockPath, logPath, logger) {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(backgroundRetry):
		}
	}
}

func runManaged(ctx context.Context, source managedSource, profiles []BotProfile, path, lockPath, logPath string, logger *slog.Logger) bool {
	if err := privatefs.CheckDirectory(filepath.Dir(lockPath)); err != nil {
		log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "journal_unavailable")
		return false
	}
	lock, err := privatefs.Lock(lockPath, false)
	if err != nil {
		log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "lock_unavailable")
		return false
	}
	defer lock.Close()
	if logPath != "" {
		if err := privatefs.CheckDirectory(filepath.Dir(logPath)); err != nil {
			log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "logs_unavailable")
			return false
		}
		writer := &log.ManagedLog{Path: logPath}
		if _, err := writer.Write(nil); err != nil {
			log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "logs_unavailable")
			return false
		}
		logger = log.NewJSONLogger(writer)
	}
	store, err := openJournal(path, "")
	if err != nil {
		log.Emit(logger, slog.LevelWarn, "feishu", "feishu.start_failed", "reason", "journal_unavailable")
		return false
	}
	defer store.db.Close()
	m := manager{source: source, store: store, logger: logger, profiles: make(map[string]BotProfile),
		bots: make(map[string]botRun), projects: make(map[string]projectRun)}
	for _, profile := range profiles {
		m.profiles[profile.AppID] = profile
	}
	m.connect = func(profile BotProfile, receive func(context.Context, *larkim.P2MessageReceiveV1) error) (*feishuClient, func(context.Context) error) {
		client, ws := newFeishuClient(Config{AppID: profile.AppID}, profile.AppSecret, logger, receive)
		return client, ws.Start
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		bindings, err := source.FeishuBindings(ctx)
		if err == nil {
			m.reconcile(ctx, bindings)
		} else if ctx.Err() == nil {
			log.Emit(logger, slog.LevelWarn, "feishu", "feishu.work_retry", "stage", "read_bindings", "reason", "unavailable", "result", "retry")
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	m.reconcile(ctx, nil)
	return true
}

func (m *manager) reconcile(ctx context.Context, bindings []server.FeishuBinding) {
	desired := make(map[string]server.FeishuBinding, len(bindings))
	for _, binding := range bindings {
		if _, configured := m.profiles[binding.BotID]; configured {
			desired[binding.SpaceID] = binding
		}
	}
	for space, current := range m.projects {
		if desired[space].Revision != current.revision {
			current.stop()
			delete(m.projects, space)
		}
	}
	routes := make(map[managedRoute]*bridge, len(desired))
	used := make(map[string]bool)
	starting := make(map[string]func(context.Context) error)
	for space, binding := range desired {
		profile := m.profiles[binding.BotID]
		bot, ok := m.bots[binding.BotID]
		if !ok {
			client, connect := m.connect(profile, func(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
				return m.receive(ctx, profile.AppID, event)
			})
			bot.client = client
			m.bots[binding.BotID], starting[binding.BotID] = bot, connect
		}
		used[binding.BotID] = true
		project, ok := m.projects[space]
		if !ok {
			cfg := Config{AppID: profile.AppID, TenantKey: profile.TenantKey, BotOpenID: profile.BotOpenID,
				SpaceID: space, ChatID: binding.ChatID, ChatName: binding.ChatName,
				AllowedSenders: binding.AllowedSenders, DisableReactions: binding.DisableReactions}
			b := &bridge{config: cfg, journal: &journal{db: m.store.db, binding: cfg.bindingKey()},
				feishu: &feishuClient{sdk: bot.client.sdk, users: make(map[string]cachedName)},
				connie: managedConnie{m.source, binding}, logger: m.logger, wake: make(chan struct{}, 1),
				active: func(ctx context.Context) (bool, error) { return m.source.FeishuBindingActive(ctx, binding) }}
			project = projectRun{bridge: b, revision: binding.Revision, stop: runBackground(ctx, b.run)}
			m.projects[space] = project
		}
		routes[managedRoute{binding.BotID, binding.ChatID}] = project.bridge
	}
	m.mu.Lock()
	m.routes = routes
	m.mu.Unlock()
	for id, connect := range starting {
		bot := m.bots[id]
		bot.stop = runBackground(ctx, func(ctx context.Context) {
			for ctx.Err() == nil {
				_ = connect(ctx)
				if ctx.Err() != nil {
					return
				}
				log.Emit(m.logger, slog.LevelWarn, "feishu", "feishu.websocket_stopped", "reason", "connection_lost")
				select {
				case <-ctx.Done():
				case <-time.After(backgroundRetry):
				}
			}
		})
		m.bots[id] = bot
	}
	for id, bot := range m.bots {
		if !used[id] {
			bot.stop()
			delete(m.bots, id)
		}
	}
}

func runBackground(ctx context.Context, run func(context.Context)) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	return func() { cancel(); <-done }
}

func (m *manager) receive(ctx context.Context, bot string, event *larkim.P2MessageReceiveV1) error {
	if ctx.Err() != nil || event == nil || event.Event == nil || event.Event.Message == nil {
		return nil
	}
	m.mu.RLock()
	b := m.routes[managedRoute{bot, value(event.Event.Message.ChatId)}]
	m.mu.RUnlock()
	if b == nil {
		return nil
	}
	return b.receive(ctx, event)
}
